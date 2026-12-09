package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Write-probe file names. They are hidden (the scanner skips dotfiles) and
// persistent: one file per role, rewritten in place on every check.
const (
	NodeWriteProbe        = ".kyberforge-node-write-test"
	CoordinatorWriteProbe = ".kyberforge-write-test"
)

// ProbeWritable checks that dir is writable by rewriting a persistent hidden
// probe file in place (open with O_TRUNC, write, close). It deliberately does
// NOT delete the file afterwards.
//
// Why: deleting a file on an SMB share while any client still holds a handle
// to it makes the SMB client keep it as a hidden ".smbdelete…" file (macOS)
// until the handle closes. Docker Desktop's file sharing on macOS can keep
// handles open after the container has closed the file, so a create+delete
// probe every minute on an SMB-backed destination left a trail of
// .smbdelete files. Rewriting one existing file never triggers that rename.
//
// If an existing probe can't be opened for writing (e.g. it was created by a
// container running with another PUID), the directory may still be writable:
// fall back to a uniquely named temporary file that is removed again.
func ProbeWritable(dir, name string) error {
	p := filepath.Join(dir, name)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err == nil {
		_, werr := fmt.Fprintf(f, "KyberForge write check %s. Safe to ignore; rewritten in place, never deleted.\n", time.Now().UTC().Format(time.RFC3339))
		cerr := f.Close()
		return errors.Join(werr, cerr)
	}
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if _, serr := os.Stat(p); serr != nil {
		return err // the directory itself refused the create
	}
	t, terr := os.CreateTemp(dir, name+"-*")
	if terr != nil {
		return terr
	}
	t.Close()
	_ = os.Remove(t.Name())
	return nil
}
