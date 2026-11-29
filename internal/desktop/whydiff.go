package desktop

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/smagew/whydiff/internal/review"
)

// The bridge to whydiff itself — the runner (produces a map), the server (renders it live)
// and the assembler (exports it). The app drives them as child processes of the whydiff CLI
// and reuses their output; nothing about the pipeline or the viewer is reimplemented here.
//
// The app's own executable IS the CLI (see internal/cli), so CLI.Exe is os.Executable() in the
// app and a stub script in the tests. Every child gets WHYDIFF_BIN=<Exe>, so the plugin's
// launcher (bin/whydiff) inside a run reaches the same binary instead of downloading one.

// CLI starts whydiff commands. This is the ONE place the app spawns the CLI.
type CLI struct {
	Exe string
}

// Command builds the child for one CLI invocation (args after the program name).
func (c CLI) Command(args ...string) *exec.Cmd {
	cmd := exec.Command(c.Exe, args...)
	cmd.Env = append(os.Environ(), "WHYDIFF_BIN="+c.Exe)
	return cmd
}

// ErrCancelled is returned by RunAnalysis when the run was stopped by a signal that was not
// its own timeout — a user Cancel, not a failure, which the UI shows neutrally.
var ErrCancelled = errors.New("analysis cancelled")

// RunHandle lets the caller stop a running analysis.
type RunHandle struct {
	mu        sync.Mutex
	cmd       *exec.Cmd
	cancelled bool // Cancel was asked for the current run
}

// set starts tracking a run (cmd) or stops (nil); a new run starts un-cancelled.
func (h *RunHandle) set(cmd *exec.Cmd) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.cmd = cmd
	if cmd != nil {
		h.cancelled = false
	}
	h.mu.Unlock()
}

// wasCancelled says whether the user cancelled the current run.
func (h *RunHandle) wasCancelled() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cancelled
}

// Cancel stops the run: SIGTERM first (the runner cleans up its worktree and temp files), then
// SIGKILL three seconds later if it is still there. False when nothing is running.
func (h *RunHandle) Cancel() bool {
	h.mu.Lock()
	cmd := h.cmd
	h.mu.Unlock()
	if cmd == nil || cmd.Process == nil || cmd.ProcessState != nil {
		return false
	}
	h.mu.Lock()
	h.cancelled = true
	h.mu.Unlock()
	if runtime.GOOS == "windows" {
		_ = cmd.Process.Kill()
		return true
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	go func() {
		time.Sleep(3 * time.Second)
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.cmd == cmd && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	}()
	return true
}

// RunOptions shape one analysis.
type RunOptions struct {
	PluginDir    string   // passed as --plugin-dir; "" leaves the runner's default
	Full         bool     // every optional section up front
	Sections     []string // just these optional sections (ignored with Full)
	ProgressJSON bool     // emit @stage markers for the progress bar
	Lang         string   // report language; "" or "auto" adds nothing
	LogPath      string   // where the whole run's output is saved, for "Show log"
	Timeout      time.Duration
	OnProgress   func(line string)
	Handle       *RunHandle
}

// RunArgs is the runner's command line for repo and rng ("" = the working tree).
func RunArgs(repo, rng string, o RunOptions) []string {
	args := []string{"run", repo}
	if rng != "" {
		args = append(args, rng)
	}
	if o.PluginDir != "" {
		args = append(args, "--plugin-dir", o.PluginDir)
	}
	if o.Full {
		args = append(args, "--full")
	} else if len(o.Sections) > 0 {
		args = append(args, "--sections", strings.Join(o.Sections, ","))
	}
	if o.ProgressJSON {
		args = append(args, "--progress-json")
	}
	if o.Lang != "" && o.Lang != "auto" {
		args = append(args, "--lang", o.Lang)
	}
	return args
}

// RunAnalysis runs a whydiff analysis of repo over rng. The runner streams which pass is
// running to stderr; each line goes to OnProgress. On success the map is at
// <repo>/.whydiff/review-map.json, whose path is returned.
func (c CLI) RunAnalysis(repo, rng string, o RunOptions) (string, error) {
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Minute
	}
	cmd := c.Command(RunArgs(repo, rng, o)...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	var stdout strings.Builder
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("could not start the runner: %w", err)
	}
	o.Handle.set(cmd)
	defer o.Handle.set(nil)

	var timedOut bool
	var tmu sync.Mutex
	timer := time.AfterFunc(o.Timeout, func() {
		tmu.Lock()
		timedOut = true
		tmu.Unlock()
		_ = cmd.Process.Kill()
	})
	var full strings.Builder
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		full.WriteString(line + "\n")
		if t := strings.TrimSpace(line); t != "" && o.OnProgress != nil {
			o.OnProgress(t)
		}
	}
	_, _ = io.Copy(&full, stderr)
	werr := cmd.Wait()
	timer.Stop()

	code, signal := exitOf(cmd)
	// Save the whole run for "Show log" — on success AND failure, so a failed run is never a
	// bare "exit 1" with no trace. Best effort: a write error must not mask the result.
	if o.LogPath != "" {
		label := rng
		if label == "" {
			label = "(working tree)"
		}
		_ = os.MkdirAll(filepath.Dir(o.LogPath), 0o755)
		_ = os.WriteFile(o.LogPath, []byte(fmt.Sprintf("# whydiff run — repo=%s range=%s full=%t sections=%s\n# exit=%d signal=%s\n\n=== stderr (progress + errors) ===\n%s\n=== stdout ===\n%s\n",
			repo, label, o.Full, strings.Join(o.Sections, ","), code, signal, full.String(), stdout.String())), 0o644)
	}
	tmu.Lock()
	to := timedOut
	tmu.Unlock()
	if to {
		return "", fmt.Errorf("analysis timed out after %ds", int(o.Timeout.Seconds()))
	}
	// A run the user cancelled is cancelled however it ended: a runner that traps SIGTERM to
	// clean up exits with a code (143), not by the signal.
	if signal != "" || o.Handle.wasCancelled() {
		return "", ErrCancelled
	}
	if werr != nil || code != 0 {
		tail := lastLine(full.String())
		if tail != "" {
			return "", fmt.Errorf("analysis failed (exit %d): %s", code, tail)
		}
		return "", fmt.Errorf("analysis failed (exit %d)", code)
	}
	return filepath.Join(repo, ".whydiff", "review-map.json"), nil
}

