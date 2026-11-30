//go:build !windows

package serve

import (
	"os/exec"
	"syscall"
)

// detach puts the child in its own session (Node's spawn `detached: true`), so it outlives
// this server and a Ctrl-C here does not reach it.
func detach(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
