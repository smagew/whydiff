package main

import (
	"os"

	"github.com/smagew/whydiff/internal/approve"
)

func init() {
	commands["approve"] = command{run: runApprove, help: "the PreToolUse hook: approve the pipeline's own steps (event on stdin)"}
}

// The hook contract: an allow decision on stdout or nothing, and always exit 0.
func runApprove(args []string) int {
	return approve.Run(os.Stdin, os.Stdout, os.Getenv("CLAUDE_PLUGIN_ROOT"))
}
