package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/smagew/whydiff/internal/golden"
)

// Contract for `whydiff run` (the Go port of scripts/run.mjs, tested before by tests/run.mjs).
// `claude` is stubbed by testdata/run/stub.sh, which writes a valid map for a tiny real repo,
// so the runner's own steps — spawn, validate against the real diff, assemble, exit codes —
// run for real without calling a model.
// testdata/run/golden.json was captured from scripts/run.mjs with
// the same stub and scenarios before its removal; it is now the regression baseline, refreshed
// with `WHYDIFF_UPDATE_GOLDEN=1 go test ./internal/cli` after a deliberate change (see
// internal/golden).

// TestMain lets this test binary stand in for the whydiff executable: a child started with
// WHYDIFF_TEST_CLI=1 runs the command table (used for the SIGTERM test and the assemble seam).
func TestMain(m *testing.M) {
	if os.Getenv("WHYDIFF_TEST_CLI") == "1" {
		os.Exit(Dispatch(os.Args[1:]))
	}
	os.Exit(m.Run())
}

type runFixture struct {
	stubs, plugin string
	repos         map[string]string
}

var stubModes = []string{"good", "full", "lang", "sections", "empty", "bad", "fail", "crash", "spy", "sleep", "binmerge", "agent", "plugin"}

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the claude stub is a POSIX shell script")
	}
	f := &runFixture{stubs: t.TempDir(), repos: map[string]string{}}
	f.plugin = filepath.Join(f.stubs, "plugin")
	stub, err := os.ReadFile(filepath.Join(runData, "stub.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range stubModes {
		os.WriteFile(filepath.Join(f.stubs, m+".sh"), stub, 0o755)
	}
	for _, m := range []string{"map.json", "map-bad.json"} {
		b, _ := os.ReadFile(filepath.Join(runData, m))
		os.WriteFile(filepath.Join(f.stubs, m), b, 0o644)
	}
	t.Setenv("HOME", f.stubs)
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("LC_ALL", "en_US.UTF-8")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("WHYDIFF_STUB_DIR", f.stubs)
	t.Setenv("WHYDIFF_PLUGIN_ROOT", "")
	t.Setenv("CLAUDE_PLUGIN_ROOT", "")

	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(repo string, args ...string) {
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// main: HEAD~1..HEAD changes f.txt +1/-1, and so does the working tree.
	main := t.TempDir()
	git(main, "init", "-q", "-b", "main")
	git(main, "config", "user.email", "t@e")
	git(main, "config", "user.name", "T")
	write(filepath.Join(main, ".gitignore"), ".whydiff/\n")
	write(filepath.Join(main, "f.txt"), "line1\n")
	git(main, "add", "-A")
	git(main, "commit", "-qm", "one")
	write(filepath.Join(main, "f.txt"), "line2\n")
	git(main, "add", "-A")
	git(main, "commit", "-qm", "two")
	write(filepath.Join(main, "f.txt"), "line3\n")
	f.repos["main"] = main
	// clean: a branch whose work is all committed, with an old map in .whydiff.
	clean := t.TempDir()
	git(clean, "init", "-q", "-b", "main")
	git(clean, "config", "user.email", "t@e")
	git(clean, "config", "user.name", "T")
	write(filepath.Join(clean, "a.txt"), "a\n")
	git(clean, "add", "-A")
	git(clean, "commit", "-qm", "base")
	git(clean, "checkout", "-qb", "feat/x")
	write(filepath.Join(clean, "b.txt"), "b\n")
	git(clean, "add", "-A")
	git(clean, "commit", "-qm", "one")
	write(filepath.Join(clean, "c.txt"), "c\n")
	git(clean, "add", "-A")
	git(clean, "commit", "-qm", "two")
	os.MkdirAll(filepath.Join(clean, ".whydiff"), 0o755)
	m, _ := os.ReadFile(filepath.Join(runData, "map.json"))
	write(filepath.Join(clean, ".whydiff", "review-map.json"), string(m))
	f.repos["clean"] = clean
	f.repos["notgit"] = t.TempDir()
	t.Chdir(f.stubs)

	// The assemble step is held to its own goldens; here it only has to write the HTML the
	// runner reports (its "OK: …html" line is dropped from the comparison, as in the golden).
	saved := assembleMap
	assembleMap = func(mapPath, repo string) error {
		html := strings.TrimSuffix(mapPath, ".json") + ".html"
		fmt.Printf("OK: %s (1 KB, files: 1, diagrams: 0, mermaid: inlined)\n", html)
		return os.WriteFile(html, []byte("<html></html>"), 0o644)
	}
	t.Cleanup(func() { assembleMap = saved })
	return f
}

// run calls the command in-process with stdout and stderr captured.
func (f *runFixture) run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	savedOut, savedErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	var ob, eb bytes.Buffer
	done := make(chan struct{}, 2)
	go func() { io.Copy(&ob, outR); done <- struct{}{} }()
	go func() { io.Copy(&eb, errR); done <- struct{}{} }()
	func() {
		defer func() { os.Stdout, os.Stderr = savedOut, savedErr }()
		code = runRun(args)
	}()
	outW.Close()
	errW.Close()
	<-done
	<-done
	return code, ob.String(), eb.String()
}

