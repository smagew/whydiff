package cli

import (
	"os"

	"github.com/smagew/whydiff/internal/serve"
)

func init() {
	commands["serve"] = command{run: runServe, help: "<review-map.json> --repo <path> [--port 7777] [--work] [--no-open]: serve the live map (ask, plan, Generate, Translate)"}
}

// runServe is `whydiff serve` (formerly scripts/serve.mjs); the server is internal/serve.
func runServe(args []string) int { return serve.Run(args, os.Stdout, os.Stderr) }
