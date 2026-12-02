// Package lz4 is a non-media task plugin that compresses or decompresses files
// with the lz4 CLI. It exists to prove the plugin contract is task-agnostic.
package lz4

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/proc"
)

// ID is the plugin identifier.
const ID = "lz4"

// Binary is the lz4 executable name or path.
var Binary = "lz4"

func init() { plugin.RegisterModule(New()) }

// Plugin compresses/decompresses with lz4.
type Plugin struct{}

// New returns the lz4 plugin.
func New() *Plugin { return &Plugin{} }

// Manifest implements plugin.Executor.
func (p *Plugin) Manifest() plugin.Manifest {
	return plugin.Manifest{
		ID:          ID,
		Name:        "LZ4 Compression",
		Version:     "1.0.0",
		Description: "Compress matching files to .lz4, or decompress .lz4 archives, using the lz4 CLI.",
		Author:      "KyberForge",
		Builtin:     true,
		Requires:    []string{"lz4"},
		Tags:        []string{"compression"},
		Fields: []plugin.Field{
			{Key: "mode", Label: "Mode", Type: plugin.FieldSelect, Default: "compress",
				Options: []plugin.Option{{Value: "compress", Label: "Compress"}, {Value: "decompress", Label: "Decompress (.lz4)"}}},
			{Key: "level", Label: "Compression level", Type: plugin.FieldInt, Default: 1, Min: plugin.IntPtr(1), Max: plugin.IntPtr(12),
				Help: "1 is fastest, 9–12 enable LZ4-HC.", ShowIf: map[string][]string{"mode": {"compress"}}},
			{Key: "patterns", Label: "File patterns", Type: plugin.FieldString, Default: "*.log,*.tar,*.csv,*.json",
				Help: "Comma-separated globs matched against file names (compress mode).", ShowIf: map[string][]string{"mode": {"compress"}}},
		},
	}
}

// Accepts implements plugin.Executor.
func (p *Plugin) Accepts(c plugin.Candidate, cfg plugin.Config) (bool, string) {
	if cfg.String("mode") == "decompress" {
		if c.Ext == ".lz4" {
			return true, ""
		}
		return false, "not an .lz4 file"
	}
	if c.Ext == ".lz4" {
		return false, "already compressed"
	}
	if plugin.MatchGlobs(c.Path, cfg.String("patterns")) {
		return true, ""
	}
	return false, "does not match lz4 patterns"
}

type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// Execute implements plugin.Executor.
func (p *Plugin) Execute(ctx context.Context, t *plugin.Task, r plugin.Reporter) (*plugin.Result, error) {
	in, err := os.Open(t.InputPath)
	if err != nil {
		return nil, &plugin.Error{Reason: "open input: " + err.Error()}
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return nil, err
	}
	base := filepath.Base(t.InputPath)
	var args []string
	var outName, stage string
	if t.Config.String("mode") == "decompress" {
		args = []string{"-d", "-c"}
		outName = strings.TrimSuffix(base, filepath.Ext(base))
		stage = "decompressing"
	} else {
		args = []string{"-c", "-" + strconv.Itoa(t.Config.Int("level"))}
		outName = base + ".lz4"
		stage = "compressing"
	}
	outPath := filepath.Join(t.WorkDir, outName)
	out, err := os.Create(outPath)
	if err != nil {
		return nil, &plugin.Error{Reason: "create output: " + err.Error()}
	}
	defer out.Close()

	r.Stage(stage)
	r.Log("info", fmt.Sprintf("lz4 %s < %s > %s", strings.Join(args, " "), t.InputPath, outPath))
	cr := &countingReader{r: in}
	cmd := exec.CommandContext(ctx, Binary, args...)
	cmd.Stdin, cmd.Stdout = cr, out
	stderr := proc.NewTail(8 * 1024)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, &plugin.Error{Reason: "could not start lz4: " + err.Error()}
	}
	done := make(chan struct{})
	go func() {
		tk := time.NewTicker(500 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				if st.Size() > 0 {
					r.Progress(float64(cr.n.Load()) / float64(st.Size()))
				}
			}
		}
	}()
	err = cmd.Wait()
	close(done)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return nil, &plugin.Error{Reason: fmt.Sprintf("lz4 exited with code %d: %s", code, stderr.ErrorLines(2)), LogTail: stderr.String()}
	}
	r.Progress(1)
	ost, _ := out.Stat()
	note := fmt.Sprintf("%s %d → %d bytes", stage, st.Size(), ost.Size())
	return &plugin.Result{OutputPath: outPath, OutputName: outName, Note: note}, nil
}
