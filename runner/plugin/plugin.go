// Package plugin defines the task plugin contract. The queue, scheduler, node
// protocol and UI are plugin-agnostic: a new task type (e.g. lz4) only needs to
// implement Executor and register itself.
package plugin

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/novapixel1010/kyberforge/runner/probe"
)

// FieldType is the input type of a schema-driven settings field.
type FieldType string

const (
	FieldString FieldType = "string"
	FieldInt    FieldType = "int"
	FieldBool   FieldType = "bool"
	FieldSelect FieldType = "select"
)

// Option is a choice for a select field.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Field describes one configurable setting; the UI renders forms from these.
type Field struct {
	Key     string    `json:"key"`
	Label   string    `json:"label"`
	Type    FieldType `json:"type"`
	Default any       `json:"default"`
	Help    string    `json:"help,omitempty"`
	// Placeholder is example text shown inside an empty input.
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []Option `json:"options,omitempty"`
	Min         *int     `json:"min,omitempty"`
	Max         *int     `json:"max,omitempty"`
	Group       string   `json:"group,omitempty"`
	// ShowIf hides the field unless another field has one of the listed values.
	ShowIf map[string][]string `json:"show_if,omitempty"`
	// Note renders a live, read-only line directly beneath the input,
	// e.g. "Encoder: libsvtav1", derived from the current form values.
	Note *FieldNote `json:"note,omitempty"`
}

// FieldNote is a computed hint shown under a field: "<Label>: <Map[value of From]>".
type FieldNote struct {
	Label  string              `json:"label"`
	From   string              `json:"from"`              // field whose current value selects the text
	Map    map[string]string   `json:"map"`               // value of From -> text (falls back to the raw value)
	ShowIf map[string][]string `json:"show_if,omitempty"` // only show the note under these conditions
}

// Manifest describes a plugin.
type Manifest struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Author      string   `json:"author"`
	Builtin     bool     `json:"builtin"`
	Default     bool     `json:"default"`  // installed and enabled on first start
	Requires    []string `json:"requires"` // binaries that must exist on the node
	Fields      []Field  `json:"fields"`
	Tags        []string `json:"tags"`
	Icon        string   `json:"icon,omitempty"`
}

// Candidate is a file the scanner offers to plugins.
type Candidate struct {
	Path  string
	Ext   string // lower-case, with dot
	Size  int64
	Probe *probe.Info // nil when the file isn't media or probing failed
}

// Task is a leased job handed to a plugin for execution.
type Task struct {
	JobID     int64
	InputPath string // local path to the input file on this node
	RelPath   string // path relative to the library root
	WorkDir   string // private scratch directory; deleted after the job
	Probe     *probe.Info
	Config    Config
	Hardware  Hardware
}

// Hardware is the subset of node capabilities useful to plugins.
type Hardware struct {
	RenderDevices []string
	NvidiaGPUs    []string
	HWEncoders    []string
}

// Reporter lets a plugin publish its progress and log lines.
type Reporter interface {
	Stage(name string)
	Progress(fraction float64)
	Log(level, msg string)
}

// Result is what a plugin produced.
type Result struct {
	// OutputPath is the produced file inside WorkDir. Empty with Skipped=true.
	OutputPath string
	// OutputName is the destination file name (no directory). Empty keeps the
	// source file name.
	OutputName string
	// Skipped means there was nothing to do; the source is passed through.
	Skipped bool
	// Note is a short human-readable summary shown in the UI.
	Note string
	// Width/Height of the primary output's video, when known.
	Width, Height int
	// Codec of the primary output's video, when known.
	Codec string
	// Extra are additional files produced next to the primary output (e.g.
	// the FFmpeg plugin's secondary, more compatible copy). They are delivered
	// all-or-nothing together with the primary output.
	Extra []Output
}

// Output describes an additional produced file.
type Output struct {
	Role       string // e.g. "secondary"
	Path       string // produced file inside WorkDir
	Name       string // destination file name (no directory); must differ from the primary's
	Note       string
	Width      int
	Height     int
	Codec      string
	Downscaled bool
}

// ConfigValidator is implemented by plugins that need checks beyond the
// field schema (e.g. cross-field rules). It receives the resolved config.
type ConfigValidator interface {
	ValidateConfig(cfg Config) error
}

// Error carries a user-facing failure reason plus captured process output.
type Error struct {
	Reason  string
	LogTail string
}

func (e *Error) Error() string { return e.Reason }

// Executor is the interface every task plugin implements.
type Executor interface {
	Manifest() Manifest
	// Accepts decides whether a scanned file should become a job for this plugin.
	Accepts(c Candidate, cfg Config) (bool, string)
	// Execute performs the work. It must honour ctx cancellation.
	Execute(ctx context.Context, t *Task, r Reporter) (*Result, error)
}

