package plugins

import (
	"archive/zip"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/probe"
	"github.com/novapixel1010/kyberforge/store"
)

type zf struct {
	name, body string
	mode       os.FileMode
}

func makeZip(t *testing.T, files []zf) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "p.zip")
	f, _ := os.Create(p)
	zw := zip.NewWriter(f)
	for _, x := range files {
		h := &zip.FileHeader{Name: x.name, Method: zip.Deflate}
		m := x.mode
		if m == 0 {
			m = 0o644
		}
		h.SetMode(m)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(x.body))
	}
	zw.Close()
	f.Close()
	return p
}

const manifest = `{"id":"demo","name":"Demo","version":"1.0.0","exec":{"command":["sh","run.sh"]}}`

func TestSafeExtractRejectsTraversal(t *testing.T) {
	cases := map[string][]zf{
		"zip slip":  {{name: "plugin.json", body: manifest}, {name: "../../evil.sh", body: "x"}},
		"nested":    {{name: "plugin.json", body: manifest}, {name: "a/../../evil", body: "x"}},
		"absolute":  {{name: "plugin.json", body: manifest}, {name: "/etc/passwd", body: "x"}},
		"backslash": {{name: "plugin.json", body: manifest}, {name: `..\..\evil`, body: "x"}},
		"symlink":   {{name: "plugin.json", body: manifest}, {name: "link", body: "/etc/passwd", mode: os.ModeSymlink | 0o777}},
	}
	for name, files := range cases {
		dest := filepath.Join(t.TempDir(), "out")
		err := SafeExtract(makeZip(t, files), dest)
		if err == nil {
			t.Errorf("%s: expected rejection", name)
			continue
		}
		if _, statErr := os.Stat(filepath.Join(filepath.Dir(dest), "evil.sh")); statErr == nil {
			t.Errorf("%s: file escaped destination", name)
		}
		t.Logf("%s: %v", name, err)
	}
}

func TestSafeExtractStripsTopDirAndKeepsExec(t *testing.T) {
	z := makeZip(t, []zf{{name: "demo/plugin.json", body: manifest}, {name: "demo/run.sh", body: "echo", mode: 0o755}})
	dest := filepath.Join(t.TempDir(), "out")
	if err := SafeExtract(z, dest); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dest, "run.sh"))
	if err != nil || st.Mode()&0o100 == 0 {
		t.Fatalf("run.sh missing or not executable: %v", err)
	}
}

func TestManifestRequired(t *testing.T) {
	err := SafeExtract(makeZip(t, []zf{{name: "readme.txt", body: "x"}}), filepath.Join(t.TempDir(), "o"))
	if err == nil || !strings.Contains(err.Error(), "plugin.json") {
		t.Fatalf("expected missing manifest error, got %v", err)
	}
	if _, err := ParsePackage([]byte(`{"id":"Bad ID","version":""}`)); err == nil {
		t.Fatal("invalid manifest accepted")
	}
}

func TestFetchIndexErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/404", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	mux.HandleFunc("/html", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>login</html>")) })
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("{\n  \"plugins\": [\n    {\"id\": \"x\",}\n  ]\n}"))
	})
	mux.HandleFunc("/noplugins", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"name":"x"}`)) })
	mux.HandleFunc("/partial", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"P","plugins":[{"id":"good","name":"G","version":"1","download_url":"dist/g.zip"},{"id":"bad"}]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	want := map[string]string{"/404": "HTTP 404", "/html": "returned HTML", "/bad": "line 3", "/noplugins": `neither a "plugins" nor a "modules"`}
	for path, substr := range want {
		_, _, err := FetchIndex(context.Background(), srv.Client(), srv.URL+path)
		if err == nil || !strings.Contains(err.Error(), substr) {
			t.Errorf("%s: want error containing %q, got %v", path, substr, err)
		}
	}
	idx, warns, err := FetchIndex(context.Background(), srv.Client(), srv.URL+"/partial")
	if err != nil || len(idx.Plugins) != 1 || len(warns) != 1 {
		t.Fatalf("partial: %v %d %v", err, len(idx.Plugins), warns)
	}
	if idx.Plugins[0].DownloadURL != srv.URL+"/dist/g.zip" {
		t.Errorf("relative URL not resolved: %s", idx.Plugins[0].DownloadURL)
	}
}

func TestCompareVersions(t *testing.T) {
	if CompareVersions("1.10.0", "1.9.2") != 1 || CompareVersions("1.0", "1.0.0") != 0 || CompareVersions("v1.0.1", "1.0.2") != -1 {
		t.Fatal("version compare wrong")
	}
}

// repoRoot locates the official repo directory built by cmd/kf-repo.
func repoRoot(t *testing.T) string {
	p, _ := filepath.Abs("../../repo")
	if _, err := os.Stat(filepath.Join(p, "repo.json")); err != nil {
		t.Skip("repo/repo.json not built")
	}
	return p
}

func newManager(t *testing.T, repoURL string) (*Manager, *store.Store) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(context.Background(), t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := &Manager{Store: st, Registry: plugin.NewRegistry(), Dir: filepath.Join(t.TempDir(), "plugins"), Log: log, DefaultRepo: repoURL}
	return m, st
}

func TestInstallFromRepoAndExecute(t *testing.T) {
	root := repoRoot(t)
	srv := httptest.NewServer(http.FileServer(http.Dir(root)))
	defer srv.Close()
	m, st := newManager(t, srv.URL+"/repo.json")
	ctx := context.Background()
	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	res := m.RefreshAll(ctx)
	if len(res) != 1 || !res[0].OK {
		t.Fatalf("refresh: %+v", res)
	}
	cat, _ := m.Catalog(ctx)
	if len(cat) < 2 {
		t.Fatalf("catalog has %d entries", len(cat))
	}
	ps, err := m.Install(ctx, res[0].Repo.ID, "remux-mp4")
	if err != nil {
		t.Fatal(err)
	}
	if ps.Version != "1.1.0" || ps.SHA256 == "" || !ps.Enabled {
		t.Fatalf("bad state %+v", ps)
	}
	if d := m.Desired(ctx); len(d) != 1 || d[0].ID != "remux-mp4" {
		t.Fatalf("desired %+v", d)
	}
	exe, ok := m.Registry.Get("remux-mp4")
	if !ok {
		t.Fatal("not registered")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	// Execute against a real file.
	work := t.TempDir()
	in := filepath.Join(t.TempDir(), "clip.mkv")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=10", "-t", "2", "-c:v", "libx264", in).CombinedOutput(); err != nil {
		t.Fatalf("make clip: %v %s", err, out)
	}
	info, _, err := probe.File(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := plugin.Resolve(exe.Manifest(), nil)
	if ok, why := exe.Accepts(plugin.Candidate{Path: in, Ext: ".mkv", Probe: info}, cfg); !ok {
		t.Fatalf("should accept mkv: %s", why)
	}
	rep := &recRep{}
	r, err := exe.Execute(ctx, &plugin.Task{JobID: 1, InputPath: in, RelPath: "clip.mkv", WorkDir: work, Probe: info, Config: cfg}, rep)
	if err != nil {
		t.Fatalf("execute: %v (logs %v)", err, rep.logs)
	}
	if r.OutputName != "clip.mp4" || rep.last < 1 || rep.stage != "remuxing" {
		t.Fatalf("result %+v progress %v stage %q", r, rep.last, rep.stage)
	}
	// Uninstall removes files and registry entry.
	if err := m.Uninstall(ctx, "remux-mp4"); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Registry.Get("remux-mp4"); ok {
		t.Fatal("still registered")
	}
	if _, err := st.GetPluginState(ctx, "remux-mp4"); err != store.ErrNotFound {
		t.Fatal("state not deleted")
	}
}

func TestInstallChecksumMismatch(t *testing.T) {
	root := repoRoot(t)
	b, _ := os.ReadFile(filepath.Join(root, "repo.json"))
	tampered := strings.Replace(string(b), `"sha256": "`, `"sha256": "00`, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/repo.json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tampered)) })
	mux.Handle("/", http.FileServer(http.Dir(root)))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	m, _ := newManager(t, srv.URL+"/repo.json")
	ctx := context.Background()
	m.Init(ctx)
	res := m.RefreshAll(ctx)
	_, err := m.Install(ctx, res[0].Repo.ID, "audio-loudnorm")
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch, got %v", err)
	}
}

type recRep struct {
	stage string
	last  float64
	logs  []string
}

func (r *recRep) Stage(s string)        { r.stage = s }
func (r *recRep) Progress(f float64)    { r.last = f }
func (r *recRep) Log(level, msg string) { r.logs = append(r.logs, level+": "+msg) }
