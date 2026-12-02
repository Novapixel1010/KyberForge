package plugins

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/novapixel1010/kyberforge/runner/plugin"
)

// NodeSync keeps a remote node's installed packages identical to the
// coordinator's: missing or outdated packages are downloaded, checksum-verified
// and safely extracted; removed ones are deleted.
type NodeSync struct {
	Dir      string
	Registry *plugin.Registry
	Log      *slog.Logger
	// Fetch streams the package archive for id from the coordinator.
	Fetch func(ctx context.Context, id string, w io.Writer) error

	mu     sync.Mutex
	have   map[string]Sync
	errors map[string]string
}

// LoadLocal registers packages already present on disk.
func (n *NodeSync) LoadLocal() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.have, n.errors = map[string]Sync{}, map[string]string{}
	entries, _ := os.ReadDir(n.Dir)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		ext, mk, err := LoadInstalled(n.Dir, e.Name())
		if err != nil {
			n.Log.Warn("ignoring broken local plugin", "plugin", e.Name(), "err", err)
			continue
		}
		n.Registry.Register(ext)
		n.have[ext.Pkg.ID] = *mk
	}
}

// Apply converges on the desired set. It returns true if anything changed.
func (n *NodeSync) Apply(ctx context.Context, desired []Sync) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.have == nil {
		n.have, n.errors = map[string]Sync{}, map[string]string{}
	}
	changed := false
	want := map[string]bool{}
	for _, d := range desired {
		want[d.ID] = true
		if cur, ok := n.have[d.ID]; ok && cur.SHA256 == d.SHA256 && cur.Version == d.Version {
			continue
		}
		if err := n.install(ctx, d); err != nil {
			msg := err.Error()
			if n.errors[d.ID] != msg {
				n.Log.Error("plugin sync failed", "plugin", d.ID, "version", d.Version, "err", err)
				n.errors[d.ID] = msg
				changed = true
			}
			continue
		}
		delete(n.errors, d.ID)
		n.Log.Info("plugin synced from coordinator", "plugin", d.ID, "version", d.Version)
		changed = true
	}
	for id := range n.have {
		if !want[id] {
			n.Registry.Unregister(id)
			if err := Remove(n.Dir, id); err != nil {
				n.Log.Warn("remove plugin", "plugin", id, "err", err)
			}
			delete(n.have, id)
			n.Log.Info("plugin removed (uninstalled on coordinator)", "plugin", id)
			changed = true
		}
	}
	for id := range n.errors {
		if !want[id] {
			delete(n.errors, id)
			changed = true
		}
	}
	return changed
}

func (n *NodeSync) install(ctx context.Context, d Sync) error {
	if err := os.MkdirAll(filepath.Join(n.Dir, ".downloads"), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Join(n.Dir, ".downloads"), d.ID+"-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = n.Fetch(ctx, d.ID, f)
	f.Close()
	if err != nil {
		return fmt.Errorf("download package: %w", err)
	}
	sum, err := FileSHA256(f.Name())
	if err != nil {
		return err
	}
	if d.SHA256 != "" && sum != d.SHA256 {
		return fmt.Errorf("checksum mismatch: coordinator advertises %s, received %s", d.SHA256, sum)
	}
	pkg, _, err := InstallArchive(f.Name(), n.Dir, d.ID, d.Version, sum)
	if err != nil {
		return err
	}
	n.Registry.Register(&External{Pkg: pkg, Dir: filepath.Join(n.Dir, pkg.ID)})
	n.have[d.ID] = Sync{ID: d.ID, Version: d.Version, SHA256: sum}
	return nil
}

// Errors returns a copy of current sync errors.
func (n *NodeSync) Errors() map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]string{}
	for k, v := range n.errors {
		out[k] = v
	}
	return out
}
