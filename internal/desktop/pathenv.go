package desktop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// A GUI app launched from Finder or the Dock inherits a minimal PATH: it won't find `claude`
// (often in ~/.local/bin or a version manager) or `git`. The usable PATH is the login shell's,
// unioned with the common bin dirs. (On Windows a GUI process already gets the system PATH.)
//
// Asking the login shell costs whatever the user's rc files cost — seconds on a heavy zshrc —
// so it is NEVER on the critical path: the window opens on QuickPath, the shell is asked in the
// background (StartPathResolve), and only code that must not guess (running an analysis,
// cloning, the preflight) waits for the answer (PathEnv.Wait).

func commonDirs() []string {
	home, _ := os.UserHomeDir()
	return []string{filepath.Join(home, ".local/bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
}

func unionPath(lists ...[]string) string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, d := range l {
			if d != "" && !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// QuickPath is the PATH available without spawning anything: what the process inherited plus
// the common bin dirs. Good enough for a Terminal-launched app, and the instant fallback.
func QuickPath() string {
	if runtime.GOOS == "windows" {
		return os.Getenv("PATH")
	}
	return unionPath(filepath.SplitList(os.Getenv("PATH")), commonDirs())
}

// PathEnv is the login shell's PATH, resolved once in the background.
type PathEnv struct {
	done chan struct{}
	path string
}

// StartPathResolve asks the login shell for its PATH in the background and returns at once.
// A shell that fails or hangs (8 s) falls back to QuickPath; it never errors.
func StartPathResolve() *PathEnv {
	p := &PathEnv{done: make(chan struct{})}
	go func() {
		defer close(p.done)
		p.path = loginShellPath(8 * time.Second)
	}()
	return p
}

// ResolvedPathEnv is a PathEnv that is already resolved to path (tests, Windows).
func ResolvedPathEnv(path string) *PathEnv {
	p := &PathEnv{done: make(chan struct{}), path: path}
	close(p.done)
	return p
}

// Wait blocks until the shell has answered and returns the full PATH.
func (p *PathEnv) Wait() string {
	<-p.done
	return p.path
}

func loginShellPath(timeout time.Duration) string {
	if runtime.GOOS == "windows" {
		return os.Getenv("PATH")
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-lic", `printf %s "$PATH"`)
	cmd.Stdin = nil
	out, err := cmd.Output()
	var fromShell []string
	if err == nil {
		fromShell = filepath.SplitList(strings.TrimSpace(string(out)))
	}
	return unionPath(fromShell, filepath.SplitList(os.Getenv("PATH")), commonDirs())
}

// WhichBin finds an executable by name on a PATH string, the way the shell would, so a
// preflight can say "Claude Code not found" up front instead of letting the runner fail with a
// bare exit code. It returns the full path, or "". A pure filesystem lookup — no spawning.
func WhichBin(name, pathStr string) string {
	exts := []string{""}
	if runtime.GOOS == "windows" {
		pe := os.Getenv("PATHEXT")
		if pe == "" {
			pe = ".EXE;.CMD;.BAT"
		}
		exts = strings.Split(pe, ";")
	}
	for _, dir := range filepath.SplitList(pathStr) {
		if dir == "" {
			continue
		}
		for _, ext := range exts {
			full := filepath.Join(dir, name+ext)
			st, err := os.Stat(full)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			if runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
				continue // must be executable on POSIX
			}
			return full
		}
	}
	return ""
}