// Config is a plugin configuration with defaults applied from its manifest.
type Config map[string]any

// String returns a string setting.
func (c Config) String(k string) string {
	switch v := c[k].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// Int returns an integer setting.
func (c Config) Int(k string) int {
	switch v := c[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case string:
		var n int
		fmt.Sscanf(v, "%d", &n)
		return n
	}
	return 0
}

// Bool returns a boolean setting.
func (c Config) Bool(k string) bool {
	switch v := c[k].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	case float64:
		return v != 0
	}
	return false
}

// Resolve merges stored values over manifest defaults, coercing types and
// dropping unknown keys.
func Resolve(m Manifest, stored map[string]any) Config {
	cfg := Config{}
	for _, f := range m.Fields {
		v, ok := stored[f.Key]
		if !ok || v == nil {
			cfg[f.Key] = f.Default
			continue
		}
		tmp := Config{"v": v}
		switch f.Type {
		case FieldInt:
			n := tmp.Int("v")
			if f.Min != nil && n < *f.Min {
				n = *f.Min
			}
			if f.Max != nil && n > *f.Max {
				n = *f.Max
			}
			cfg[f.Key] = n
		case FieldBool:
			cfg[f.Key] = tmp.Bool("v")
		case FieldSelect:
			s := tmp.String("v")
			valid := false
			for _, o := range f.Options {
				if o.Value == s {
					valid = true
				}
			}
			if valid {
				cfg[f.Key] = s
			} else {
				cfg[f.Key] = f.Default
			}
		default:
			cfg[f.Key] = tmp.String("v")
		}
	}
	return cfg
}

// Validate checks a config against the manifest.
func Validate(m Manifest, stored map[string]any) error {
	known := map[string]Field{}
	for _, f := range m.Fields {
		known[f.Key] = f
	}
	for k, v := range stored {
		f, ok := known[k]
		if !ok {
			return fmt.Errorf("unknown setting %q", k)
		}
		if f.Type == FieldSelect {
			s := Config{"v": v}.String("v")
			ok := false
			for _, o := range f.Options {
				ok = ok || o.Value == s
			}
			if !ok {
				return fmt.Errorf("%s: %q is not a valid option", f.Label, s)
			}
		}
		if f.Type == FieldInt {
			n := Config{"v": v}.Int("v")
			if (f.Min != nil && n < *f.Min) || (f.Max != nil && n > *f.Max) {
				return fmt.Errorf("%s: %d is out of range", f.Label, n)
			}
		}
	}
	return nil
}

// Compiled plugin modules register themselves from init(), like Caddy
// modules. A module is only present in a binary if its package is imported by
// the build's main package, so adding or removing one requires a rebuild.
var (
	modMu   sync.Mutex
	modules []Executor
)

// RegisterModule registers a compiled plugin module. Call it from init().
func RegisterModule(e Executor) {
	modMu.Lock()
	defer modMu.Unlock()
	id := e.Manifest().ID
	for _, m := range modules {
		if m.Manifest().ID == id {
			panic("plugin: module " + id + " registered twice")
		}
	}
	modules = append(modules, e)
}

// Modules returns the plugin modules compiled into this binary.
func Modules() []Executor {
	modMu.Lock()
	defer modMu.Unlock()
	return append([]Executor(nil), modules...)
}

// Registry holds the available (catalogue) plugins.
type Registry struct {
	mu      sync.RWMutex
	plugins map[string]Executor
}

// NewRegistry builds a registry from executors.
func NewRegistry(execs ...Executor) *Registry {
	r := &Registry{plugins: map[string]Executor{}}
	for _, e := range execs {
		r.Register(e)
	}
	return r
}

// Register adds an executor.
func (r *Registry) Register(e Executor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.plugins[e.Manifest().ID] = e
}

// Unregister removes an executor (repository plugin uninstall).
func (r *Registry) Unregister(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.plugins, id)
}

// Get looks up an executor by id.
func (r *Registry) Get(id string) (Executor, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.plugins[id]
	return e, ok
}

// All returns executors sorted by id.
func (r *Registry) All() []Executor {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Executor, 0, len(r.plugins))
	for _, e := range r.plugins {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest().ID < out[j].Manifest().ID })
	return out
}

// MatchGlobs reports whether the base name of path matches any comma-separated glob.
func MatchGlobs(path, globs string) bool {
	base := strings.ToLower(filepath.Base(path))
	for _, g := range strings.Split(globs, ",") {
		g = strings.ToLower(strings.TrimSpace(g))
		if g == "" {
			continue
		}
		if ok, _ := filepath.Match(g, base); ok {
			return true
		}
	}
	return false
}

// IntPtr is a helper for Field.Min/Max.
func IntPtr(n int) *int { return &n }