func (f *runFixture) normalize(s, repo string) string {
	if repo != "" {
		s = strings.ReplaceAll(s, repo, "<repo>")
	}
	s = strings.ReplaceAll(s, f.plugin, "<plugin>")
	if real, err := filepath.EvalSymlinks(f.stubs); err == nil {
		s = strings.ReplaceAll(s, real, "<stubs>")
	}
	s = strings.ReplaceAll(s, f.stubs, "<stubs>")
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(l, "OK: <repo>/.whydiff/review-map.html (") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

func (f *runFixture) sub(a, repo string) string {
	a = strings.Replace(a, "<repo>", repo, 1)
	a = strings.Replace(a, "<stubs>", f.stubs, 1)
	return strings.Replace(a, "<plugin>", f.plugin, 1)
}

// goldenRun is one scenario's recorded outcome, in golden.json's key order.
type goldenRun struct {
	Name         string   `json:"name"`
	Code         int      `json:"code"`
	Stdout       string   `json:"stdout"`
	Stderr       string   `json:"stderr"`
	ClaudeCalled bool     `json:"claudeCalled"`
	Files        []string `json:"files"`
}

// Every scenario gets exactly the golden's exit code, output and files.
func TestRunGoldens(t *testing.T) {
	update := golden.Update(t)
	f := newRunFixture(t)
	var sc struct {
		Scenarios []struct {
			Name, Repo, Before string
			Args               []string
		}
	}
	var runs []goldenRun
	for p, v := range map[string]any{filepath.Join(runData, "scenarios.json"): &sc, filepath.Join(runData, "golden.json"): &runs} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatal(err)
		}
	}
	if !update && (len(runs) != len(sc.Scenarios) || len(runs) < 25) {
		t.Fatalf("%d scenarios, %d golden runs", len(sc.Scenarios), len(runs))
	}
	fresh := make([]goldenRun, len(sc.Scenarios))
	for i, s := range sc.Scenarios {
		var g goldenRun
		if i < len(runs) {
			g = runs[i]
		}
		if !update && g.Name != s.Name {
			t.Fatalf("golden %d is %q, scenario %q", i, g.Name, s.Name)
		}
		repo := f.repos[s.Repo]
		if s.Before == "clean" || s.Before == "seed" {
			os.RemoveAll(filepath.Join(repo, ".whydiff"))
		}
		if s.Before == "seed" {
			if code, _, e := f.run(t, repo, "HEAD~1..HEAD", "--claude-cmd", filepath.Join(f.stubs, "good.sh"), "--plugin-dir", f.plugin, "--no-assemble", "--quiet"); code != 0 {
				t.Fatalf("seeding failed: %s", e)
			}
		}
		args := make([]string, len(s.Args))
		for j, a := range s.Args {
			args[j] = f.sub(a, repo)
		}
		code, out, errs := f.run(t, args...)
		marker := filepath.Join(f.stubs, "claude-was-called")
		_, statErr := os.Stat(marker)
		called := statErr == nil
		os.Remove(marker)
		var files []string
		if repo != "" {
			if ents, err := os.ReadDir(filepath.Join(repo, ".whydiff")); err == nil {
				for _, e := range ents {
					files = append(files, e.Name())
				}
			}
		}
		slices.Sort(files)
		if files == nil {
			files = []string{}
		}
		out, errs = f.normalize(out, repo), f.normalize(errs, repo)
		fresh[i] = goldenRun{Name: s.Name, Code: code, Stdout: out, Stderr: errs, ClaudeCalled: called, Files: files}
		if update {
			continue
		}
		if code != g.Code || out != g.Stdout || errs != g.Stderr || called != g.ClaudeCalled || !slices.Equal(files, g.Files) {
			t.Errorf("%s:\n  Go     exit %d called=%v files=%v\n  stdout %q\n  stderr %q\n  golden exit %d called=%v files=%v\n  stdout %q\n  stderr %q",
				s.Name, code, called, files, out, errs, g.Code, g.ClaudeCalled, g.Files, g.Stdout, g.Stderr)
		}
	}
	if update {
		golden.WriteJSON(t, filepath.Join(runData, "golden.json"), fresh, 1)
	}
}

