//go:build windows

package serve

import (
	"os/exec"
	"syscall"
)

// detach starts the child in a new process group (Node's spawn `detached: true` on Windows).
func detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