// exitOf is the child's exit code and, when a signal ended it, the signal's name.
func exitOf(cmd *exec.Cmd) (int, string) {
	ps := cmd.ProcessState
	if ps == nil {
		return -1, ""
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -1, signalName(ws.Signal())
	}
	return ps.ExitCode(), ""
}

func signalName(s syscall.Signal) string {
	switch s {
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGINT:
		return "SIGINT"
	}
	return s.String()
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

var serveURL = regexp.MustCompile(`https?://127\.0\.0\.1:\d+/`)

// ServeOptions shape a live map server.
type ServeOptions struct {
	Port         int  // 0 = the server's default
	Work         bool // --work: the map may run a task in a throwaway worktree (opt-in, tokens)
	StartTimeout time.Duration
}

// ServeMap serves a map through `whydiff serve` and returns its loopback URL plus a stop
// function. The server prints a http://127.0.0.1:<port>/ line on startup; the first one is the
// URL. --no-open: the app shows the URL in its own window, never the system browser.
func (c CLI) ServeMap(repo, mapPath string, o ServeOptions) (string, func(), error) {
	if o.StartTimeout <= 0 {
		o.StartTimeout = 20 * time.Second
	}
	args := []string{"serve", mapPath, "--repo", repo, "--no-open"}
	if o.Port > 0 {
		args = append(args, "--port", fmt.Sprint(o.Port))
	}
	if o.Work {
		args = append(args, "--work")
	}
	cmd := c.Command(args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", nil, err
	}
	var errTail tailBuffer
	cmd.Stderr = &errTail
	if err := cmd.Start(); err != nil {
		return "", nil, fmt.Errorf("could not start the map server: %w", err)
	}
	exited := make(chan struct{})
	stop := func() { _ = cmd.Process.Kill() }
	found := make(chan string, 1)
	go func() {
		r := bufio.NewReader(out)
		var acc strings.Builder
		sent := false
		for {
			chunk, err := r.ReadString('\n')
			acc.WriteString(chunk)
			if !sent {
				if m := serveURL.FindString(acc.String()); m != "" {
					found <- m
					sent = true
				}
			}
			if err != nil {
				break
			}
		}
		_ = cmd.Wait()
		close(exited)
	}()
	select {
	case u := <-found:
		return u, stop, nil
	case <-exited:
		code, _ := exitOf(cmd)
		msg := fmt.Sprintf("the map server exited (%d) before it was ready", code)
		if t := lastLine(errTail.String()); t != "" {
			msg += ": " + t
		}
		return "", nil, errors.New(msg)
	case <-time.After(o.StartTimeout):
		stop()
		return "", nil, errors.New("the map server did not start in time")
	}
}

// ExportHTML assembles a saved analysis into one self-contained HTML file WITH its notes baked
// in — the shareable, offline, read-only review. journalDir (where review.log.jsonl lives) and
// repo (for full-file drill-downs) are passed only when given.
func (c CLI) ExportHTML(mapPath, journalDir, outPath, repo string) error {
	args := []string{"assemble", mapPath, "--out", outPath}
	if journalDir != "" {
		args = append(args, "--journal", journalDir)
	}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	cmd := c.Command(args...)
	var errTail tailBuffer
	cmd.Stderr = &errTail
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return fmt.Errorf("could not start the exporter: %w", err)
		}
		msg := fmt.Sprintf("export failed (exit %d)", ee.ExitCode())
		if t := lastLine(errTail.String()); t != "" {
			msg += ": " + t
		}
		return errors.New(msg)
	}
	return nil
}

// tailBuffer keeps the last 2000 bytes written to it.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 2000 {
		t.b = t.b[len(t.b)-2000:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// ReviewCounts is how much discussion a saved analysis carries, from its review journal
// (review.log.jsonl beside the map): pinned notes, distinct question/task threads, and how many
// of those still need attention.
type ReviewCounts struct {
	Notes       int `json:"notes"`
	Discussions int `json:"discussions"`
	Blocking    int `json:"blocking"`
}

// CountReview folds the journal in dir through the plugin's own projection (internal/review),
// so the numbers match the map's Tasks tab exactly. Nil when the journal cannot be read;
// all-zero when there is none yet.
func CountReview(dir string) *ReviewCounts {
	_, _, state, err := review.ReadReview(dir)
	if err != nil || state == nil {
		return nil
	}
	kindOf := map[string]string{}
	c := &ReviewCounts{Blocking: state.Counts.Blocking}
	for _, n := range state.Notes {
		kindOf[n.Str("noteId")] = n.Str("kind")
		if n.Str("kind") == "note" {
			c.Notes++
		}
	}
	if state.Threads != nil {
		for _, k := range state.Threads.Keys() {
			t := state.Threads.Obj(k)
			if t == nil {
				continue
			}
			tasks, _ := t.Get("taskIds").([]any)
			notes, _ := t.Get("noteIds").([]any)
			discussion := len(tasks) > 0
			for _, id := range notes {
				if s, ok := id.(string); ok && kindOf[s] == "question" {
					discussion = true
				}
			}
			if discussion {
				c.Discussions++
			}
		}
	}
	return c
}
