package plugins

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/proc"
)

// External runs an installed plugin package as a subprocess.
//
// Protocol: the task is passed as JSON on stdin and as KF_* environment
// variables. The process reports on stdout with lines prefixed "KF ":
//
//	KF stage encoding
//	KF progress 0.42
//	KF log warn something odd
//	KF result {"output":"out.mkv","name":"Movie.mkv","note":"…","skipped":false}
//
// Any other stdout line is forwarded to the job log; stderr is captured and
// attached to failures.
type External struct {
	Pkg *Package
	Dir string
}

// Manifest implements plugin.Executor.
func (e *External) Manifest() plugin.Manifest { return e.Pkg.PluginManifest() }

// Accepts implements plugin.Executor using the package's declarative match rules.
func (e *External) Accepts(c plugin.Candidate, cfg plugin.Config) (bool, string) {
	exts := e.Pkg.Match.Extensions
	if v := cfg.String("extensions"); v != "" {
		exts = strings.Split(v, ",")
	}
	ok := len(exts) == 0
	for _, x := range exts {
		x = strings.ToLower(strings.TrimSpace(x))
		if !strings.HasPrefix(x, ".") {
			x = "." + x
		}
		ok = ok || x == c.Ext
	}
	if !ok {
		return false, "extension not handled"
	}
	if e.Pkg.Match.RequireVideo && !c.Probe.HasVideo() {
		return false, "no video stream"
	}
	if c.Probe != nil {
		for _, sc := range e.Pkg.Match.SkipCodecs {
			if strings.EqualFold(sc, c.Probe.Codec) {
				return false, "codec " + c.Probe.Codec + " skipped"
			}
		}
	}
	return true, ""
}

type taskJSON struct {
	JobID     int64         `json:"job_id"`
	Input     string        `json:"input"`
	RelPath   string        `json:"rel_path"`
	WorkDir   string        `json:"work_dir"`
	PluginDir string        `json:"plugin_dir"`
	Config    plugin.Config `json:"config"`
	Probe     any           `json:"probe"`
	Hardware  any           `json:"hardware"`
}

type resultJSON struct {
	Output  string `json:"output"`
	Name    string `json:"name"`
	Note    string `json:"note"`
	Skipped bool   `json:"skipped"`
}

