package plugins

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
	"regexp"
	"strings"

	"github.com/novapixel1010/kyberforge/runner/modules"
)

// Index is a repository's repo.json.
type Index struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Homepage    string  `json:"homepage"`
	Plugins     []Entry `json:"plugins"`
	// Modules lists compiled Go plugin modules (xcaddy-style --with paths).
	// Selecting one requires a rebuild; see runner/modules.
	Modules []modules.Spec `json:"modules"`
}

// Entry is one plugin listed in a repository.
type Entry struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Version     string        `json:"version"`
	Author      string        `json:"author"`
	Summary     string        `json:"summary"`
	Description string        `json:"description"` // Markdown (description.md)
	Changelog   string        `json:"changelog"`   // Markdown (changelog.md)
	Icon        string        `json:"icon"`
	Homepage    string        `json:"homepage"`
	DownloadURL string        `json:"download_url"`
	SHA256      string        `json:"sha256"`
	Size        int64         `json:"size"`
	Tags        []string      `json:"tags"`
	Platforms   []string      `json:"platforms"`
	GPUs        []string      `json:"gpus"`
	Requires    []string      `json:"requires"`
	Versions    []VersionInfo `json:"versions"`
}

// VersionInfo is one entry in a plugin's version history.
type VersionInfo struct {
	Version string `json:"version"`
	Date    string `json:"date"`
	Notes   string `json:"notes"`
}

var tagRe = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>|<[^>]+>`)

// MaxIndexBytes bounds repo.json size.
const MaxIndexBytes = 8 << 20

// ValidateRepoURL accepts only absolute http(s) URLs.
func ValidateRepoURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("%q is not an http(s) URL to a repo.json", raw)
	}
	return u.String(), nil
}

func resolve(base *url.URL, ref string) string {
	if ref == "" || strings.HasPrefix(ref, "data:") {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(r).String()
}

// jsonErrorLocation turns a decoder offset into "line L, column C".
func jsonErrorLocation(b []byte, err error) string {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	off := int64(-1)
	if errors.As(err, &se) {
		off = se.Offset
	} else if errors.As(err, &te) {
		off = te.Offset
	}
	if off < 0 || off > int64(len(b)) {
		return err.Error()
	}
	line := bytes.Count(b[:off], []byte("\n")) + 1
	col := off - int64(bytes.LastIndexByte(b[:off], '\n'))
	return fmt.Sprintf("%v (line %d, column %d)", err, line, col)
}

// FetchIndex downloads and validates a repository index. Invalid entries are
// skipped and reported as warnings; fatal problems are returned as errors with
// the explicit HTTP status or parse location.
func FetchIndex(ctx context.Context, client *http.Client, repoURL string) (*Index, []string, error) {
	base, err := url.Parse(repoURL)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid repository URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, repoURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid repository URL: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "KyberForge-plugin-repo/1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("request failed: %s", tlsca.Explain(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxIndexBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(body))
		if strings.Contains(snippet, "<") { // HTML error page: keep the text only
			snippet = strings.Join(strings.Fields(tagRe.ReplaceAllString(snippet, " ")), " ")
		}
		if len(snippet) > 160 {
			snippet = snippet[:160] + "…"
		}
		msg := fmt.Sprintf("HTTP %s", resp.Status)
		if snippet != "" {
			msg += ": " + snippet
		}
		return nil, nil, errors.New(msg)
	}
	if len(body) > MaxIndexBytes {
		return nil, nil, fmt.Errorf("repo.json is larger than %d MiB", MaxIndexBytes>>20)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		hint := ""
		if t := bytes.TrimSpace(body); len(t) > 0 && t[0] == '<' {
			hint = " — the URL returned HTML, not JSON (is it a web page instead of the raw repo.json?)"
		}
		return nil, nil, fmt.Errorf("parse error: %s%s", jsonErrorLocation(body, err), hint)
	}
	_, hasPlugins := raw["plugins"]
	_, hasModules := raw["modules"]
	if !hasPlugins && !hasModules {
		return nil, nil, errors.New(`parse error: repo.json has neither a "plugins" nor a "modules" array`)
	}
	var idx Index
	if err := json.Unmarshal(body, &idx); err != nil {
		return nil, nil, fmt.Errorf("parse error: %s", jsonErrorLocation(body, err))
	}
	var warnings []string
	seen := map[string]bool{}
	valid := idx.Plugins[:0]
	for i, e := range idx.Plugins {
		where := fmt.Sprintf("plugins[%d]", i)
		if e.ID != "" {
			where += " (" + e.ID + ")"
		}
		var missing []string
		if !idRe.MatchString(e.ID) {
			missing = append(missing, "valid id")
		}
		if e.Name == "" {
			missing = append(missing, "name")
		}
		if e.Version == "" {
			missing = append(missing, "version")
		}
		if e.DownloadURL == "" {
			missing = append(missing, "download_url")
		}
		if len(missing) > 0 {
			warnings = append(warnings, fmt.Sprintf("%s skipped: missing %s", where, strings.Join(missing, ", ")))
			continue
		}
		if seen[e.ID] {
			warnings = append(warnings, fmt.Sprintf("%s skipped: duplicate id", where))
			continue
		}
		seen[e.ID] = true
		e.DownloadURL = resolve(base, e.DownloadURL)
		e.Icon = resolve(base, e.Icon)
		e.Homepage = resolve(base, e.Homepage)
		for _, l := range []*[]string{&e.Tags, &e.Platforms, &e.GPUs, &e.Requires} {
			*l = nonNil(*l)
		}
		if e.Versions == nil {
			e.Versions = []VersionInfo{}
		}
		valid = append(valid, e)
	}
	idx.Plugins = valid
	mods := idx.Modules[:0]
	seenMod := map[string]bool{}
	for i, m := range idx.Modules {
		where := fmt.Sprintf("modules[%d]", i)
		if m.Path != "" {
			where += " (" + m.Path + ")"
		}
		if err := modules.ValidatePath(m.Path); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s skipped: %v", where, err))
			continue
		}
		if err := modules.ValidateVersion(m.Version); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s skipped: %v", where, err))
			continue
		}
		if seenMod[m.Path] {
			warnings = append(warnings, fmt.Sprintf("%s skipped: duplicate path", where))
			continue
		}
		seenMod[m.Path] = true
		if m.Name == "" {
			m.Name = m.Path[strings.LastIndex(m.Path, "/")+1:]
		}
		m.Homepage = resolve(base, m.Homepage)
		for _, l := range []*[]string{&m.Tags, &m.PluginIDs, &m.Options, &m.Requires, &m.Platforms, &m.GPUs} {
			*l = nonNil(*l)
		}
		mods = append(mods, m)
	}
	idx.Modules = mods
	if idx.Name == "" {
		idx.Name = base.Host
	}
	return &idx, warnings, nil
}
