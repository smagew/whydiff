package main

// Prints the deterministic diff manifest as JSON.
//
//   whydiff manifest --repo <path> [--ref <rev-or-range>]
//
// Without --ref: working tree vs HEAD, untracked files included (isNew: true).
// With --ref: anything `git diff <ref>` accepts ("HEAD~3", "main..feat", a SHA).

import (
	"os"

	"github.com/smagew/whydiff/internal/core"
)

func init() {
	commands["manifest"] = command{run: runManifest, help: "print the diff manifest as JSON"}
}

func runManifest(args []string) int {
	cwd, _ := os.Getwd()
	// Unlike the other commands, the repo is printed as given, not resolved.
	repo := core.OptOr(args, "--repo", cwd)
	ref := core.OptOr(args, "--ref", "")
	m, err := core.CollectManifest(repo, ref)
	if err != nil {
		core.Warn(err.Error())
		return 1
	}
	refLabel := ref
	if refLabel == "" {
		refLabel = "working tree"
	}
	core.Log(core.Stringify(core.Meta("repo", repo, "ref", refLabel, "totals", m.Totals.JS(), "rows", m.RowsJS()), 2))
	return 0
}
