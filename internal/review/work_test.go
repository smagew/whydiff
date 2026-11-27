package review

// The journal half of tests/work.mjs, tests/work-harden.mjs and tests/work-rerun.mjs.
//
// Those Node tests drive `serve.mjs --work` end to end (a real git worktree, a stubbed
// claude, Playwright on the Tasks tab). The worktree, the patch gate and the page belong
// to the serve port; what belongs here is the exact sequence of events serve appends at
// each step, and that the projection the Tasks tab reads says the right thing after each
// one. The sequences below are copied from scripts/serve.mjs (workTask, applyPatch,
// /api/task-state) and the viewer's rerun().

import (
	"testing"
)

func workAnchor() *Obj {
	return NewObj("kind", "gap", "key", "gap:0", "label", "nothing covers an unshipped order", "files", []any{"refunds.js"})
}

func appendBy(t *testing.T, dir, by string, evs ...*Obj) *State {
	t.Helper()
	_, s, err := AppendEvents(dir, evs, AppendOptions{By: by})
	if err != nil {
		t.Fatalf("serve's append was refused: %v", err)
	}
	return s
}

func TestWorkedTaskLifecycle(t *testing.T) {
	dir := t.TempDir()
	appendOK(t, dir,
		note("instruction", workAnchor(), "Settle unshipped orders too.", "by", "reviewer"),
		taskOpened("t_w1", workAnchor(), "threadKey", "gap:0", "spec", "Settle unshipped orders too.", "acceptance", testAcc("test_unshipped")),
	)

	// workTask: an open task is claimed before the worker starts.
	s := appendBy(t, dir, "claude", NewObj("type", "task.state", "taskId", "t_w1", "state", "in_progress"))
	if s.Task("t_w1").Str("state") != "in_progress" || s.Counts.InProgress != 1 {
		t.Fatal("a claimed task is not shown as in progress")
	}
	// …and comes back as a report plus a resolution carrying the patch.
	s = appendBy(t, dir, "claude",
		note("report", workAnchor(), "Added refunds.test.js and settled unshipped orders.", "taskId", "t_w1", "steps", []any{"Edit refunds.js"}),
		NewObj("type", "task.resolved", "taskId", "t_w1", "patch", "/repo/.whydiff/tasks/t_w1.patch", "files", []any{"refunds.js", "refunds.test.js"}),
	)
	tk := s.Task("t_w1")
	if tk.Str("state") != "done" || get(tk.Get("resolution"), "patch") != "/repo/.whydiff/tasks/t_w1.patch" {
		t.Fatalf("the worked task was not resolved with its patch: %s", Stringify(tk, 0))
	}
	if len(get(tk.Get("resolution"), "files").([]any)) != 2 {
		t.Fatal("the patched files were not recorded")
	}
	reported := false
	for _, n := range s.Notes {
		if n.Str("kind") == "report" && n.Str("taskId") == "t_w1" {
			reported = true
		}
	}
	if !reported {
		t.Fatal("the worker report was not journalled")
	}
	if s.Counts.Blocking != 0 {
		t.Fatal("a done task still blocks")
	}

	// applyPatch: the reviewer's decision, with the applied files on the note.
	s = appendBy(t, dir, "reviewer", note("decision", tk.Obj("anchor"), "Patch applied to the working tree: refunds.js, refunds.test.js",
		"by", "reviewer", "taskId", "t_w1", "applied", tk.Obj("resolution").Get("files")))
	var decision *Obj
	for _, n := range s.Notes {
		if n.Get("applied") != Undefined {
			decision = n
		}
	}
	if decision == nil || decision.Str("taskId") != "t_w1" || decision.Str("by") != "reviewer" {
		t.Fatalf("the apply was not journalled as the reviewer's decision: %v", decision)
	}
	if s.Task("t_w1").Str("state") != "done" {
		t.Fatal("applying a patch changed the task state")
	}

	// A regenerated map without the task's place: the task is labelled stale, keeps its
	// text, and its thread is still readable.
	s = appendBy(t, dir, "claude", NewObj("type", "anchor.rebound", "oldKey", "gap:0", "how", "stale", "mapId", "m_next"))
	a := s.Task("t_w1").Obj("anchor")
	if a.Get("stale") != true {
		t.Fatal("a task whose place in the report is gone is not labelled stale")
	}
	if a.Str("label") != "nothing covers an unshipped order" {
		t.Fatal("the stale task lost the text of its place")
	}
	if len(ThreadOf(s, s.Task("t_w1"))) < 3 {
		t.Fatal("a stale thread lost its discussion")
	}
}

