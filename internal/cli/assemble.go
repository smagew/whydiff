package cli

import (
	"os"

	"github.com/smagew/whydiff/internal/assemble"
)

func init() {
	commands["assemble"] = command{run: runAssemble, help: "<review-map.json> [--repo <path>] [--out <file.html>] [--journal <dir>]: build the self-contained HTML map"}
}

// runAssemble is `whydiff assemble` (formerly scripts/assemble.mjs); the work is in
// internal/assemble, which serve and the desktop app call in-process.
func runAssemble(args []string) int { return assemble.Run(args, os.Stdout, os.Stderr) }
