// Package plugins implements the plugin marketplace: repository indexes,
// verified and Zip-Slip-safe package installation, the exec-based executor
// that runs installed packages, and syncing packages to worker nodes.
package plugins

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/novapixel1010/kyberforge/runner/plugin"
)

// ManifestFiles are the accepted manifest names at the package root.
var ManifestFiles = []string{"plugin.json", "info.json"}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)

// Package is the plugin.json manifest of an installable plugin package.
//
//	{
//	  "id": "remux-mp4", "name": "Remux to MP4", "version": "1.0.0",
//	  "author": "...", "summary": "...", "tags": ["video"],
//	  "requires": ["ffmpeg"], "platforms": ["linux/amd64"], "gpus": [],
//	  "exec": {"command": ["sh", "run.sh"], "timeout_minutes": 240},
//	  "match": {"extensions": [".mkv"], "require_video": true},
//	  "fields": [ ...same schema as built-in plugin settings... ]
//	}
type Package struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Author      string         `json:"author"`
	Summary     string         `json:"summary"`
	Description string         `json:"description"`
	Tags        []string       `json:"tags"`
	Requires    []string       `json:"requires"`
	Platforms   []string       `json:"platforms"`
	GPUs        []string       `json:"gpus"`
	Exec        Exec           `json:"exec"`
	Match       Match          `json:"match"`
	Fields      []plugin.Field `json:"fields"`
}

// Exec describes how a package is run.
type Exec struct {
	Command        []string `json:"command"`
	TimeoutMinutes int      `json:"timeout_minutes"`
}

// Match declares which library files a package accepts.
type Match struct {
	Extensions   []string `json:"extensions"`
	RequireVideo bool     `json:"require_video"`
	SkipCodecs   []string `json:"skip_codecs"`
}

// ParsePackage decodes and validates a manifest.
func ParsePackage(b []byte) (*Package, error) {
	var p Package
	dec := json.NewDecoder(strings.NewReader(string(b)))
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("manifest is not valid JSON: %w", err)
	}
	return &p, p.Validate()
}

// Validate checks the manifest is complete and safe to run.
func (p *Package) Validate() error {
	var errs []string
	if !idRe.MatchString(p.ID) {
		errs = append(errs, fmt.Sprintf("id %q must match %s", p.ID, idRe))
	}
	if strings.TrimSpace(p.Name) == "" {
		errs = append(errs, "name is required")
	}
	if strings.TrimSpace(p.Version) == "" {
		errs = append(errs, "version is required")
	}
	if len(p.Exec.Command) == 0 || strings.TrimSpace(p.Exec.Command[0]) == "" {
		errs = append(errs, "exec.command is required")
	}
	seen := map[string]bool{}
	for i, f := range p.Fields {
		switch f.Type {
		case plugin.FieldString, plugin.FieldInt, plugin.FieldBool:
		case plugin.FieldSelect:
			if len(f.Options) == 0 {
				errs = append(errs, fmt.Sprintf("fields[%d] %q: select needs options", i, f.Key))
			}
		default:
			errs = append(errs, fmt.Sprintf("fields[%d] %q: unknown type %q", i, f.Key, f.Type))
		}
		if f.Note != nil && f.Note.From == "" {
			errs = append(errs, fmt.Sprintf("fields[%d] %q: note.from is required", i, f.Key))
		}
		if f.Key == "" || seen[f.Key] {
			errs = append(errs, fmt.Sprintf("fields[%d]: missing or duplicate key %q", i, f.Key))
		}
		seen[f.Key] = true
	}
	for i, e := range p.Match.Extensions {
		e = strings.ToLower(strings.TrimSpace(e))
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		p.Match.Extensions[i] = e
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid plugin manifest: %s", strings.Join(errs, "; "))
	}
	return nil
}

// PluginManifest converts to the executor manifest used by the UI and registry.
func (p *Package) PluginManifest() plugin.Manifest {
	desc := p.Summary
	if desc == "" {
		desc = p.Description
	}
	return plugin.Manifest{ID: p.ID, Name: p.Name, Version: p.Version, Description: desc, Author: p.Author,
		Requires: nonNil(p.Requires), Fields: p.Fields, Tags: nonNil(p.Tags)}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// CompareVersions compares dotted versions numerically where possible
// ("1.10.0" > "1.9.2"). Returns -1, 0 or 1.
func CompareVersions(a, b string) int {
	as := strings.Split(strings.TrimPrefix(a, "v"), ".")
	bs := strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y string
		if i < len(as) {
			x = as[i]
		}
		if i < len(bs) {
			y = bs[i]
		}
		if x == "" {
			x = "0"
		}
		if y == "" {
			y = "0"
		}
		var xn, yn int
		_, ex := fmt.Sscanf(x, "%d", &xn)
		_, ey := fmt.Sscanf(y, "%d", &yn)
		switch {
		case ex == nil && ey == nil && xn != yn:
			if xn < yn {
				return -1
			}
			return 1
		case (ex != nil || ey != nil) && x != y:
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
