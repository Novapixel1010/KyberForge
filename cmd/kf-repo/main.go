// Command kf-repo builds a KyberForge plugin repository: it validates every
// plugin folder, packs it into a deterministic zip and writes repo.json with
// checksums, inlined description/changelog and version history.
//
//	go run ./cmd/kf-repo -src repo/plugins -out repo -name "KyberForge Official"
//
// Host the -out directory anywhere (GitHub raw, nginx, S3) and add the URL of
// repo.json under Settings → Plugins → Manage Repositories.
package main

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugins"
)

func main() {
	src := flag.String("src", "repo/plugins", "directory containing one folder per plugin")
	out := flag.String("out", "repo", "output directory for repo.json and dist/")
	name := flag.String("name", "KyberForge Official", "repository name")
	desc := flag.String("description", "Official plugins maintained by the KyberForge project.", "repository description")
	home := flag.String("homepage", "https://github.com/novapixel1010/kyberforge", "repository homepage")
	flag.Parse()
	if err := run(*src, *out, *name, *desc, *home); err != nil {
		fmt.Fprintln(os.Stderr, "kf-repo:", err)
		os.Exit(1)
	}
}

func run(src, out, name, desc, home string) error {
	dirs, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	dist := filepath.Join(out, "dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		return err
	}
	idx := plugins.Index{Name: name, Description: desc, Homepage: home}
	for _, d := range dirs {
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			continue
		}
		dir := filepath.Join(src, d.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		pkg, err := plugins.ParsePackage(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		if pkg.ID != d.Name() {
			return fmt.Errorf("%s: folder name must equal plugin id %q", dir, pkg.ID)
		}
		zipName := fmt.Sprintf("%s-%s.zip", pkg.ID, pkg.Version)
		zipPath := filepath.Join(dist, zipName)
		if err := zipDir(dir, zipPath); err != nil {
			return err
		}
		sum, err := plugins.FileSHA256(zipPath)
		if err != nil {
			return err
		}
		st, _ := os.Stat(zipPath)
		e := plugins.Entry{ID: pkg.ID, Name: pkg.Name, Version: pkg.Version, Author: pkg.Author, Summary: pkg.Summary,
			Tags: pkg.Tags, Platforms: pkg.Platforms, GPUs: pkg.GPUs, Requires: pkg.Requires,
			DownloadURL: "dist/" + zipName, SHA256: sum, Size: st.Size(), Homepage: home}
		if b, err := os.ReadFile(filepath.Join(dir, "description.md")); err == nil {
			e.Description = string(b)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "changelog.md")); err == nil {
			e.Changelog = string(b)
			e.Versions = parseChangelog(string(b))
		}
		if b, err := os.ReadFile(filepath.Join(dir, "icon.svg")); err == nil {
			e.Icon = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(b)
		}
		idx.Plugins = append(idx.Plugins, e)
		fmt.Printf("packed %-20s %-8s %s\n", pkg.ID, pkg.Version, sum[:16])
	}
	sort.Slice(idx.Plugins, func(i, j int) bool { return idx.Plugins[i].ID < idx.Plugins[j].ID })
	b, _ := json.MarshalIndent(idx, "", "  ")
	return os.WriteFile(filepath.Join(out, "repo.json"), append(b, '\n'), 0o644)
}

// parseChangelog reads "## 1.2.0 - 2026-01-01" headings and their bullet lists.
func parseChangelog(md string) []plugins.VersionInfo {
	var out []plugins.VersionInfo
	for _, line := range strings.Split(md, "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			v, date, _ := strings.Cut(h, " - ")
			out = append(out, plugins.VersionInfo{Version: strings.TrimSpace(v), Date: strings.TrimSpace(date)})
		} else if len(out) > 0 && strings.HasPrefix(strings.TrimSpace(line), "- ") {
			n := &out[len(out)-1].Notes
			if *n != "" {
				*n += "\n"
			}
			*n += strings.TrimPrefix(strings.TrimSpace(line), "- ")
		}
	}
	return out
}

// zipDir writes a deterministic archive (sorted entries, fixed timestamps).
func zipDir(dir, dst string) error {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlinks are not allowed in plugin packages", p)
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(files)
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, p := range files {
		rel, _ := filepath.Rel(dir, p)
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		h, _ := zip.FileInfoHeader(info)
		h.Name = filepath.ToSlash(rel)
		h.Method = zip.Deflate
		h.Modified = stamp
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	return zw.Close()
}
