package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/novapixel1010/kyberforge/internal/tlsca"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/store"
)

// NodeCredentials are persisted by a remote node after pairing.
type NodeCredentials struct {
	ServerURL string `json:"server_url"`
	NodeID    string `json:"node_id"`
	NodeName  string `json:"node_name"`
	NodeKey   string `json:"node_key"`
	PairedAt  string `json:"paired_at"`
}

// LoadCredentials reads credentials from path.
func LoadCredentials(path string) (*NodeCredentials, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c NodeCredentials
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &c, nil
}

// Save writes credentials with owner-only permissions.
func (c *NodeCredentials) Save(path string) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// PairRequest is sent by a new node during onboarding.
type PairRequest struct {
	Token    string          `json:"token"`
	Name     string          `json:"name"`
	Version  string          `json:"version"`
	Hardware *store.Hardware `json:"hardware"`
}

// PairResponse returns the node's identity and secret key.
type PairResponse struct {
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	NodeKey  string `json:"node_key"`
}

// Pair performs the onboarding handshake with a coordinator.
func Pair(ctx context.Context, serverURL string, req PairRequest) (*PairResponse, error) {
	rc := &RemoteCoordinator{BaseURL: serverURL, Client: &http.Client{Timeout: 30 * time.Second}}
	var resp PairResponse
	if err := rc.doJSON(ctx, http.MethodPost, "/api/v1/node/pair", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RemoteCoordinator talks to the coordinator over HTTP.
type RemoteCoordinator struct {
	BaseURL string
	Key     string
	Client  *http.Client // used for small JSON calls
}

func (r *RemoteCoordinator) url(p string) string { return strings.TrimRight(r.BaseURL, "/") + p }

func (r *RemoteCoordinator) newReq(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.url(path), body)
	if err != nil {
		return nil, err
	}
	if r.Key != "" {
		req.Header.Set("Authorization", "Bearer "+r.Key)
	}
	return req, nil
}

func checkResp(resp *http.Response) error {
	if resp.StatusCode < 300 {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var e struct {
		Error string `json:"error"`
	}
	msg := strings.TrimSpace(string(b))
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", ErrUnauthorized, msg)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", store.ErrLeaseLost, msg)
	}
	return fmt.Errorf("coordinator returned %s: %s", resp.Status, msg)
}

