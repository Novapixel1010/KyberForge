//go:build !unix

package plugins

import "os/exec"

func setProcessGroup(cmd *exec.Cmd) {}
