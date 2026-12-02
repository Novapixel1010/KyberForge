// Command kyberforge is the standard KyberForge build: the core app plus the
// standard plugin modules. Custom builds with other modules are produced by
// kfbuild (cmd/kfbuild), which generates an equivalent main package.
package main

import (
	"github.com/novapixel1010/kyberforge/app"

	// Standard plugin modules.
	_ "github.com/novapixel1010/kyberforge/runner/plugin/ffmpeg"
)

func main() { app.Main() }
