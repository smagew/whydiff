//go:build windows

package run

import "os/exec"

// Windows has no process groups to signal; stopping the run kills claude itself.
func setGroup(cmd *exec.Cmd) {}

func termGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func killGroup(cmd *exec.Cmd) { termGroup(cmd) }
