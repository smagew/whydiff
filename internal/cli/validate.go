package cli

// Validates a review-map.json: structural integrity plus (with --repo) a
// cross-check of the manifest against the real git diff.
//
//   whydiff validate <review-map.json> [--repo <path>] [--ref <rev-or-range>]
//
// Exit code 0 = valid. Errors are printed one per line, prefixed with "- ".

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/smagew/whydiff/internal/core"
)

func init() {
	commands["validate"] = command{run: runValidate, help: "check a review-map.json (and, with --repo, its manifest against git)"}
}

func runValidate(args []string) int {
	jsonPath := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "--") {
			jsonPath = a
			break
		}
	}
	if jsonPath == "" {
		core.Warn("usage: whydiff validate <review-map.json> [--repo <path>] [--ref <rev-or-range>]")
		return 1
	}
	repo := core.OptOr(args, "--repo", "")
	ref := core.OptOr(args, "--ref", "")

	rm, err := core.ReadJSONFile(jsonPath)
	if err != nil {
		core.Warn("- JSON parse error: " + err.Error())
		return 1
	}

	errors := core.ValidateStructure(rm, true)
	if repo != "" {
		cross, err := core.CrossCheckManifest(rm, repo, ref)
		if err != nil {
			core.Warn(err.Error())
			return 1
		}
		errors = append(errors, cross...)
	}

	// Timing instrumentation: appends to an existing timing.jsonl only (see core.LogTiming).
	event := "validate_pass"
	if len(errors) > 0 {
		event = "validate_fail"
	}
	core.LogTiming(filepath.Dir(core.Resolve(jsonPath)), event, core.Meta("errors", float64(len(errors))), false)

	if len(errors) > 0 {
		core.Warn("- " + strings.Join(errors, "\n- "))
		core.Warn(fmt.Sprintf("\nFAILED: %d error(s)", len(errors)))
		return 1
	}
	suffix := ""
	if repo != "" {
		suffix = ", manifest matches the real diff"
	}
	core.Log(fmt.Sprintf("OK: structure valid%s (%s files)", suffix, core.ToString(core.Prop(core.Prop(rm, "manifest"), "length"))))
	return 0
}
