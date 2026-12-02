package modules

import (
	"fmt"
	"path/filepath"
	"sort"
)

// PlanModule is one module selected for the next build.
type PlanModule struct {
	Path    string `json:"path"`
	Version string `json:"version,omitempty"` // "" = latest / follows core for core modules
	Replace string `json:"replace,omitempty"` // local directory (plugin development; CLI builds only)
}

// Plan is the desired module set for the next build.
type Plan struct {
	CoreVersion string       `json:"core_version"`
	Modules     []PlanModule `json:"modules"`
	UpdatedTS   int64        `json:"updated_ts"`
}

// PlanFromRunning returns a plan identical to the running binary.
func PlanFromRunning(run []Running) Plan {
	p := Plan{CoreVersion: CoreVersion(), Modules: []PlanModule{}}
	for _, r := range run {
		pm := PlanModule{Path: r.Path}
		if !r.Core && r.Replace == "" {
			pm.Version = r.Version
		}
		p.Modules = append(p.Modules, pm)
	}
	return p
}

// Validate normalises and checks a plan.
func (p *Plan) Validate() error {
	if err := ValidateVersion(p.CoreVersion); err != nil {
		return fmt.Errorf("core version: %w", err)
	}
	seen := map[string]bool{}
	out := []PlanModule{}
	for _, m := range p.Modules {
		if err := ValidatePath(m.Path); err != nil {
			return err
		}
		if err := ValidateVersion(m.Version); err != nil {
			return fmt.Errorf("%s: %w", m.Path, err)
		}
		if m.Replace != "" && !filepath.IsAbs(m.Replace) && m.Replace[0] != '.' {
			return fmt.Errorf("%s: replace must be a local path (./dir, ../dir or /abs/dir)", m.Path)
		}
		if IsCore(m.Path) {
			m.Version = "" // core packages always follow the core version
		}
		if seen[m.Path] {
			continue
		}
		seen[m.Path] = true
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	p.Modules = out
	return nil
}

// Status values for a module.
const (
	StatusActive        = "active"         // in the running build and in the plan
	StatusPendingAdd    = "pending_add"    // selected, not yet compiled in
	StatusPendingRemove = "pending_remove" // compiled in, deselected
	StatusPendingChange = "pending_change" // compiled in, but plan asks for another version/source
	StatusAvailable     = "available"      // neither
)

// Change is one pending difference between the running build and the plan.
type Change struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"` // add | remove | change
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// StatusOf returns the build status of path.
func StatusOf(path string, run []Running, plan Plan) string {
	var r *Running
	for i := range run {
		if run[i].Path == path {
			r = &run[i]
		}
	}
	var pm *PlanModule
	for i := range plan.Modules {
		if plan.Modules[i].Path == path {
			pm = &plan.Modules[i]
		}
	}
	switch {
	case r != nil && pm != nil:
		if differs(*r, *pm) {
			return StatusPendingChange
		}
		return StatusActive
	case pm != nil:
		return StatusPendingAdd
	case r != nil:
		return StatusPendingRemove
	}
	return StatusAvailable
}

func differs(r Running, pm PlanModule) bool {
	if r.Core {
		return pm.Replace != ""
	}
	if pm.Replace != "" {
		return pm.Replace != r.Replace
	}
	return pm.Version != "" && pm.Version != "latest" && pm.Version != r.Version
}

// Diff lists all pending build changes.
func Diff(run []Running, plan Plan) []Change {
	out := []Change{}
	inPlan := map[string]PlanModule{}
	for _, m := range plan.Modules {
		inPlan[m.Path] = m
	}
	for _, r := range run {
		pm, ok := inPlan[r.Path]
		switch {
		case !ok:
			out = append(out, Change{Path: r.Path, Kind: "remove", From: r.Version})
		case differs(r, pm):
			to := pm.Version
			if pm.Replace != "" {
				to = "local " + pm.Replace
			}
			out = append(out, Change{Path: r.Path, Kind: "change", From: r.Version, To: to})
		}
		delete(inPlan, r.Path)
	}
	for _, pm := range plan.Modules {
		if _, ok := inPlan[pm.Path]; ok {
			to := pm.Version
			if to == "" {
				to = "latest"
				if IsCore(pm.Path) {
					to = "core " + plan.CoreVersion
				}
			}
			if pm.Replace != "" {
				to = "local " + pm.Replace
			}
			out = append(out, Change{Path: pm.Path, Kind: "add", To: to})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