// The skill now runs the merge step as `<root>/bin/whydiff merge`; the progress bar must
// still show it (the Node runner only knew `merge.mjs`).
func TestRunMergeStageFromTheBinaryForm(t *testing.T) {
	f := newRunFixture(t)
	repo := f.repos["main"]
	code, _, errs := f.run(t, repo, "HEAD~1..HEAD", "--progress-json", "--quiet", "--no-assemble", "--claude-cmd", filepath.Join(f.stubs, "binmerge.sh"), "--plugin-dir", f.plugin)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{`@stage {"stage":"merge","status":"start"}`, `@stage {"stage":"merge","status":"done"}`} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing %s in:\n%s", want, errs)
		}
	}
}

// Claude Code 2.1.x names the subagent tool Agent (it was Task): the analysis passes it spawns
// must still show as stages, or the app's progress bar never leaves "prepare".
func TestRunAgentToolIsAStage(t *testing.T) {
	f := newRunFixture(t)
	repo := f.repos["main"]
	code, _, errs := f.run(t, repo, "HEAD~1..HEAD", "--progress-json", "--quiet", "--no-assemble", "--claude-cmd", filepath.Join(f.stubs, "agent.sh"), "--plugin-dir", f.plugin)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{`@stage {"stage":"classifier","status":"start"}`, `@stage {"stage":"classifier","status":"done"}`} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing %s in:\n%s", want, errs)
		}
	}
}

// Without --plugin-dir the runner hands claude the plugin the launcher came from.
func TestRunDefaultPluginDir(t *testing.T) {
	f := newRunFixture(t)
	repo := f.repos["main"]
	t.Setenv("WHYDIFF_PLUGIN_ROOT", "/opt/whydiff-plugin")
	if code, _, e := f.run(t, repo, "HEAD~1..HEAD", "--no-assemble", "--quiet", "--claude-cmd", filepath.Join(f.stubs, "plugin.sh")); code != 0 {
		t.Fatalf("exit %d: %s", code, e)
	}
	if b, _ := os.ReadFile(filepath.Join(f.stubs, "plugin-dir")); string(b) != "/opt/whydiff-plugin" {
		t.Errorf("claude got --plugin-dir %q, want the launcher's root", b)
	}
	// No launcher, no CLAUDE_PLUGIN_ROOT, and no plugin around the executable: say so.
	t.Setenv("WHYDIFF_PLUGIN_ROOT", "")
	code, _, e := f.run(t, repo, "HEAD~1..HEAD", "--claude-cmd", filepath.Join(f.stubs, "plugin.sh"))
	if code != 2 || !strings.Contains(e, "--plugin-dir is required") {
		t.Errorf("exit %d: %s", code, e)
	}
}

