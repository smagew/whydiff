package desktop

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	whydiff "github.com/smagew/whydiff"
)

// A stub of the whydiff CLI (the app's own executable in real life): a shell script that
// records its argv and environment and behaves like `run`, `serve` and `assemble` — so the
// bridge is tested without a model, a port or the real pipeline.
func stubCLI(t *testing.T, body string) (CLI, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub CLI is a POSIX shell script")
	}
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argv + "\nprintf '%s' \"$WHYDIFF_BIN\" > " + argv + ".bin\n" + body
	exe := filepath.Join(dir, "whydiff-app")
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return CLI{Exe: exe}, argv
}

func readArgv(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

const runOK = `
case "$1" in run) ;; *) exit 9 ;; esac
repo="$2"
echo "whydiff: $3" >&2
echo "  · Agent whydiff:classifier" >&2
mkdir -p "$repo/.whydiff"
echo '{"ok":true}' > "$repo/.whydiff/review-map.json"
echo "OK: 1 files"
`

func TestRunAnalysis(t *testing.T) {
	cli, argv := stubCLI(t, runOK)
	repo := t.TempDir()
	var steps []string
	mapPath, err := cli.RunAnalysis(repo, "HEAD~1..HEAD", RunOptions{PluginDir: "/plugin", OnProgress: func(s string) { steps = append(steps, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if mapPath != filepath.Join(repo, ".whydiff", "review-map.json") {
		t.Fatalf("map path %s", mapPath)
	}
	if _, err := os.Stat(mapPath); err != nil {
		t.Fatal("the map is where it said")
	}
	if !slices.ContainsFunc(steps, func(s string) bool { return strings.Contains(s, "classifier") }) {
		t.Fatalf("progress was not streamed: %v", steps)
	}
	av := readArgv(t, argv)
	if av[0] != "run" || av[1] != repo || av[2] != "HEAD~1..HEAD" || !slices.Contains(av, "--plugin-dir") || av[slices.Index(av, "--plugin-dir")+1] != "/plugin" {
		t.Fatalf("runner argv: %v", av)
	}
	if b, _ := os.ReadFile(argv + ".bin"); string(b) != cli.Exe {
		t.Fatalf("WHYDIFF_BIN must point the plugin launcher at the app itself, got %q", b)
	}
}

func TestRunAnalysisFailure(t *testing.T) {
	cli, _ := stubCLI(t, "echo boom >&2\nexit 1\n")
	_, err := cli.RunAnalysis(t.TempDir(), "HEAD~1..HEAD", RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "exit 1") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("a failing runner rejects with its last line: %v", err)
	}
}

func TestRunArgs(t *testing.T) {
	has := func(a []string, s string) bool { return slices.Contains(a, s) }
	a := RunArgs("/r", "", RunOptions{Sections: []string{"story", "standards"}, ProgressJSON: true})
	if len(a) < 2 || a[1] != "/r" || has(a, "") || a[slices.Index(a, "--sections")+1] != "story,standards" || !has(a, "--progress-json") || has(a, "--full") {
		t.Fatalf("sections run: %v", a)
	}
	if a := RunArgs("/r", "", RunOptions{Full: true, Sections: []string{"x"}}); !has(a, "--full") || has(a, "--sections") {
		t.Fatalf("full run passes --full only: %v", a)
	}
	if a := RunArgs("/r", "", RunOptions{}); has(a, "--full") || has(a, "--sections") || len(a) != 2 {
		t.Fatalf("a quick run on the working tree passes neither, and no range: %v", a)
	}
	for lang, want := range map[string]bool{"ru": true, "auto": false, "": false} {
		a := RunArgs("/r", "", RunOptions{Lang: lang})
		if has(a, "--lang") != want || (want && a[slices.Index(a, "--lang")+1] != lang) {
			t.Fatalf("lang %q → %v", lang, a)
		}
	}
}

// Cancel: a run killed through its handle is a user Cancel, not a failure, and the whole run
// log is written on the way out (for "Show log").
func TestRunAnalysisCancel(t *testing.T) {
	cli, _ := stubCLI(t, "echo 'starting the long run' >&2\nwhile true; do echo tick >&2; sleep 0.05; done\n")
	h := &RunHandle{}
	logPath := filepath.Join(t.TempDir(), "last-run.log")
	// Cancel once the run has really started (its first line arrived), not after a fixed delay:
	// under a loaded test run the shell may not have printed anything after 300 ms, and the log
	// then has no stderr to show (this test flaked exactly so).
	started := make(chan struct{})
	var once sync.Once
	go func() {
		select {
		case <-started:
		case <-time.After(20 * time.Second):
			t.Error("the run never printed its first line")
		}
		if !h.Cancel() {
			t.Error("Cancel found nothing to stop")
		}
	}()
	_, err := cli.RunAnalysis(t.TempDir(), "", RunOptions{Handle: h, LogPath: logPath, OnProgress: func(line string) {
		if strings.Contains(line, "long run") {
			once.Do(func() { close(started) })
		}
	}})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("a cancelled run rejects as cancelled, got %v", err)
	}
	if h.Cancel() {
		t.Fatal("after the run there is nothing to cancel")
	}
	log, _ := os.ReadFile(logPath)
	if !strings.Contains(string(log), "long run") || !strings.Contains(string(log), "signal=SIGTERM") || !strings.Contains(string(log), "(working tree)") {
		t.Fatalf("the log captures stderr and how the run ended:\n%s", log)
	}
}

// A runner that traps SIGTERM to clean up and then exits with a code (143) never dies "by a
// signal" — a user Cancel must still read as cancelled, not as a failed run. (Found driving the
// real app: the cancel showed an error.)
func TestRunAnalysisCancelTrapped(t *testing.T) {
	cli, _ := stubCLI(t, "trap 'echo cleaning up >&2; exit 143' TERM\necho started >&2\nwhile true; do sleep 0.05; done\n")
	h := &RunHandle{}
	go func() {
		time.Sleep(300 * time.Millisecond)
		h.Cancel()
	}()
	if _, err := cli.RunAnalysis(t.TempDir(), "", RunOptions{Handle: h}); !errors.Is(err, ErrCancelled) {
		t.Fatalf("a cancelled run that exits with a code is still cancelled, got %v", err)
	}
	// The next run on the same handle is not mistaken for a cancelled one.
	ok, _ := stubCLI(t, runOK)
	if _, err := ok.RunAnalysis(t.TempDir(), "HEAD", RunOptions{Handle: h}); err != nil {
		t.Fatalf("a later run on the same handle: %v", err)
	}
}

func TestRunAnalysisTimeout(t *testing.T) {
	cli, _ := stubCLI(t, "sleep 5\n")
	_, err := cli.RunAnalysis(t.TempDir(), "", RunOptions{Timeout: 200 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "timed out") || errors.Is(err, ErrCancelled) {
		t.Fatalf("a timeout is a failure, not a cancel: %v", err)
	}
}

func TestServeMap(t *testing.T) {
	cli, argv := stubCLI(t, "echo 'whydiff serve: http://127.0.0.1:8123/'\nwhile true; do sleep 1; done\n")
	url, stop, err := cli.ServeMap("/repo", "/m.json", ServeOptions{Port: 8123})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if url != "http://127.0.0.1:8123/" {
		t.Fatalf("serveMap surfaces the URL: %s", url)
	}
	av := readArgv(t, argv)
	if av[0] != "serve" || av[1] != "/m.json" || !slices.Contains(av, "--no-open") || slices.Contains(av, "--work") || av[slices.Index(av, "--port")+1] != "8123" {
		t.Fatalf("serve argv (no --work by default): %v", av)
	}
	stop()
	_, stop2, err := cli.ServeMap("/repo", "/m.json", ServeOptions{Work: true})
	if err != nil {
		t.Fatal(err)
	}
	stop2()
	if !slices.Contains(readArgv(t, argv), "--work") {
		t.Fatal("serveMap passes --work when asked")
	}

	dead, _ := stubCLI(t, "echo 'port in use' >&2\nexit 3\n")
	if _, _, err := dead.ServeMap("/r", "/m", ServeOptions{}); err == nil || !strings.Contains(err.Error(), "port in use") {
		t.Fatalf("a server that dies early says why: %v", err)
	}
	slow, _ := stubCLI(t, "sleep 5\n")
	if _, _, err := slow.ServeMap("/r", "/m", ServeOptions{StartTimeout: 200 * time.Millisecond}); err == nil || !strings.Contains(err.Error(), "in time") {
		t.Fatalf("a server that never prints its URL times out: %v", err)
	}
}

func TestExportHTML(t *testing.T) {
	cli, argv := stubCLI(t, `out=""; prev=""; for a in "$@"; do [ "$prev" = "--out" ] && out="$a"; prev="$a"; done; echo '<html>ok</html>' > "$out"`)
	out := filepath.Join(t.TempDir(), "shared.html")
	if err := cli.ExportHTML("/m.json", "/journal/dir", out, "/repo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal("no output file")
	}
	av := readArgv(t, argv)
	if av[0] != "assemble" || av[1] != "/m.json" || av[slices.Index(av, "--journal")+1] != "/journal/dir" || av[slices.Index(av, "--repo")+1] != "/repo" {
		t.Fatalf("assemble argv: %v", av)
	}
	_ = cli.ExportHTML("/m.json", "", filepath.Join(t.TempDir(), "s2.html"), "")
	if av := readArgv(t, argv); slices.Contains(av, "--journal") || slices.Contains(av, "--repo") {
		t.Fatalf("--journal/--repo omitted when not given: %v", av)
	}
	bad, _ := stubCLI(t, "echo 'no such map' >&2\nexit 2\n")
	if err := bad.ExportHTML("/m", "", "/o", ""); err == nil || !strings.Contains(err.Error(), "no such map") {
		t.Fatalf("export failure carries the reason: %v", err)
	}
}

func TestCountReview(t *testing.T) {
	dir := t.TempDir()
	if c := CountReview(dir); c == nil || *c != (ReviewCounts{}) {
		t.Fatalf("no journal counts zero: %+v", c)
	}
	ev := func(o map[string]any) string {
		o["at"], o["by"] = "2026-08-15T00:00:00Z", "ag"
		b, _ := json.Marshal(o)
		return string(b)
	}
	anchor := func(k string) map[string]any { return map[string]any{"kind": "file", "key": k} }
	lines := []string{
		ev(map[string]any{"type": "note.added", "noteId": "n1", "kind": "question", "anchor": anchor("a.js"), "text": "why here?"}),
		ev(map[string]any{"type": "note.added", "noteId": "n2", "kind": "note", "anchor": anchor("b.js"), "text": "a plain remark"}),
		ev(map[string]any{"type": "task.opened", "taskId": "t1", "anchor": anchor("c.js"), "state": "open", "origin": "instruction", "spec": "do", "acceptance": map[string]any{"kind": "manual", "what": "x"}}),
		ev(map[string]any{"type": "note.added", "noteId": "n3", "kind": "answer", "replyTo": "n1", "anchor": anchor("a.js"), "text": "because…"}),
	}
	_ = os.WriteFile(filepath.Join(dir, "review.log.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	c := CountReview(dir)
	// notes = pinned remarks only; discussions = threads with a question or a task (a.js, c.js);
	// blocking = the open task (the question was answered).
	if c == nil || *c != (ReviewCounts{Notes: 1, Discussions: 2, Blocking: 1}) {
		t.Fatalf("review counts: %+v", c)
	}
}

// Every file a run needs is embedded, and extraction lays them out with the launcher
// executable — the Electron packaging guard's job, for the new build.
func TestPluginEmbedAndExtract(t *testing.T) {
	for _, f := range whydiff.PluginRunFiles {
		if _, err := fs.Stat(whydiff.PluginFS, f); err != nil {
			t.Fatalf("the embedded plugin lacks %s: %v", f, err)
		}
	}
	if _, err := fs.Stat(whydiff.PluginFS, "bin/whydiff-local"); err == nil {
		t.Fatal("a local development binary must not ride in the app")
	}
	root := t.TempDir()
	pc := &PluginCache{FS: whydiff.PluginFS, Root: root}
	dir := must(pc.Dir())
	ver := must(PluginVersion(whydiff.PluginFS))
	if !strings.HasPrefix(filepath.Base(dir), ver+"-") {
		t.Fatalf("the cache dir is keyed by version: %s", dir)
	}
	for _, f := range whydiff.PluginRunFiles {
		want, _ := fs.ReadFile(whydiff.PluginFS, f)
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil || string(got) != string(want) {
			t.Fatalf("%s not extracted intact", f)
		}
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(filepath.Join(dir, "bin", "whydiff"))
		if st.Mode().Perm()&0o111 == 0 {
			t.Fatal("the launcher must be executable")
		}
	}
	// A second app start reuses the extraction; a damaged one (no completion marker) is redone.
	again := must((&PluginCache{FS: whydiff.PluginFS, Root: root}).Dir())
	if again != dir {
		t.Fatal("same content → same directory")
	}
	_ = os.Remove(filepath.Join(dir, pluginComplete))
	_ = os.Remove(filepath.Join(dir, "agents", "classifier.md"))
	redo := must((&PluginCache{FS: whydiff.PluginFS, Root: root}).Dir())
	if _, err := os.Stat(filepath.Join(redo, "agents", "classifier.md")); err != nil {
		t.Fatal("an incomplete extraction is redone")
	}
}
