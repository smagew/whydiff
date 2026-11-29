package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/smagew/whydiff/internal/cli"
)

// runCLI is the executable acting as the `whydiff` CLI.
func runCLI(args []string) int {
	if cli.Dispatch != nil {
		return cli.Dispatch(args)
	}
	return runDevScripts(args)
}

// runDevScripts is the interim CLI while the Go port of the commands is landing
// (internal/cli.Dispatch is still nil): it runs the matching Node script of a development
// checkout — `run` → scripts/run.mjs, `serve` → scripts/serve.mjs, and so on — so the app can be
// driven end to end today. It is development-only by construction: an installed app has no
// checkout next to it, and says so.
//
// TODO(lead): delete this file's fallback once cli.Dispatch is set.
func runDevScripts(args []string) int {
	root := devCheckout()
	script := ""
	if root != "" {
		script = filepath.Join(root, "scripts", args[0]+".mjs")
	}
	if _, err := os.Stat(script); script == "" || err != nil {
		fmt.Fprintf(os.Stderr, "whydiff: the %q command is not available in this build yet (the CLI port is in progress; set WHYDIFF_DEV_CHECKOUT to a whydiff checkout to use its scripts)\n", args[0])
		return 2
	}
	rest := append([]string{}, args[1:]...)
	if args[0] == "run" {
		// The embedded plugin's skill calls the Go CLI; the Node scripts need the plugin they
		// belong to, which is the checkout itself.
		for i := 0; i+1 < len(rest); i++ {
			if rest[i] == "--plugin-dir" {
				rest[i+1] = root
			}
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		fmt.Fprintln(os.Stderr, "whydiff: node was not found on PATH (needed by the development fallback)")
		return 2
	}
	argv := append([]string{node, script}, rest...)
	if runtime.GOOS != "windows" {
		// Become node, so a cancel's SIGTERM reaches the runner itself.
		err := syscall.Exec(node, argv, os.Environ())
		fmt.Fprintln(os.Stderr, "whydiff:", err)
		return 2
	}
	cmd := exec.Command(node, argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 2
	}
	return 0
}

// devCheckout finds a whydiff checkout: $WHYDIFF_DEV_CHECKOUT, or the first directory above the
// executable or the working directory that holds scripts/run.mjs and .claude-plugin/.
func devCheckout() string {
	is := func(d string) bool {
		_, e1 := os.Stat(filepath.Join(d, "scripts", "run.mjs"))
		_, e2 := os.Stat(filepath.Join(d, ".claude-plugin", "plugin.json"))
		return e1 == nil && e2 == nil
	}
	if d := os.Getenv("WHYDIFF_DEV_CHECKOUT"); d != "" && is(d) {
		return d
	}
	starts := []string{filepath.Dir(selfExe())}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	for _, s := range starts {
		for d := s; ; d = filepath.Dir(d) {
			if is(d) {
				return d
			}
			if filepath.Dir(d) == d {
				break
			}
		}
	}
	return ""
}