func (r *RemoteCoordinator) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := r.newReq(ctx, method, path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.Client.Do(req)
	if err != nil {
		return transportErr(err)
	}
	defer resp.Body.Close()
	if err := checkResp(resp); err != nil {
		return err
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Heartbeat implements Coordinator.
func (r *RemoteCoordinator) Heartbeat(ctx context.Context, hb Heartbeat) (*NodeConfig, error) {
	var cfg NodeConfig
	return &cfg, r.doJSON(ctx, http.MethodPost, "/api/v1/node/heartbeat", hb, &cfg)
}

// Claim implements Coordinator.
func (r *RemoteCoordinator) Claim(ctx context.Context, workerID string) (*Assignment, error) {
	var a Assignment
	if err := r.doJSON(ctx, http.MethodPost, "/api/v1/node/claim", map[string]string{"worker_id": workerID}, &a); err != nil {
		return nil, err
	}
	if a.JobID == 0 {
		return nil, nil
	}
	return &a, nil
}

// Progress implements Coordinator.
func (r *RemoteCoordinator) Progress(ctx context.Context, jobID int64, p ProgressReport) (bool, error) {
	var out struct {
		Cancel bool `json:"cancel"`
	}
	err := r.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/node/jobs/%d/progress", jobID), p, &out)
	return out.Cancel, err
}

// Fail implements Coordinator.
func (r *RemoteCoordinator) Fail(ctx context.Context, jobID int64, f FailReport) error {
	return r.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/node/jobs/%d/fail", jobID), f, nil)
}

type progressReader struct {
	r     io.Reader
	n     int64
	total int64
	rep   plugin.Reporter
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if p.total > 0 {
		p.rep.Progress(float64(p.n) / float64(p.total))
	}
	return n, err
}

// mappingHint explains the shared-mount requirement in error messages.
func mappingHint(p string) string {
	return fmt.Sprintf("in shared mode this node must see %s at exactly the same container path as the main server — "+
		"make the right side of its host:container volume mappings match (host paths may differ)", p)
}

// FetchSource makes the input available: in shared mode it is read in place
// through the node's own mount; otherwise it is downloaded into dir.
func (r *RemoteCoordinator) FetchSource(ctx context.Context, a *Assignment, dir string, rep plugin.Reporter) (string, error) {
	if a.TransferMode == store.TransferShared {
		rep.Stage("reading")
		st, err := os.Stat(a.SourcePath)
		if err != nil {
			return "", fmt.Errorf("source not visible on this node: %v; %s", err, mappingHint(filepath.Dir(a.SourcePath)))
		}
		if a.Size > 0 && st.Size() != a.Size {
			rep.Log("warn", fmt.Sprintf("source size on this node (%d) differs from the main server's scan (%d); the file may still be changing", st.Size(), a.Size))
		}
		rep.Log("info", "shared mode: reading source directly from "+a.SourcePath+" (no download)")
		return a.SourcePath, nil
	}
	rep.Stage("downloading")
	req, err := r.newReq(ctx, http.MethodGet, fmt.Sprintf("/api/v1/node/jobs/%d/source", a.JobID), nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req) // no overall timeout: files can be large
	if err != nil {
		return "", transportErr(err)
	}
	defer resp.Body.Close()
	if err := checkResp(resp); err != nil {
		return "", err
	}
	// Keep the original file name (plugins derive output names from it) but in
	// a sub-directory so outputs written to the work dir never collide.
	inDir := filepath.Join(dir, "input")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(inDir, filepath.Base(a.RelPath))
	f, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	defer f.Close()
	total := resp.ContentLength
	if total <= 0 {
		total = a.Size
	}
	n, err := io.Copy(f, &progressReader{r: resp.Body, total: total, rep: rep})
	if err != nil {
		return "", fmt.Errorf("download interrupted after %d bytes: %w", n, err)
	}
	if total > 0 && n != total {
		return "", fmt.Errorf("download truncated: got %d of %d bytes", n, total)
	}
	rep.Log("info", fmt.Sprintf("downloaded source (%d bytes)", n))
	return dst, nil
}

// Deliver returns the result: uploaded to the coordinator in network mode, or
// written straight into the destination directory in shared mode. Extra
// outputs (e.g. a secondary copy) are uploaded first and only committed by
// the final result call, so delivery stays all-or-nothing.
func (r *RemoteCoordinator) Deliver(ctx context.Context, a *Assignment, res *plugin.Result, rep plugin.Reporter) error {
	if a.TransferMode == store.TransferShared {
		return r.deliverShared(ctx, a, res, rep)
	}
	if !res.Skipped {
		for _, e := range res.Extra {
			q := url.Values{}
			q.Set("role", e.Role)
			q.Set("name", e.Name)
			q.Set("note", e.Note)
			q.Set("codec", e.Codec)
			q.Set("width", strconv.Itoa(e.Width))
			q.Set("height", strconv.Itoa(e.Height))
			q.Set("downscaled", strconv.FormatBool(e.Downscaled))
			rep.Stage("uploading")
			if err := r.upload(ctx, fmt.Sprintf("/api/v1/node/jobs/%d/artifact?%s", a.JobID, q.Encode()), e.Path, rep); err != nil {
				return fmt.Errorf("upload %s output: %w", e.Role, err)
			}
		}
	}
	q := url.Values{}
	q.Set("name", res.OutputName)
	q.Set("note", res.Note)
	q.Set("skipped", strconv.FormatBool(res.Skipped))
	q.Set("width", strconv.Itoa(res.Width))
	q.Set("codec", res.Codec)
	q.Set("height", strconv.Itoa(res.Height))
	path := fmt.Sprintf("/api/v1/node/jobs/%d/result?%s", a.JobID, q.Encode())
	if res.Skipped {
		return r.upload(ctx, path, "", rep)
	}
	rep.Stage("uploading")
	return r.upload(ctx, path, res.OutputPath, rep)
}

// upload PUTs a file (or an empty body when file is "") with progress.
func (r *RemoteCoordinator) upload(ctx context.Context, path, file string, rep plugin.Reporter) error {
	var body io.Reader = http.NoBody
	var size int64
	if file != "" {
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		size = st.Size()
		body = &progressReader{r: f, total: size, rep: rep}
	}
	req, err := r.newReq(ctx, http.MethodPut, path, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return transportErr(err)
	}
	defer resp.Body.Close()
	return checkResp(resp)
}

// PlacedArtifact is an output a shared-mode node wrote into the library.
type PlacedArtifact struct {
	Role       string `json:"role"`
	Path       string `json:"path"`
	Note       string `json:"note,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Codec      string `json:"codec,omitempty"`
	Downscaled bool   `json:"downscaled"`
	Size       int64  `json:"size,omitempty"`
}

// PlacedReport is sent by a shared-mode node after writing its outputs.
type PlacedReport struct {
	Path    string           `json:"path"`
	Note    string           `json:"note"`
	Skipped bool             `json:"skipped"`
	Width   int              `json:"width,omitempty"`
	Height  int              `json:"height,omitempty"`
	Codec   string           `json:"codec,omitempty"`
	Size    int64            `json:"size,omitempty"`
	Extra   []PlacedArtifact `json:"extra,omitempty"`
}

func (r *RemoteCoordinator) deliverShared(ctx context.Context, a *Assignment, res *plugin.Result, rep plugin.Reporter) error {
	path := fmt.Sprintf("/api/v1/node/jobs/%d/placed", a.JobID)
	if res.Skipped {
		return r.doJSON(ctx, http.MethodPost, path, PlacedReport{Note: res.Note, Skipped: true}, nil)
	}
	name := res.OutputName
	if name == "" {
		name = filepath.Base(a.RelPath)
	}
	name = filepath.Base(name)
	if a.DestDir == "" {
		return errors.New("coordinator did not send a destination directory for shared mode")
	}
	rep.Stage("moving")
	if err := os.MkdirAll(a.DestDir, 0o755); err != nil {
		return fmt.Errorf("create destination %s: %v; %s", a.DestDir, err, mappingHint(a.DestDir))
	}
	// Extras first, primary last (it may replace the source in place); on any
	// failure remove what this node wrote so nothing half-delivered remains.
	var written []string
	cleanup := func() {
		for _, w := range written {
			if filepath.Clean(w) != filepath.Clean(a.SourcePath) {
				_ = os.Remove(w)
			}
		}
	}
	report := PlacedReport{Note: res.Note, Width: res.Width, Height: res.Height, Codec: res.Codec}
	for _, e := range res.Extra {
		dest := filepath.Join(a.DestDir, filepath.Base(e.Name))
		if strings.EqualFold(dest, filepath.Join(a.DestDir, name)) || filepath.Clean(dest) == filepath.Clean(a.SourcePath) {
			cleanup()
			return fmt.Errorf("%s output name %q collides with the primary output or the source; change its file-name suffix", e.Role, e.Name)
		}
		noteReplace(rep, dest)
		if err := moveFile(e.Path, dest); err != nil {
			cleanup()
			return fmt.Errorf("write %s output to %s: %v; %s", e.Role, dest, err, mappingHint(a.DestDir))
		}
		written = append(written, dest)
		report.Extra = append(report.Extra, PlacedArtifact{Role: e.Role, Path: dest, Note: e.Note, Width: e.Width, Height: e.Height, Codec: e.Codec, Downscaled: e.Downscaled, Size: fileSize(dest)})
		rep.Log("info", fmt.Sprintf("shared mode: wrote %s output directly to %s (no upload)", e.Role, dest))
	}
	dest := filepath.Join(a.DestDir, name)
	noteReplace(rep, dest)
	if err := moveFile(res.OutputPath, dest); err != nil {
		cleanup()
		return fmt.Errorf("write output to %s: %v; %s", dest, err, mappingHint(a.DestDir))
	}
	written = append(written, dest)
	report.Path = dest
	report.Size = fileSize(dest)
	rep.Log("info", "shared mode: wrote output directly to "+dest+" (no upload)")
	if err := r.doJSON(ctx, http.MethodPost, path, report, nil); err != nil {
		// The coordinator could not confirm the files; don't leave orphans it
		// doesn't know about (unless one replaced the source in place).
		cleanup()
		return err
	}
	return nil
}

// FetchPlugin streams a repository plugin archive from the coordinator.
func (r *RemoteCoordinator) FetchPlugin(ctx context.Context, id string, w io.Writer) error {
	req, err := r.newReq(ctx, http.MethodGet, "/api/v1/node/plugins/"+url.PathEscape(id)+"/archive", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return transportErr(err)
	}
	defer resp.Body.Close()
	if err := checkResp(resp); err != nil {
		return err
	}
	_, err = io.Copy(w, io.LimitReader(resp.Body, 200<<20))
	return err
}

// transportErr keeps the original error for errors.Is/As but explains TLS
// verification failures (e.g. a coordinator behind an internal CA).
func transportErr(err error) error {
	if msg := tlsca.Explain(err); msg != err.Error() {
		return fmt.Errorf("%s: %w", msg, err)
	}
	return err
}

// IsUnauthorized reports whether err means the node must re-pair.
func IsUnauthorized(err error) bool { return errors.Is(err, ErrUnauthorized) }

// noteReplace logs when a delivery overwrites an existing file, which on SMB
// shares can briefly leave a hidden .smbdelete file while a reader (media
// server, Finder) still has the old one open.
func noteReplace(rep plugin.Reporter, dest string) {
	if _, err := os.Stat(dest); err == nil {
		rep.Log("info", "replacing existing "+dest+" (on SMB shares, a client that still has the old file open may briefly keep it as a hidden .smbdelete file)")
	}
}

// fileSize is the size this node sees for path (0 if unknown); the main
// server waits until it sees the same size before accepting the output.
func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}
