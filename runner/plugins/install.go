package plugins

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// markerFile records what was installed into a plugin directory.
const markerFile = ".kyberforge-package.json"

// Sync identifies an installed package version; the coordinator sends the
// desired set to nodes on every heartbeat.
type Sync struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

func randSuffix() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// InstallArchive verifies a package archive and atomically installs it into
// dir/<id>. expectID/expectVersion (if non-empty) must match the manifest.
// The archive is kept as dir/.archives/<id>.zip for node sync.
func InstallArchive(archive, dir, expectID, expectVersion, sha string) (*Package, []byte, error) {
	raw, err := ReadArchiveManifest(archive)
	if err != nil {
		return nil, nil, err
	}
	pkg, err := ParsePackage(raw)
	if err != nil {
		return nil, nil, err
	}
	if expectID != "" && pkg.ID != expectID {
		return nil, nil, fmt.Errorf("manifest id %q does not match repository entry %q", pkg.ID, expectID)
	}
	if expectVersion != "" && pkg.Version != expectVersion {
		return nil, nil, fmt.Errorf("manifest version %q does not match repository entry version %q", pkg.Version, expectVersion)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".archives"), 0o755); err != nil {
		return nil, nil, err
	}
	staging := filepath.Join(dir, ".staging-"+pkg.ID+"-"+randSuffix())
	defer os.RemoveAll(staging)
	if err := SafeExtract(archive, staging); err != nil {
		return nil, nil, err
	}
	entry := filepath.Join(staging, pkg.Exec.Command[0])
	if !filepath.IsAbs(pkg.Exec.Command[0]) && !fileExists(entry) {
		// Allow interpreters on PATH (e.g. ["sh","run.sh"]): then the script must exist.
		if len(pkg.Exec.Command) < 2 || !fileExists(filepath.Join(staging, pkg.Exec.Command[1])) {
			if _, lerr := lookPath(pkg.Exec.Command[0]); lerr != nil {
				return nil, nil, fmt.Errorf("exec.command %q is neither a file in the package nor a program on PATH", pkg.Exec.Command[0])
			}
		}
	}
	m, _ := json.Marshal(Sync{ID: pkg.ID, Version: pkg.Version, SHA256: sha})
	if err := os.WriteFile(filepath.Join(staging, markerFile), m, 0o644); err != nil {
		return nil, nil, err
	}
	final := filepath.Join(dir, pkg.ID)
	old := ""
	if _, err := os.Stat(final); err == nil {
		old = filepath.Join(dir, ".old-"+pkg.ID+"-"+randSuffix())
		if err := os.Rename(final, old); err != nil {
			return nil, nil, fmt.Errorf("replace existing install: %w", err)
		}
	}
	if err := os.Rename(staging, final); err != nil {
		if old != "" {
			_ = os.Rename(old, final)
		}
		return nil, nil, fmt.Errorf("activate install: %w", err)
	}
	if old != "" {
		_ = os.RemoveAll(old)
	}
	if err := copyFile(archive, filepath.Join(dir, ".archives", pkg.ID+".zip")); err != nil {
		return nil, nil, fmt.Errorf("keep archive for node sync: %w", err)
	}
	return pkg, raw, nil
}

// LoadInstalled loads an installed package from dir/<id>.
func LoadInstalled(dir, id string) (*External, *Sync, error) {
	pdir := filepath.Join(dir, id)
	var raw []byte
	var err error
	for _, m := range ManifestFiles {
		if raw, err = os.ReadFile(filepath.Join(pdir, m)); err == nil {
			break
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("plugin directory %s has no manifest: %w", pdir, err)
	}
	pkg, err := ParsePackage(raw)
	if err != nil {
		return nil, nil, err
	}
	if pkg.ID != id {
		return nil, nil, fmt.Errorf("directory %s contains manifest for %q", pdir, pkg.ID)
	}
	var mk Sync
	if b, err := os.ReadFile(filepath.Join(pdir, markerFile)); err == nil {
		_ = json.Unmarshal(b, &mk)
	}
	return &External{Pkg: pkg, Dir: pdir}, &mk, nil
}

// Remove deletes an installed package and its archive.
func Remove(dir, id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid plugin id %q", id)
	}
	_ = os.Remove(filepath.Join(dir, ".archives", id+".zip"))
	return os.RemoveAll(filepath.Join(dir, id))
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
