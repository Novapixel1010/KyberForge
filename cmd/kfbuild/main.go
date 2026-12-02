// Command kfbuild builds KyberForge with a custom set of compiled plugin
// modules, like caddyserver/xcaddy does for Caddy.
//
//	kfbuild build [<core-version>] [--with <module[@version][=replace]>...] [--output <file>]
//	kfbuild build --core-dir ../kyberforge --with github.com/you/kf-plugin=../kf-plugin
//
// Modules are Go packages that call plugin.RegisterModule from init().
// Selecting a module never changes a running server: build, replace the
// binary (or image) and restart.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/novapixel1010/kyberforge/internal/builder"
	"github.com/novapixel1010/kyberforge/runner/modules"
)

type withFlags []builder.Module

func (w *withFlags) String() string { return fmt.Sprint(*w) }
func (w *withFlags) Set(v string) error {
	m, err := builder.ParseWith(v)
	if err != nil {
		return err
	}
	*w = append(*w, m)
	return nil
}

func usage() {
	fmt.Fprintf(os.Stderr, `kfbuild — build KyberForge with custom plugin modules

usage:
  kfbuild build [<core-version>] [flags]
  kfbuild list-core

flags:
  --with module[@version][=replace]   link a plugin module (repeatable)
  --output file                       output binary (default ./kyberforge)
  --core-dir dir                      build from a local KyberForge checkout (env KFBUILD_CORE_DIR)
  --version string                    version stamped into the binary

core modules:
`)
	for _, m := range modules.Core {
		std := ""
		if m.Standard {
			std = " (standard)"
		}
		fmt.Fprintf(os.Stderr, "  %s%s\n", m.Path, std)
	}
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "list-core":
		for _, m := range modules.Core {
			fmt.Printf("%s\t%s\n", m.Path, m.Summary)
		}
		return
	case "build":
	default:
		usage()
		os.Exit(2)
	}
	args := os.Args[2:]
	spec := builder.Spec{CoreDir: os.Getenv("KFBUILD_CORE_DIR")}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		spec.CoreVersion, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	fs.Usage = usage
	var with withFlags
	fs.Var(&with, "with", "module[@version][=replace]")
	fs.StringVar(&spec.Output, "output", "kyberforge", "output binary")
	fs.StringVar(&spec.CoreDir, "core-dir", spec.CoreDir, "local KyberForge checkout")
	fs.StringVar(&spec.Version, "version", "", "version stamped into the binary")
	_ = fs.Parse(args)
	spec.Modules = with
	if err := modules.ValidateVersion(spec.CoreVersion); err != nil {
		fmt.Fprintln(os.Stderr, "kfbuild:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := builder.Build(ctx, spec, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "kfbuild: BUILD FAILED:", err)
		os.Exit(1)
	}
}