// Execute implements plugin.Executor.
func (e *External) Execute(ctx context.Context, t *plugin.Task, r plugin.Reporter) (*plugin.Result, error) {
	if to := e.Pkg.Exec.TimeoutMinutes; to > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(to)*time.Minute)
		defer cancel()
	}
	// The process runs inside the work dir, so every path it is given must be absolute.
	pluginDir, err := filepath.Abs(e.Dir)
	if err != nil {
		return nil, err
	}
	input, _ := filepath.Abs(t.InputPath)
	workDir, _ := filepath.Abs(t.WorkDir)
	tt := *t
	tt.InputPath, tt.WorkDir = input, workDir
	t = &tt
	argv := append([]string(nil), e.Pkg.Exec.Command...)
	// Arguments naming files inside the package (e.g. ["bash","run.sh"] or
	// ["./bin/tool"]) are resolved to absolute paths, since the process runs in
	// the job's work directory.
	for i, a := range argv {
		if a == "" || filepath.IsAbs(a) || strings.HasPrefix(a, "-") {
			continue
		}
		if p := filepath.Join(pluginDir, a); fileExists(p) {
			argv[i] = p
		}
	}
	task := taskJSON{JobID: t.JobID, Input: t.InputPath, RelPath: t.RelPath, WorkDir: t.WorkDir, PluginDir: pluginDir,
		Config: t.Config, Probe: t.Probe, Hardware: t.Hardware}
	payload, _ := json.Marshal(task)
	cfgJSON, _ := json.Marshal(t.Config)
	probeJSON, _ := json.Marshal(t.Probe)
	dur := 0.0
	if t.Probe != nil {
		dur = t.Probe.Duration
	}

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = t.WorkDir
	cmd.Env = append(os.Environ(),
		"KF_JOB_ID="+strconv.FormatInt(t.JobID, 10),
		"KF_INPUT="+t.InputPath,
		"KF_REL_PATH="+t.RelPath,
		"KF_WORKDIR="+t.WorkDir,
		"KF_PLUGIN_DIR="+pluginDir,
		"KF_CONFIG="+string(cfgJSON),
		"KF_PROBE="+string(probeJSON),
		"KF_DURATION="+strconv.FormatFloat(dur, 'f', 3, 64),
	)
	for k, v := range t.Config {
		cmd.Env = append(cmd.Env, "KF_CFG_"+strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(k))+"="+fmt.Sprint(v))
	}
	cmd.Stdin = strings.NewReader(string(payload))
	setProcessGroup(cmd)
	cmd.WaitDelay = 10 * time.Second
	stderr := proc.NewTail(32 * 1024)
	cmd.Stderr = stderr
	stdout, perr := cmd.StdoutPipe()
	if perr != nil {
		return nil, perr
	}
	r.Log("info", fmt.Sprintf("%s %s: %s", e.Pkg.ID, e.Pkg.Version, strings.Join(argv, " ")))
	if err := cmd.Start(); err != nil {
		return nil, &plugin.Error{Reason: fmt.Sprintf("could not start plugin %s: %v", e.Pkg.ID, err)}
	}
	var res *resultJSON
	var protoErr string
	forwarded := 0
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		rest, ok := strings.CutPrefix(line, "KF ")
		if !ok {
			if forwarded < 500 && strings.TrimSpace(line) != "" {
				r.Log("info", line)
				forwarded++
			}
			continue
		}
		verb, arg, _ := strings.Cut(rest, " ")
		switch verb {
		case "stage":
			r.Stage(strings.TrimSpace(arg))
		case "progress":
			if f, err := strconv.ParseFloat(strings.TrimSpace(arg), 64); err == nil {
				r.Progress(f)
			}
		case "log":
			lvl, msg, _ := strings.Cut(arg, " ")
			if lvl != "info" && lvl != "warn" && lvl != "error" {
				lvl, msg = "info", arg
			}
			r.Log(lvl, msg)
		case "result":
			var rj resultJSON
			if err := json.Unmarshal([]byte(arg), &rj); err != nil {
				protoErr = fmt.Sprintf("plugin printed an invalid result line: %v", err)
			} else {
				res = &rj
			}
		default:
			r.Log("warn", "unknown plugin protocol line: "+line)
		}
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &plugin.Error{Reason: fmt.Sprintf("plugin %s exceeded its %d minute timeout", e.Pkg.ID, e.Pkg.Exec.TimeoutMinutes), LogTail: stderr.String()}
		}
		return nil, ctx.Err()
	}
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return nil, &plugin.Error{Reason: fmt.Sprintf("plugin %s exited with code %d: %s", e.Pkg.ID, code, stderr.ErrorLines(3)), LogTail: stderr.String()}
	}
	if protoErr != "" {
		return nil, &plugin.Error{Reason: protoErr, LogTail: stderr.String()}
	}
	if res == nil {
		return nil, &plugin.Error{Reason: fmt.Sprintf("plugin %s exited successfully but never printed a `KF result {...}` line", e.Pkg.ID), LogTail: stderr.String()}
	}
	if res.Skipped {
		return &plugin.Result{Skipped: true, Note: res.Note}, nil
	}
	out := res.Output
	if !filepath.IsAbs(out) {
		out = filepath.Join(t.WorkDir, out)
	}
	out = filepath.Clean(out)
	if !strings.HasPrefix(out, filepath.Clean(t.WorkDir)+string(os.PathSeparator)) {
		return nil, &plugin.Error{Reason: fmt.Sprintf("plugin %s reported output %q outside its work directory", e.Pkg.ID, res.Output)}
	}
	if !fileExists(out) {
		return nil, &plugin.Error{Reason: fmt.Sprintf("plugin %s reported output %q which does not exist", e.Pkg.ID, res.Output), LogTail: stderr.String()}
	}
	name := res.Name
	if name == "" {
		name = filepath.Base(out)
	}
	return &plugin.Result{OutputPath: out, OutputName: filepath.Base(name), Note: res.Note}, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func lookPath(p string) (string, error) { return exec.LookPath(p) }
