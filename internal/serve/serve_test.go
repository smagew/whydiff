package serve

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/smagew/whydiff/internal/review"
	"github.com/smagew/whydiff/internal/translate"
)

// Contract tests for what the Node parity suite cannot show: behaviour under time (a CLI that
// hangs, a reviewer who closes the tab), concurrency (one worker at a time, parallel translate
// batches), and the process boundary (the argv is never a shell line, a missing CLI). The
// stubbed CLI is the test binary (TestMain in parity_test.go).

type testServer struct {
	t     *testing.T
	s     *Server
	base  string
	work  string
	repo  string
	out   *syncBuf
	token string
}

func startServer(t *testing.T, rules []map[string]any, git bool, tweak func(*Options)) *testServer {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stubbed CLI is a symlink to the test binary")
	}
	self, _ := os.Executable()
	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	os.MkdirAll(filepath.Join(repo, "src"), 0o755)
	os.WriteFile(filepath.Join(repo, "src", "a.ts"), []byte("export const a = 1\n"), 0o644)
	if git {
		for _, a := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-qm", "init"}} {
			if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t"}, a...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", a, err, out)
			}
		}
	}
	m, err := os.ReadFile(filepath.Join("..", "..", "examples", "rate-limit", "review-map.json"))
	if err != nil {
		t.Fatal(err)
	}
	mapPath := filepath.Join(work, "review-map.json")
	os.WriteFile(mapPath, m, 0o644)
	stub := filepath.Join(work, "fake-claude")
	os.Symlink(self, stub)
	rb, _ := json.Marshal(rules)
	os.WriteFile(filepath.Join(work, "rules.json"), rb, 0o644)
	os.WriteFile(filepath.Join(work, "stub.log"), nil, 0o644)
	t.Setenv("WHYDIFF_STUB_LOG", filepath.Join(work, "stub.log"))
	t.Setenv("WHYDIFF_STUB_RULES", filepath.Join(work, "rules.json"))
	t.Setenv("WHYDIFF_STUB_REPO", repo)
	out := &syncBuf{}
	o, err := Parse([]string{mapPath, "--repo", repo, "--claude-cmd", stub, "--no-open"})
	if err != nil {
		t.Fatal(err)
	}
	o.Out, o.Err = out, &syncBuf{}
	if git {
		o.Work = true
	}
	if tweak != nil {
		tweak(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go s.ServeListener(ln, true)
	// ServeListener runs the startup sweep before it accepts a connection: wait for the first
	// answer, or a test that makes worktrees races that sweep (TestSweepReclaimsOnlyOurWorktrees
	// failed 4 runs in 200 so, and in CI). In the real server nothing runs before startup ends.
	ready := false
	for i := 0; i < 200 && !ready; i++ {
		if res, err := http.Get("http://" + ln.Addr().String() + "/"); err == nil {
			res.Body.Close()
			ready = true
		} else {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if !ready {
		t.Fatal("the test server never answered")
	}
	return &testServer{t: t, s: s, base: "http://" + ln.Addr().String(), work: work, repo: repo, out: out, token: s.Token()}
}

func (ts *testServer) post(ctx context.Context, path string, body any) (*http.Response, string) {
	ts.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", ts.base+path, strings.NewReader(string(b)))
	req.Header.Set("x-whydiff-token", ts.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err.Error()
	}
	defer res.Body.Close()
	rb, _ := io.ReadAll(res.Body)
	return res, string(rb)
}

func lastEvent(t *testing.T, ndjson string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(ndjson), "\n")
	var ev map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &ev); err != nil {
		t.Fatalf("not ndjson: %q", ndjson)
	}
	return ev
}

func answer(text string) []string {
	r, _ := json.Marshal(map[string]any{"type": "result", "result": text})
	return []string{string(r)}
}

func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

// A CLI that hangs past the budget is killed, and the page is told why.
func TestAskTimeoutKillsTheCLI(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ts := startServer(t, []map[string]any{{"match": "", "sleepMs": 30000, "pidFile": pidFile, "lines": answer("too late")}}, false,
		func(o *Options) { o.Timeout = 1500 * time.Millisecond })
	start := time.Now()
	_, body := ts.post(context.Background(), "/api/ask", map[string]any{"question": "hang"})
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the ask waited %s for a hung CLI", took)
	}
	ev := lastEvent(t, body)
	if ev["kind"] != "error" || ev["error"] != "timed out after 2s" {
		t.Fatalf("want the timeout reported as Node words it (Math.round of seconds), got %v", ev)
	}
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(string(b))
	deadline := time.Now().Add(3 * time.Second)
	for alive(pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 || alive(pid) {
		t.Fatalf("the hung CLI (pid %d) is still running after the timeout", pid)
	}
}

// Answers outlive the tab: a reviewer who closes the page mid-answer still finds the answer in
// the journal — the CLI is not killed with the connection.
func TestAnswerSurvivesAClosedTab(t *testing.T) {
	ts := startServer(t, []map[string]any{{"match": "", "sleepMs": 800, "lines": answer("the answer")}}, false, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	ts.post(ctx, "/api/ask", map[string]any{"anchorKey": "story:0", "question": "slow one"})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(ts.work, review.ReviewLog)); err == nil && strings.Contains(string(b), "the answer") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the answer was lost when the client disconnected")
}

// The prompt reaches the CLI as one argv entry: shell syntax in a question runs nothing.
func TestPromptIsNeverAShellLine(t *testing.T) {
	ts := startServer(t, []map[string]any{{"match": "", "lines": answer("ok")}}, false, nil)
	marker := filepath.Join(ts.work, "pwned")
	q := "x $(touch " + marker + ") `touch " + marker + "`; touch " + marker
	_, body := ts.post(context.Background(), "/api/ask", map[string]any{"question": q})
	if lastEvent(t, body)["kind"] != "done" {
		t.Fatalf("ask failed: %s", body)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("shell syntax in a question was executed")
	}
	log, _ := os.ReadFile(filepath.Join(ts.work, "stub.log"))
	var call struct{ Argv []string }
	json.Unmarshal([]byte(strings.Split(string(log), "\n")[0]), &call)
	if len(call.Argv) < 2 || call.Argv[0] != "-p" || !strings.Contains(call.Argv[1], q) {
		t.Fatalf("the question did not arrive intact as the -p argument: %q", call.Argv)
	}
}

func TestMissingCLIIsReported(t *testing.T) {
	ts := startServer(t, nil, false, func(o *Options) { o.ClaudeCmd = "/nonexistent/claude" })
	_, body := ts.post(context.Background(), "/api/ask", map[string]any{"question": "q"})
	if ev := lastEvent(t, body); ev["error"] != "/nonexistent/claude failed to start: spawn /nonexistent/claude ENOENT" {
		t.Fatalf("got %v", ev)
	}
}

func TestBodyTooLarge(t *testing.T) {
	ts := startServer(t, nil, false, nil)
	res, body := ts.post(context.Background(), "/api/note", map[string]any{"text": strings.Repeat("x", 1_000_001)})
	if res.StatusCode != 400 || !strings.Contains(body, "body too large") {
		t.Fatalf("got %d %s", res.StatusCode, body)
	}
}

// Several translate batches run in parallel; every string lands in the catalog whatever order
// they come back in, and the rebuilt page carries the language.
func TestTranslateSeveralBatches(t *testing.T) {
	ts := startServer(t, []map[string]any{{"match": "TARGET_LANGUAGE:", "translate": true, "sleepMs": 50}}, false, nil)
	_, body := ts.post(context.Background(), "/api/translate", map[string]any{"lang": "de"})
	ev := lastEvent(t, body)
	if ev["kind"] != "done" {
		t.Fatalf("translate failed: %s", body)
	}
	progress := strings.Count(body, `"kind":"progress"`)
	if progress < 3 {
		t.Fatalf("expected several batches, saw %d progress events", progress)
	}
	cat := translate.ReadCatalog(ts.work, "de")
	raw, _ := json.Marshal(cat)
	var c struct {
		Strings map[string]struct{ Src, Text string }
		UI      map[string]any
	}
	json.Unmarshal(raw, &c)
	if n := len(c.Strings) + len(c.UI); int(ev["taken"].(float64)) != n || n < translate.Chunk+1 {
		t.Fatalf("taken %v, catalog holds %d strings and %d labels", ev["taken"], len(c.Strings), len(c.UI))
	}
	for k, e := range c.Strings {
		if e.Text != "«"+e.Src+"»" {
			t.Fatalf("%s: %q is not the translation of %q", k, e.Text, e.Src)
		}
	}
	res, err := http.Get(ts.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(page), `<template data-dg-lang="de">`) {
		t.Fatal("the page was not rebuilt with the new language")
	}
}

// One worker at a time: a second /api/work while one runs is refused, not queued.
func TestOneWorkerAtATime(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	ts := startServer(t, []map[string]any{{"match": "", "sleepMs": 1500, "lines": answer("done"), "write": []map[string]string{{"path": "src/a.ts", "content": "export const a = 2\n"}}}}, true, nil)
	var ids []string
	for range 2 {
		_, b := ts.post(context.Background(), "/api/task", map[string]any{"anchorKey": "story:0", "spec": "s", "acceptance": map[string]string{"type": "manual", "what": "w"}})
		var r struct{ Task struct{ TaskID string } }
		json.Unmarshal([]byte(b), &r)
		ids = append(ids, r.Task.TaskID)
	}
	first := make(chan string)
	go func() {
		_, b := ts.post(context.Background(), "/api/work", map[string]any{"taskId": ids[0]})
		first <- b
	}()
	time.Sleep(500 * time.Millisecond)
	res, body := ts.post(context.Background(), "/api/work", map[string]any{"taskId": ids[1]})
	if res.StatusCode != 409 || !strings.Contains(body, "already working "+ids[0]) {
		t.Fatalf("second worker: %d %s", res.StatusCode, body)
	}
	if ev := lastEvent(t, <-first); ev["kind"] != "done" {
		t.Fatalf("first worker: %v", ev)
	}
	if b, _ := os.ReadFile(filepath.Join(ts.repo, "src", "a.ts")); string(b) != "export const a = 1\n" {
		t.Fatal("the worker edited the reviewed tree instead of its worktree")
	}
}

// Startup under --work reclaims our own leftover worktrees and never touches anyone else's.
func TestSweepReclaimsOnlyOurWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	ts := startServer(t, nil, true, nil)
	ours := filepath.Join(t.TempDir(), "whydiff-work-t_abcdef-123456")
	theirs := filepath.Join(t.TempDir(), "someone-elses")
	for _, d := range []string{ours, theirs} {
		if out, err := exec.Command("git", "-C", ts.repo, "worktree", "add", "--detach", d, "HEAD").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	ts.s.sweepWorktrees()
	list, _ := exec.Command("git", "-C", ts.repo, "worktree", "list", "--porcelain").Output()
	if strings.Contains(string(list), "whydiff-work-") {
		t.Fatalf("a leftover worktree survived the sweep:\n%s", list)
	}
	if !strings.Contains(string(list), "someone-elses") {
		t.Fatalf("the sweep removed a worktree that is not ours:\n%s", list)
	}
	if _, err := os.Stat(ours); err == nil {
		t.Fatal("the leftover worktree's directory is still on disk")
	}
	if !strings.Contains(ts.out.String(), "reclaimed 1 leftover worktree(s)") {
		t.Fatalf("the sweep was not reported: %s", ts.out.String())
	}
}

func TestParsePatch(t *testing.T) {
	patch := "diff --git a/x y.ts b/x y.ts\nnew file mode 100644\n--- /dev/null\n+++ b/x y.ts\n@@ -0,0 +1,2 @@\n+one\n+two\n\\ No newline at end of file\ndiff --git a/a.ts b/a.ts\r\n--- a/a.ts\n+++ b/a.ts\n@@ -1 +1 @@\n-old\n+new\n ctx\n"
	got := review.Stringify(parsePatch(patch), 0)
	// Node: a CRLF header line has no " b/…$" match (`.` stops at \r), so its path is "?".
	want := `[{"path":"x y.ts","isNew":true,"add":2,"del":0,"hunks":[["ctx","@@ -0,0 +1,2 @@"],["add","one"],["add","two"]]},{"path":"?","isNew":false,"add":1,"del":1,"hunks":[["ctx","@@ -1 +1 @@"],["del","old"],["add","new"],["ctx","ctx"]]}]`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