func TestEmptyRunHandsTheTaskBack(t *testing.T) {
	dir := t.TempDir()
	appendBy(t, dir, "reviewer", taskOpened("t_w3", workAnchor(), "threadKey", "gap:0", "spec", "Check the limiter and produce nothing if it is already right.",
		"acceptance", NewObj("type", "manual", "what", "read the report")))
	appendBy(t, dir, "claude", NewObj("type", "task.state", "taskId", "t_w3", "state", "in_progress"))
	// A resolution with an empty patch would be a lie; serve hands the task back instead.
	s := appendBy(t, dir, "claude",
		note("report", workAnchor(), "Already correct; no changes.", "taskId", "t_w3"),
		NewObj("type", "task.state", "taskId", "t_w3", "state", "open"),
	)
	tk := s.Task("t_w3")
	if tk.Str("state") != "open" || tk.Get("resolution") != nil {
		t.Fatalf("an empty run did not hand the task back without a resolution: %s", Stringify(tk, 0))
	}
}

func TestRerunReopensAndReworks(t *testing.T) {
	dir := t.TempDir()
	anchor := NewObj("kind", "file", "key", "file:f.js", "label", "f.js", "files", []any{"f.js"})
	appendOK(t, dir, taskOpened("t_r1", anchor, "threadKey", "file:f.js", "spec", "Set VALUE to worked.", "acceptance", NewObj("type", "manual", "what", "read it")))
	appendBy(t, dir, "claude", NewObj("type", "task.state", "taskId", "t_r1", "state", "in_progress"))
	appendBy(t, dir, "claude", NewObj("type", "task.resolved", "taskId", "t_r1", "patch", "p1.patch", "files", []any{"f.js"}))

	// The patch no longer fits: Re-run reopens the task (/api/task-state, by the reviewer)…
	s := appendBy(t, dir, "reviewer", NewObj("type", "task.state", "taskId", "t_r1", "state", "open"))
	if s.Task("t_r1").Str("state") != "open" || s.Counts.Blocking != 1 {
		t.Fatal("a reopened task is not open and blocking again")
	}
	// …and works it again against the tree as it stands; the new patch replaces the old.
	appendBy(t, dir, "claude", NewObj("type", "task.state", "taskId", "t_r1", "state", "in_progress"))
	s = appendBy(t, dir, "claude", NewObj("type", "task.resolved", "taskId", "t_r1", "patch", "p2.patch", "files", []any{"f.js"}))
	s = appendBy(t, dir, "reviewer", note("decision", anchor, "Patch applied to the working tree: f.js", "by", "reviewer", "taskId", "t_r1", "applied", []any{"f.js"}))
	tk := s.Task("t_r1")
	if tk.Str("state") != "done" || get(tk.Get("resolution"), "patch") != "p2.patch" {
		t.Fatalf("the applied re-run was not journalled: %s", Stringify(tk, 0))
	}
	var states []string
	for _, h := range tk.Get("history").([]any) {
		states = append(states, h.([]any)[1].(string))
	}
	want := "open in_progress done open in_progress done"
	if got := joinStrings(states); got != want {
		t.Fatalf("the history does not tell the re-run: %s", got)
	}
}

// Two tasks on one place (tests/work-harden.mjs): both are listed on the same thread,
// and the next task is the older one.
func TestTwoTasksOnOnePlace(t *testing.T) {
	dir := t.TempDir()
	anchor := NewObj("kind", "file", "key", "file:f.txt", "label", "f.txt", "files", []any{"f.txt"})
	ma := NewObj("type", "manual", "what", "read it")
	_, s, err := AppendEvents(dir, []*Obj{
		taskOpened("t_a", anchor, "threadKey", "file:f.txt", "spec", "Change the TARGET line.", "acceptance", ma),
		taskOpened("t_b", anchor, "threadKey", "file:f.txt", "spec", "Change the TARGET line.", "acceptance", ma),
	}, AppendOptions{Now: "2026-08-12T00:00:00.000Z"})
	if err != nil {
		t.Fatal(err)
	}
	if ids := s.Threads.Obj("file:f.txt").Get("taskIds").([]any); len(ids) != 2 {
		t.Fatalf("the thread does not list both tasks: %v", ids)
	}
	if next, _ := NextTask(s); next.Str("taskId") != "t_a" {
		t.Fatal("with equal timestamps the first-opened task must come first (stable order)")
	}
}

func joinStrings(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out
}
