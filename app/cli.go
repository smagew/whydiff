package main

import "github.com/smagew/whydiff/internal/cli"

// runCLI is the executable acting as the `whydiff` CLI: the same command table as the plugin's
// binary, so an analysis the app starts (WHYDIFF_BIN=<this executable>) runs every step here.
func runCLI(args []string) int { return cli.Dispatch(args) }
