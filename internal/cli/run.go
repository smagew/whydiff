package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/smagew/whydiff/internal/run"
)

func init() {
	commands["run"] = command{run: runRun, help: "<repo> [<range>]: produce a change map headlessly (drives claude -p /whydiff)"}
}

func runRun(args []string) int {
	return run.Run(args, run.Env{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Steps: run.Steps{
			Validate:     runValidate,
			Assemble:     assembleMap,
			TimingReport: quietTimingReport,
		},
	})
}

// assembleMap writes <map>.html beside the map: `whydiff assemble <map> --repo <repo>`,
// output inherited. It runs the assemble command as a child of this same executable while
// internal/assemble is being ported; once that lands this becomes an in-process call (the
// one line below), and nothing else in run changes.
var assembleMap = func(mapPath, repo string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"assemble", mapPath, "--repo", repo}
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return &commandFailed{args}
	}
	return nil
}

// commandFailed is execFileSync's "Command failed: …" for a whydiff step.
type commandFailed struct{ args []string }

func (e *commandFailed) Error() string {
	return "Command failed: whydiff " + strings.Join(e.args, " ")
}

// quietTimingReport writes the timing report with its output discarded (the Node runner ran
// it with stdio ignored): it is measurement, never part of the run's own output.
func quietTimingReport(repo string) {
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer devnull.Close()
	out, errw := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devnull, devnull
	defer func() { os.Stdout, os.Stderr = out, errw }()
	timingReport(filepath.Join(repo, ".whydiff"))
}
