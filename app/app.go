// Package app is the KyberForge program. It is importable so custom builds
// (kfbuild, like xcaddy) can generate a main package that links app plus any
// selection of plugin modules:
//
//	package main
//	import (
//		"github.com/novapixel1010/kyberforge/app"
//		_ "github.com/novapixel1010/kyberforge/runner/plugin/ffmpeg"
//	)
//	func main() { app.Main() }
//
// Commands:
//
//	kyberforge serve         # coordinator: web UI, API, scheduler, scanner and a built-in worker node
//	kyberforge node          # remote worker node that pairs with a coordinator
//	kyberforge list-modules  # plugin modules compiled into this binary
//	kyberforge version
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/novapixel1010/kyberforge/internal/dashpush"
	"github.com/novapixel1010/kyberforge/internal/tlsca"
	"github.com/novapixel1010/kyberforge/internal/version"
	"github.com/novapixel1010/kyberforge/runner"
	"github.com/novapixel1010/kyberforge/runner/modules"
	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/plugin/ffmpeg"
	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/runner/probe"
	"github.com/novapixel1010/kyberforge/server"
	"github.com/novapixel1010/kyberforge/store"
	"github.com/novapixel1010/kyberforge/web"
)

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func newLogger() *slog.Logger {
	var level slog.Level
	if err := level.UnmarshalText([]byte(env("KF_LOG_LEVEL", "info"))); err != nil {
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewTextHandler(os.Stdout, opts)
	if env("KF_LOG_FORMAT", "text") == "json" {
		h = slog.NewJSONHandler(os.Stdout, opts)
	}
	return slog.New(h)
}

func registry() *plugin.Registry {
	if v := os.Getenv("KF_FFMPEG"); v != "" {
		ffmpeg.Binary = v
	}
	if v := os.Getenv("KF_FFPROBE"); v != "" {
		probe.Binary = v
	}
	// Only modules compiled into this binary are available; adding one
	// requires a rebuild (see kfbuild).
	return plugin.NewRegistry(plugin.Modules()...)
}

// Main runs the KyberForge command line.
func Main() {
	mode := env("KF_MODE", "serve")
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		mode, args = args[0], args[1:]
	}
	log := newLogger()
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch mode {
	case "serve", "server":
		err = runServe(ctx, log, args)
	case "node", "worker":
		err = runNode(ctx, log, args)
	case "list-modules", "modules":
		for _, m := range modules.RunningModules() {
			fmt.Printf("%-50s %-12s plugins=%s\n", m.Path, m.Version, strings.Join(m.PluginIDs, ","))
		}
		return
	case "version":
		v := version.Get()
		fmt.Printf("kyberforge %s (commit %s, built %s, %s %s/%s)\n", v.Version, v.Commit, v.BuildDate, v.GoVersion, v.OS, v.Arch)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\nusage: kyberforge [serve|node|list-modules|version] [flags]\n", mode)
		os.Exit(2)
	}
	if err != nil {
		log.Error("exiting with error", "err", err)
		os.Exit(1)
	}
}

