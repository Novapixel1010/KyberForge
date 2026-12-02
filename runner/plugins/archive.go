package plugins

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Extraction limits protect against zip bombs.
const (
	MaxArchiveBytes   = 200 << 20 // download size
	MaxExtractedBytes = 500 << 20
	MaxArchiveFiles   = 2000
)

// FileSHA256 returns the hex SHA-256 of a file.
func FileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// safeName validates an archive entry name and returns it cleaned. It rejects
// absolute paths, drive letters, backslash tricks and any ".." traversal
// (Zip Slip).
func safeName(name string) (string, error) {
	if strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("unsafe path %q in archive: NUL byte", name)
	}
	n := strings.ReplaceAll(name, `\`, "/")
	if strings.HasPrefix(n, "/") || (len(n) > 1 && n[1] == ':') {
		return "", fmt.Errorf("unsafe path %q in archive: absolute path", name)
	}
	for _, part := range strings.Split(n, "/") {
		if part == ".." {
			return "", fmt.Errorf("unsafe path %q in archive: path traversal (Zip Slip)", name)
		}
	}
	c := path.Clean(n)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("unsafe path %q in archive", name)
	}
	return c, nil
}

// manifestPrefix finds the manifest and returns the directory prefix to strip
// (packages may be zipped with a single top-level folder).
func manifestPrefix(files []*zip.File) (prefix, manifest string, err error) {
	names := map[string]bool{}
	for _, f := range files {
		if n, e := safeName(f.Name); e == nil {
			names[n] = true
		}
	}
	for _, m := range ManifestFiles {
		if names[m] {
			return "", m, nil
		}
	}
	// Single top-level directory?
	top := ""
	for n := range names {
		first, _, _ := strings.Cut(n, "/")
		if top == "" {
			top = first
		} else if top != first {
			top = ""
			break
		}
	}
	if top != "" {
		for _, m := range ManifestFiles {
			if names[top+"/"+m] {
				return top + "/", m, nil
			}
		}
	}
	return "", "", fmt.Errorf("archive has no %s or %s at its root", ManifestFiles[0], ManifestFiles[1])
}

// ReadArchiveManifest returns the raw manifest bytes from a package archive.
func ReadArchiveManifest(zipPath string) ([]byte, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("not a valid zip archive: %w", err)
	}
	defer zr.Close()
	prefix, mf, err := manifestPrefix(zr.File)
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if n, _ := safeName(f.Name); n == prefix+mf {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, 1<<20))
		}
	}
	return nil, fmt.Errorf("manifest %s not readable", mf)
}

// SafeExtract unpacks zipPath into dest (which must not exist), validating every
// entry. Symlinks and special files are rejected.
func SafeExtract(zipPath, dest string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("not a valid zip archive: %w", err)
	}
	defer zr.Close()
	if len(zr.File) > MaxArchiveFiles {
		return fmt.Errorf("archive has %d entries (limit %d)", len(zr.File), MaxArchiveFiles)
	}
	prefix, _, err := manifestPrefix(zr.File)
	if err != nil {
		return err
	}
	// Validate everything before writing anything.
	var total uint64
	for _, f := range zr.File {
		if _, err := safeName(f.Name); err != nil {
			return err
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("archive entry %q is a symlink; symlinks are not allowed", f.Name)
		}
		if !mode.IsRegular() && !mode.IsDir() {
			return fmt.Errorf("archive entry %q is not a regular file", f.Name)
		}
		total += f.UncompressedSize64
		if total > MaxExtractedBytes {
			return fmt.Errorf("archive expands beyond %d MiB", MaxExtractedBytes>>20)
		}
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return err
	}
	var written int64
	for _, f := range zr.File {
		n, _ := safeName(f.Name)
		if prefix != "" {
			if n == strings.TrimSuffix(prefix, "/") {
				continue
			}
			n = strings.TrimPrefix(n, prefix)
		}
		target := filepath.Join(absDest, filepath.FromSlash(n))
		// Defence in depth: the joined path must stay inside dest.
		if target != absDest && !strings.HasPrefix(target, absDest+string(os.PathSeparator)) {
			return fmt.Errorf("archive entry %q escapes the plugin directory", f.Name)
		}
		if f.Mode().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		perm := os.FileMode(0o644)
		if f.Mode()&0o111 != 0 {
			perm = 0o755
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("read %s: %w", f.Name, err)
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
		if err != nil {
			rc.Close()
			return err
		}
		// Limit actual bytes too: header sizes can lie.
		nw, err := io.Copy(out, io.LimitReader(rc, MaxExtractedBytes-written+1))
		rc.Close()
		out.Close()
		if err != nil {
			return fmt.Errorf("extract %s: %w", f.Name, err)
		}
		written += nw
		if written > MaxExtractedBytes {
			return fmt.Errorf("archive expands beyond %d MiB", MaxExtractedBytes>>20)
		}
	}
	return nil
}
