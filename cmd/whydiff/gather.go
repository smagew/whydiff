package main

// One-shot deterministic gather for a /whydiff run: create .whydiff/, log the
// run_start and deterministic_done timing events, write manifest.json and
// diff.patch, and print a short summary. Folding step 1's four commands into a
// single command means the run opens with ONE auto-approved command instead of
// an `&&` chain the permission prompt cannot recognise.
//
//   whydiff gather --repo <path> [--ref <rev-or-range>]
//
// Without --ref: working tree vs HEAD (untracked included). With --ref: anything
// `git diff <ref>` accepts. Measurement is a side effect only — never let it
// change what the pipeline analyzes.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/smagew/whydiff/internal/core"
)

func init() {
	commands["gather"] = command{run: runGather, help: "write .whydiff/manifest.json and diff.patch for a diff, and summarise it"}
}

func runGather(args []string) int {
	repo := core.Resolve(core.OptOr(args, "--repo", "."))
	ref := core.OptOr(args, "--ref", "")
	refLabel := ref
	if refLabel == "" {
		refLabel = "working tree"
	}
	dir := filepath.Join(repo, ".whydiff")

	os.MkdirAll(dir, 0o777)
	core.LogTiming(dir, "run_start", core.Meta("ref", refLabel), true)

	m, err := core.CollectManifest(repo, ref)
	if err != nil {
		core.Warn(err.Error())
		return 1
	}
	// An empty diff ends the run here: there is nothing to analyze, and a map left by an
	// earlier run must not be passed off as this one's.
	if len(m.Rows) == 0 {
		core.Warn(core.NothingToReview(repo, ref))
		return 3
	}
	man := core.Meta("repo", repo, "ref", refLabel, "totals", m.Totals.JS(), "rows", m.RowsJS())
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(core.Stringify(man, 2)), 0o666); err != nil {
		core.Warn(err.Error())
		return 1
	}

	diffArgs := []string{"-C", repo, "diff"}
	if ref != "" {
		diffArgs = append(diffArgs, ref)
	}
	cmd := exec.Command("git", diffArgs...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	patch, err := cmd.Output()
	if err != nil {
		core.Warn((&core.GitError{Args: diffArgs, Stderr: stderr.String()}).Error())
		return 1
	}
	if err := os.WriteFile(filepath.Join(dir, "diff.patch"), patch, 0o666); err != nil {
		core.Warn(err.Error())
		return 1
	}

	core.LogTiming(dir, "deterministic_done", nil, false)

	// Summary, so the model does not need a follow-up command to read the manifest.
	patchLines := bytes.Count(patch, []byte{'\n'}) + 1
	t := m.Totals
	n := core.NumberToString
	core.Log(fmt.Sprintf("manifest: %d files (%s mod. + %s new) · +%s/-%s lines · diff.patch %d lines · ref %s",
		len(m.Rows), n(t.FilesChanged), n(t.FilesNew), n(t.Added), n(t.Deleted), patchLines, refLabel))
	for _, r := range m.Rows {
		s := fmt.Sprintf("  %s  +%s/-%s", r.Path, n(r.Add), n(r.Del))
		if r.Status != "" && r.Status != "modified" {
			s += "  " + strings.ToUpper(r.Status)
		}
		if r.From != "" {
			s += " (from " + r.From + ")"
		}
		core.Log(s)
	}
	return 0
}