func runServe(ctx context.Context, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", env("KF_ADDR", ":8888"), "HTTP listen address (KF_ADDR)")
	dataDir := fs.String("data", env("KF_DATA_DIR", "/config"), "data directory for the database and keys (KF_DATA_DIR)")
	cacheDir := fs.String("cache", env("KF_CACHE_DIR", "/tmp/unmanic"), "scratch directory for transcodes (KF_CACHE_DIR)")
	publicURL := fs.String("public-url", env("KF_PUBLIC_URL", ""), "URL remote nodes use to reach this server (KF_PUBLIC_URL)")
	nodeName := fs.String("node-name", env("KF_NODE_NAME", ""), "name of the built-in worker node (KF_NODE_NAME)")
	defaultRepo := fs.String("default-repo", env("KF_DEFAULT_REPO", plugins.DefaultRepoURL), "official plugin repository URL (KF_DEFAULT_REPO)")
	builderMode := fs.String("builder", env("KF_BUILDER", "off"), "in-app module builds: off | local (needs Go on PATH) (KF_BUILDER)")
	builderCore := fs.String("builder-core-dir", env("KF_BUILDER_CORE_DIR", ""), "build from this local KyberForge checkout instead of the module proxy (KF_BUILDER_CORE_DIR)")
	image := fs.String("image", env("KF_IMAGE", "ghcr.io/novapixel1010/kyberforge:latest"), "image used in onboarding snippets (KF_IMAGE)")
	visWait := fs.Duration("delivery-visibility-wait", envDuration("KF_DELIVERY_VISIBILITY_WAIT", runner.DefaultVisibilityWait),
		"how long to keep re-checking a file a shared-mode node reports before rejecting it; 0 = check once (KF_DELIVERY_VISIBILITY_WAIT)")
	pauseAfter := fs.Int("delivery-failure-pause", envInt("KF_DELIVERY_FAILURE_PAUSE", runner.DefaultPauseAfterDeliveryFailures),
		"pause a node after this many consecutive shared-mode deliveries the main server can't see; 0 = never (KF_DELIVERY_FAILURE_PAUSE)")
	_ = fs.Parse(args)

	v := version.Get()
	tlsca.Setup(log.With("component", "tls"))
	log.Info("starting KyberForge coordinator", "version", v.Version, "commit", v.Commit, "go", v.GoVersion, "data", *dataDir, "cache", *cacheDir)
	for _, d := range []string{*dataDir, *cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	// Uploads from a previous run can never be committed; start clean.
	_ = os.RemoveAll(filepath.Join(*cacheDir, "uploads"))
	st, err := store.Open(ctx, *dataDir, log)
	if err != nil {
		return err
	}
	defer st.Close()

	reg := registry()
	hub := server.NewHub()
	sched := &runner.Scheduler{Store: st, Registry: reg, Log: log.With("component", "scheduler"), CacheDir: *cacheDir, OnChange: hub.Notify,
		VisibilityWait: *visWait, PauseAfterDeliveryFailures: *pauseAfter}
	if *visWait <= 0 {
		sched.VisibilityWait = -1 // explicit 0: check once, no retries
	}
	if *pauseAfter <= 0 {
		sched.PauseAfterDeliveryFailures = -1 // explicit 0: never pause
	}
	if err := sched.EnsureDefaults(ctx); err != nil {
		return fmt.Errorf("install default plugins: %w", err)
	}
	pm := &plugins.Manager{Store: st, Registry: reg, Dir: filepath.Join(*dataDir, "plugins"), Log: log.With("component", "plugins"),
		DefaultRepo: *defaultRepo, OnChange: hub.Notify}
	if err := pm.Init(ctx); err != nil {
		return fmt.Errorf("plugin manager: %w", err)
	}
	sched.DesiredPlugins = pm.Desired
	if *nodeName == "" {
		*nodeName, _ = os.Hostname()
	}
	local := &store.Node{ID: runner.LocalNodeID, Name: *nodeName, IsLocal: true, Version: v.Version, WorkersEnabled: true, WorkerCount: 1}
	if existing, err := st.GetNode(ctx, runner.LocalNodeID); err == nil {
		local.Hardware, local.PairedTS = existing.Hardware, existing.PairedTS
	}
	if err := st.UpsertNode(ctx, local); err != nil {
		return err
	}
	scanner := &runner.Scanner{Sched: sched, Log: log.With("component", "scanner")}
	pusher := dashpush.NewPusher(st, log.With("component", "dashpush"),
		dashpush.Source{Name: "kyberforge", Instance: *nodeName, Version: v.Version, URL: *publicURL})
	sched.OnChange = func() { hub.Notify(); pusher.Notify() }
	srv := &server.Server{
		Cfg:      server.Config{Addr: *addr, DataDir: *dataDir, CacheDir: *cacheDir, PublicURL: *publicURL, Image: *image},
		Builder:  server.NewBuildRunner(*builderMode, *builderCore, filepath.Join(*dataDir, "builds"), log.With("component", "builder")),
		DashPush: pusher,
		Store:    st, Sched: sched, Scanner: scanner, Registry: reg, Plugins: pm, Log: log.With("component", "http"), Hub: hub,
		WebFS: web.FS(), Started: time.Now(),
	}
	if srv.WebFS == nil {
		// Binaries built by kfbuild from the module proxy don't embed the UI;
		// fall back to a directory (the official image ships one).
		dir := env("KF_WEB_DIR", "/usr/share/kyberforge/web")
		if _, err := os.Stat(filepath.Join(dir, "index.html")); err == nil {
			srv.WebFS = os.DirFS(dir)
			log.Info("serving web UI from directory", "dir", dir)
		} else {
			log.Warn("web UI not embedded and KF_WEB_DIR has no index.html; serving placeholder page", "dir", dir)
		}
	}
	agent := &runner.Agent{Coord: &runner.LocalCoordinator{Sched: sched, NodeID: runner.LocalNodeID}, Registry: reg,
		CacheDir: *cacheDir, Version: v.Version, Log: log.With("component", "agent", "node", *nodeName)}

	errc := make(chan error, 2)
	go sched.Run(ctx)
	go scanner.Run(ctx)
	go pusher.Run(ctx)
	go func() { errc <- agent.Run(ctx) }()
	go func() { errc <- srv.ListenAndServe(ctx) }()
	select {
	case <-ctx.Done():
		log.Info("shutdown requested")
	case err := <-errc:
		if err != nil {
			return err
		}
	}
	time.Sleep(200 * time.Millisecond)
	return nil
}

func tokenHash(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:8])
}