// groupGone reports that no process of the stub's process group is left.
func groupGone(pid int) bool {
	err := syscall.Kill(-pid, 0)
	return err == syscall.ESRCH
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func readPid(t *testing.T, path string) int {
	var pid int
	waitFor(t, "the stub's pid", func() bool {
		b, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		_, err = fmt.Sscan(string(b), &pid)
		return err == nil && pid > 0
	})
	return pid
}

// --timeout stops the claude run (and what it started) and fails with the reason.
func TestRunTimeoutKillsClaude(t *testing.T) {
	f := newRunFixture(t)
	pidfile := filepath.Join(f.stubs, "pid")
	t.Setenv("WHYDIFF_STUB_PIDFILE", pidfile)
	start := time.Now()
	code, _, errs := f.run(t, f.repos["main"], "HEAD~1..HEAD", "--timeout", "1500", "--claude-cmd", filepath.Join(f.stubs, "sleep.sh"), "--plugin-dir", f.plugin)
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the timeout did not stop the run (%s)", took)
	}
	last := strings.TrimSpace(errs)[strings.LastIndex(strings.TrimSpace(errs), "\n")+1:]
	if code != 1 || last != "whydiff run failed: timed out after 2s" {
		t.Errorf("exit %d, last line %q", code, last)
	}
	pid := readPid(t, pidfile)
	waitFor(t, "the stub's process group to be gone", func() bool { return groupGone(pid) })
}

// The desktop app cancels a run with SIGTERM. The runner must stop the claude run with it —
// not exit and leave claude spending tokens — and exit 143, which the app reads as cancelled.
func TestRunSIGTERMStopsClaude(t *testing.T) {
	f := newRunFixture(t)
	pidfile := filepath.Join(f.stubs, "pid")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "run", f.repos["main"], "HEAD~1..HEAD", "--progress-json", "--claude-cmd", filepath.Join(f.stubs, "sleep.sh"), "--plugin-dir", f.plugin)
	cmd.Env = append(os.Environ(), "WHYDIFF_TEST_CLI=1", "WHYDIFF_STUB_PIDFILE="+pidfile)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := readPid(t, pidfile)
	waitFor(t, "the classifier stage", func() bool { return strings.Contains(errs.String(), `"stage":"classifier"`) })
	cmd.Process.Signal(syscall.SIGTERM)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the runner did not exit on SIGTERM")
	}
	if code := cmd.ProcessState.ExitCode(); code != 143 {
		t.Errorf("exit %d, want 143; stderr:\n%s", code, errs.String())
	}
	waitFor(t, "claude's process group to be gone", func() bool { return groupGone(pid) })
}

// The assemble seam for real: `run` invokes the assemble command of this same executable
// (a child process until internal/assemble is called in-process) and the HTML lands.
func TestRunAssembleSeam(t *testing.T) {
	f := newRunFixture(t)
	assembleMap = runFixtureRealAssemble
	t.Setenv("WHYDIFF_TEST_CLI", "1") // the child (this test binary) runs the command table
	repo := f.repos["main"]
	code, out, errs := f.run(t, repo, "HEAD~1..HEAD", "--quiet", "--claude-cmd", filepath.Join(f.stubs, "good.sh"), "--plugin-dir", f.plugin)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	html := filepath.Join(repo, ".whydiff", "review-map.html")
	b, err := os.ReadFile(html)
	if err != nil || !bytes.Contains(b, []byte("<html")) {
		t.Fatalf("no assembled HTML at %s: %v", html, err)
	}
	if !strings.Contains(out, "  html "+html) {
		t.Errorf("the summary does not name the HTML:\n%s", out)
	}
}

// runFixtureRealAssemble is the production seam, captured before any test replaces it.
var runFixtureRealAssemble = assembleMap

// runData is testdata/run, absolute: the tests change directory.
var runData, _ = filepath.Abs(filepath.Join("testdata", "run"))