func runNode(ctx context.Context, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("node", flag.ExitOnError)
	serverURL := fs.String("server", env("KF_SERVER_URL", ""), "coordinator URL, e.g. http://192.168.1.10:8888 (KF_SERVER_URL)")
	token := fs.String("token", env("KF_PAIR_TOKEN", ""), "one-time pairing token from Settings → Nodes (KF_PAIR_TOKEN)")
	name := fs.String("name", env("KF_NODE_NAME", ""), "node display name (KF_NODE_NAME)")
	dataDir := fs.String("data", env("KF_DATA_DIR", "/config"), "data directory for node credentials (KF_DATA_DIR)")
	cacheDir := fs.String("cache", env("KF_CACHE_DIR", "/tmp/unmanic"), "scratch directory (KF_CACHE_DIR)")
	_ = fs.Parse(args)

	v := version.Get()
	tlsca.Setup(log.With("component", "tls"))
	reg := registry()
	credPath := filepath.Join(*dataDir, "node.json")
	creds, err := runner.LoadCredentials(credPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The token hash is stored alongside the credentials so that supplying a
	// new token (re-pair) is detected and triggers a fresh handshake.
	stamp := filepath.Join(*dataDir, "node.token")
	usedToken, _ := os.ReadFile(stamp)
	needPair := creds == nil || (*token != "" && strings.TrimSpace(string(usedToken)) != tokenHash(*token))
	if *serverURL == "" && creds != nil {
		*serverURL = creds.ServerURL
	}
	if *serverURL == "" {
		return errors.New("no coordinator URL: set KF_SERVER_URL or --server")
	}
	if needPair {
		if *token == "" {
			return errors.New("this node is not paired: generate a token in Settings → Nodes and set KF_PAIR_TOKEN")
		}
		log.Info("pairing with coordinator", "server", *serverURL, "name", *name)
		hw := runner.DetectHardware(ctx, reg)
		var resp *runner.PairResponse
		for attempt := 1; ; attempt++ {
			resp, err = runner.Pair(ctx, *serverURL, runner.PairRequest{Token: *token, Name: *name, Version: v.Version, Hardware: &hw})
			if err == nil || runner.IsUnauthorized(err) || ctx.Err() != nil {
				break
			}
			log.Warn("coordinator unreachable; retrying pairing", "err", err, "attempt", attempt)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Second):
			}
		}
		if err != nil {
			return fmt.Errorf("pairing failed: %w", err)
		}
		creds = &runner.NodeCredentials{ServerURL: *serverURL, NodeID: resp.NodeID, NodeName: resp.NodeName, NodeKey: resp.NodeKey, PairedAt: time.Now().Format(time.RFC3339)}
		if err := creds.Save(credPath); err != nil {
			return fmt.Errorf("save credentials: %w", err)
		}
		_ = os.WriteFile(stamp, []byte(tokenHash(*token)), 0o600)
		log.Info("paired successfully", "node_id", resp.NodeID, "node_name", resp.NodeName, "credentials", credPath)
	}
	log.Info("starting KyberForge node", "version", v.Version, "server", creds.ServerURL, "node", creds.NodeName, "id", creds.NodeID)
	rc := &runner.RemoteCoordinator{BaseURL: creds.ServerURL, Key: creds.NodeKey, Client: newHTTPClient()}
	agent := &runner.Agent{Coord: rc, Registry: reg, CacheDir: *cacheDir, Version: v.Version, Log: log.With("component", "agent", "node", creds.NodeName),
		Sync: &plugins.NodeSync{Dir: filepath.Join(*dataDir, "plugins"), Registry: reg, Log: log.With("component", "plugin-sync"), Fetch: rc.FetchPlugin}}
	if err := agent.Run(ctx); err != nil {
		if runner.IsUnauthorized(err) {
			return fmt.Errorf("%w — re-pair from Settings → Nodes and restart with the new KF_PAIR_TOKEN", err)
		}
		return err
	}
	return nil
}

func envDuration(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
