package review

// Contract test for the review journal, ported from tests/review.mjs.
//
// What it pins down: an append-only log survives a torn line, refuses an event it cannot
// later read back, enforces the task state machine and typed acceptance, tolerates events
// from a newer whydiff, resolves rebind chains, and brings a pre-journal threads.json
// forward exactly once.

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	anchor = func() *Obj {
		return NewObj("kind", "story", "key", "story:3", "label", "customer: I get my money back", "files", []any{"api/refunds.py"})
	}
	storyAcc = func() *Obj { return NewObj("type", "story", "key", "story:3", "becomes", "delivered") }
	testAcc  = func(name string) *Obj { return NewObj("type", "test", "name", name) }
)

func appendOK(t *testing.T, dir string, evs ...*Obj) ([]*Obj, *State) {
	t.Helper()
	stamped, state, err := AppendEvents(dir, evs, AppendOptions{})
	if err != nil {
		t.Fatalf("append refused: %v", err)
	}
	return stamped, state
}

func refuses(t *testing.T, dir string, re, msg string, evs ...*Obj) {
	t.Helper()
	_, _, err := AppendEvents(dir, evs, AppendOptions{})
	if err == nil {
		t.Fatalf("%s — nothing refused", msg)
	}
	if !regexp.MustCompile(re).MatchString(err.Error()) {
		t.Fatalf("%s — wrong error: %v", msg, err)
	}
}

func note(kind string, a *Obj, text string, kv ...any) *Obj {
	o := NewObj("type", "note.added", "kind", kind, "anchor", a, "text", text)
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

func taskOpened(id string, a *Obj, kv ...any) *Obj {
	o := NewObj("type", "task.opened", "taskId", id, "anchor", a, "origin", "reviewer", "spec", "Settle refunds for unshipped orders.", "state", "open")
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

func TestNotesIDsThreadsAnswered(t *testing.T) {
	dir := t.TempDir()
	qid := NewID("n", nil)
	events, state := appendOK(t, dir,
		note("question", anchor(), "Why is this broken?", "noteId", qid, "by", "reviewer"),
		note("answer", anchor(), "Settlement never runs.", "by", "claude", "steps", []any{"read api/refunds.py"}, "replyTo", qid),
	)
	if len(events) != 2 {
		t.Fatal("two notes were not appended")
	}
	idRe := regexp.MustCompile(`^ev_[0-9a-f]{6}$`)
	for _, e := range events {
		if !idRe.MatchString(e.Str("id")) {
			t.Fatalf("event ids are not opaque tokens: %s", e.Str("id"))
		}
		if !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`).MatchString(e.Str("at")) {
			t.Fatalf("events were not timestamped as toISOString does: %q", e.Str("at"))
		}
	}
	if !regexp.MustCompile(`^n_[0-9a-f]{6}$`).MatchString(events[1].Str("noteId")) {
		t.Fatalf("a note without a noteId was not given one: %q", events[1].Str("noteId"))
	}
	if state.Notes[0].Get("answered") != true {
		t.Fatal("the answer did not close its question")
	}
	if state.Counts.Unanswered != 0 {
		t.Fatalf("unanswered miscounted: %d", state.Counts.Unanswered)
	}
	if n := len(state.Threads.Obj("story:3").Get("noteIds").([]any)); n != 2 {
		t.Fatalf("the thread did not collect both notes: %d", n)
	}

	// The projection file is written beside the log, and the log is the source.
	if !exists(filepath.Join(dir, ReviewLog)) {
		t.Fatal("no journal file")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, ReviewState))
	written, _ := Parse(raw)
	if get(get(written, "counts"), "notes") != float64(2) {
		t.Fatal("projection file does not match the log")
	}

	// A second question on the same anchor, unanswered, is what blocks a merge.
	_, after := appendOK(t, dir, note("question", anchor(), "And the migration?"))
	if after.Counts.Unanswered != 1 || after.Counts.Blocking != 1 {
		t.Fatalf("an unanswered question must block: %+v", after.Counts)
	}
	tu := turns(after)
	if len(tu) != 1 {
		t.Fatal("an unanswered question leaked into the panel shape")
	}
	turn := tu[0]
	if turn.Str("kind") != "ask" || turn.Str("anchorKey") != "story:3" || turn.Str("request") == "" || turn.Str("response") == "" || len(turn.Get("steps").([]any)) != 1 {
		t.Fatalf("turn shape lost a field: %s", Stringify(turn, 0))
	}
	if turn.Get("plan") != nil || turn.Get("task") != nil {
		t.Fatal("a plain question came back with a plan or a task")
	}
}

func TestRefusalsWriteNothing(t *testing.T) {
	dir := t.TempDir()
	refuses(t, dir, `unknown event type`, "an unknown event type was accepted", NewObj("type", "note.pondered", "kind", "question", "anchor", anchor(), "text", "x"))
	refuses(t, dir, `anchor has no key`, "an anchor without a key was accepted", note("question", NewObj("kind", "story"), "x"))
	refuses(t, dir, `empty question`, "an empty question was accepted", note("question", anchor(), "   "))
	refuses(t, dir, `author must be`, "an unknown author was accepted", note("question", anchor(), "x", "by", "nobody"))
	if exists(filepath.Join(dir, ReviewLog)) {
		t.Fatal("a rejected batch still created the journal")
	}
	// A batch is all-or-nothing: the valid first event must not survive the invalid second.
	refuses(t, dir, `unknown taskId`, "a batch with a bad event was accepted",
		note("question", anchor(), "fine"), NewObj("type", "task.state", "taskId", "t_nope", "state", "open"))
	if exists(filepath.Join(dir, ReviewLog)) {
		t.Fatal("a partially valid batch wrote the good half")
	}
}

func proposal(a *Obj, text string, p *Obj) *Obj {
	return NewObj("type", "note.added", "by", "claude", "kind", "proposal", "anchor", a, "text", text, "proposal", p)
}

func TestProposalsNeedFindingAndVariants(t *testing.T) {
	dir := t.TempDir()
	refuses(t, dir, `must cite the finding`, "a proposal without a finding was accepted",
		proposal(anchor(), "", NewObj("variants", []any{NewObj("kind", "local", "what", "guard it")})))
	refuses(t, dir, `needs variants, or noFixNeeded`, "an empty proposal was accepted",
		proposal(anchor(), "", NewObj("finding", "story:3", "variants", []any{})))
	refuses(t, dir, `variant 0 has no kind`, "a variant with an invented kind was accepted",
		proposal(anchor(), "", NewObj("finding", "story:3", "variants", []any{NewObj("kind", "cheap", "what", "x")})))
	_, state := appendOK(t, dir, proposal(anchor(), "", NewObj("finding", "story:3", "noFixNeeded", "the path is unreachable in production")))
	if !truthy(get(state.Notes[0].Get("proposal"), "noFixNeeded")) {
		t.Fatal("noFixNeeded is a valid answer and was dropped")
	}
}

func TestProposalTurnsAndCoverage(t *testing.T) {
	rm, _ := Parse([]byte(`{
		"standards": [{"severity":"warn","finding":"the guard runs after the counter"},{"severity":"ok","finding":"naming matches"}],
		"tests": {"gaps": ["nothing covers the unshipped path","no test for the burst window"]},
		"userStories": {"stories": [{"status":"broken","story":"I get my money back"},{"status":"delivered","story":"I see an error"}]}}`))
	found := mapFindings(rm)
	var keys []string
	for _, f := range found {
		keys = append(keys, f.Str("key"))
	}
	if strings.Join(keys, ",") != "finding:0,gap:0,gap:1,story:0" {
		t.Fatalf("only the map's actual problems are findings: %v", keys)
	}
	cov := coverage(rm, project(nil))
	if cov.Total != 4 || cov.Decided != 0 {
		t.Fatalf("nothing is decided on an empty journal: %+v", cov)
	}

	dir := t.TempDir()
	gap := NewObj("kind", "gap", "key", "gap:0", "label", "nothing covers the unshipped path")
	variant := NewObj("kind", "local", "what", "Guard the unshipped path.", "cost", "an hour", "risk", "none", "blast", []any{}, "acceptance", testAcc("test_guard"))
	refuses(t, dir, `variant 0: acceptance is required`, "a variant with no criterion was accepted",
		proposal(gap, "p", NewObj("finding", "gap:0", "variants", []any{NewObj("kind", "local", "what", "guard it")})))

	pid := NewID("n", nil)
	p := proposal(gap, "The guard runs too late.", NewObj("finding", "gap:0", "variants", []any{variant}))
	p.Set("noteId", pid)
	_, state := appendOK(t, dir, p)
	pt := turns(state)[0]
	if pt.Str("kind") != "proposal" || pt.Get("request") != nil {
		t.Fatalf("a proposal is its own turn with no request: %s", Stringify(pt, 0))
	}
	if get(get(get(pt.Get("proposal"), "variants"), "0"), "kind") != "local" {
		t.Fatal("the variants did not survive onto the turn")
	}
	if pt.Get("task") != nil {
		t.Fatal("a proposal opened a task by itself")
	}
	if coverage(rm, state).Decided != 0 {
		t.Fatal("an offered option counts as a decision, which it is not")
	}

	// Choosing one is the decision; the task keeps the finding it came from.
	_, state = appendOK(t, dir, taskOpened("t_p1", gap, "threadKey", "gap:0", "origin", "proposal", "finding", "gap:0", "from", pid,
		"spec", variant.Get("what"), "acceptance", variant.Get("acceptance")))
	if get(turns(state)[0].Get("task"), "taskId") != "t_p1" {
		t.Fatal("the chosen option did not attach to its proposal")
	}
	cov = coverage(rm, state)
	for _, f := range cov.Open {
		if f.Str("key") == "gap:0" {
			t.Fatal("a chosen option did not settle its finding")
		}
	}
	if cov.Decided != 1 {
		t.Fatalf("a chosen option settles its finding: %+v", cov)
	}

	// "No fix needed" is also a decision — that is the point of storing it.
	dir2 := t.TempDir()
	_, s2 := appendOK(t, dir2, proposal(gap, "nothing to do", NewObj("finding", "gap:0", "noFixNeeded", "the path is unreachable in production")))
	if coverage(rm, s2).Decided != 1 {
		t.Fatal(`an explicit "no fix needed" left the finding undecided`)
	}
	if !truthy(get(turns(s2)[0].Get("proposal"), "noFixNeeded")) {
		t.Fatal("noFixNeeded did not reach the turn")
	}
}

func TestInstructPlanDecision(t *testing.T) {
	dir := t.TempDir()
	iid := NewID("n", nil)
	plan := NewObj("spec", "Settle refunds for unshipped orders.", "acceptance", testAcc("test_settles"), "files", []any{"api/refunds.py"}, "risks", []any{}, "questions", []any{})
	refuses(t, dir, `plan: acceptance is required`, "a plan with no acceptance was accepted",
		note("report", anchor(), "p", "by", "claude", "plan", NewObj("spec", "x")))
	refuses(t, dir, `a plan needs a spec`, "a plan with no spec was accepted",
		note("report", anchor(), "p", "by", "claude", "plan", NewObj("acceptance", plan.Get("acceptance"))))

	_, state := appendOK(t, dir,
		note("instruction", anchor(), "Make refunds settle.", "noteId", iid),
		note("report", anchor(), "I would guard the unshipped path.", "by", "claude", "plan", plan, "replyTo", iid),
	)
	tt := turns(state)[0]
	if tt.Str("kind") != "instruct" {
		t.Fatalf("an instruction did not pair into an instruct turn: %s", tt.Str("kind"))
	}
	if get(get(tt.Get("plan"), "acceptance"), "name") != "test_settles" {
		t.Fatal("the plan was not carried onto the turn")
	}
	if tt.Get("task") != nil || tt.Get("decision") != nil {
		t.Fatal("an instruction opened a task before anyone agreed")
	}
	if state.Counts.Blocking != 0 {
		t.Fatal("an unapproved plan blocks a merge, which it should not")
	}

	// Agreeing opens the task, and the turn it came from now carries it.
	_, state = appendOK(t, dir, taskOpened("t_c1", anchor(), "threadKey", "story:3", "from", iid, "spec", plan.Get("spec"), "acceptance", plan.Get("acceptance")))
	tt = turns(state)[0]
	if get(tt.Get("task"), "taskId") != "t_c1" || get(tt.Get("task"), "state") != "open" {
		t.Fatalf("the task did not attach to its turn: %s", Stringify(tt.Get("task"), 0))
	}
	if state.Counts.Blocking != 1 {
		t.Fatal("an agreed task does not block a merge, which it should")
	}

	// Turning a plan down instead: recorded on the instruction, so it is not re-offered.
	dir2 := t.TempDir()
	iid2 := NewID("n", nil)
	_, s2 := appendOK(t, dir2,
		note("instruction", anchor(), "Rename the field.", "noteId", iid2),
		note("report", anchor(), "plan", "by", "claude", "plan", plan, "replyTo", iid2),
		note("decision", anchor(), "Plan not taken up.", "replyTo", iid2),
	)
	if turns(s2)[0].Get("decision") != "Plan not taken up." {
		t.Fatal("a turned-down plan left no decision on its turn")
	}
	if turns(s2)[0].Get("task") != nil || s2.Counts.Tasks != 0 {
		t.Fatal("declining a plan opened a task")
	}
}

func TestTaskMachine(t *testing.T) {
	dir := t.TempDir()
	base := func(kv ...any) *Obj { return taskOpened("t_a1", anchor(), kv...) }
	refuses(t, dir, `acceptance is required`, "a task without acceptance was accepted", base())
	refuses(t, dir, `unknown acceptance type`, "an untyped acceptance was accepted", base("acceptance", NewObj("type", "vibes", "what", "looks fine")))
	refuses(t, dir, `needs a non-empty name`, "a test acceptance without a test name was accepted", base("acceptance", NewObj("type", "test")))
	refuses(t, dir, `must keep the finding`, "a proposal-born task lost its finding", base("acceptance", storyAcc(), "origin", "proposal"))
	refuses(t, dir, `opens at proposed or open`, "a task was opened straight into done", base("acceptance", storyAcc(), "state", "done"))

	_, state := appendOK(t, dir, base("acceptance", storyAcc()))
	if state.Tasks[0].Str("state") != "open" || state.Counts.Blocking != 1 {
		t.Fatal("an open task must block a merge")
	}
	refuses(t, dir, `is open, not done`, "a task was verified before it was done", NewObj("type", "task.verified", "taskId", "t_a1", "evidence", "trust me"))
	refuses(t, dir, `cannot go open → verified`, "the state machine let open jump to verified", NewObj("type", "task.state", "taskId", "t_a1", "state", "verified"))
	refuses(t, dir, `declining needs a reason`, "a task was declined without a reason", NewObj("type", "task.state", "taskId", "t_a1", "state", "declined"))
	refuses(t, dir, `missing patch`, "a resolution with no patch was accepted", NewObj("type", "task.resolved", "taskId", "t_a1", "files", []any{"api/refunds.py"}))

	_, state = appendOK(t, dir, NewObj("type", "task.resolved", "taskId", "t_a1", "files", []any{"api/refunds.py"}, "patch", ".whydiff/tasks/t_a1.patch", "followUpMapId", "m_2"))
	if state.Tasks[0].Str("state") != "done" {
		t.Fatal("resolving did not reach done")
	}
	if get(state.Tasks[0].Get("resolution"), "followUpMapId") != "m_2" {
		t.Fatal("the follow-up map was dropped")
	}
	refuses(t, dir, `without evidence`, "verification without evidence was accepted", NewObj("type", "task.verified", "taskId", "t_a1", "evidence", "  "))

	_, state = appendOK(t, dir, NewObj("type", "task.verified", "taskId", "t_a1", "evidence", "test_refund_unshipped_order_settles passes"))
	if state.Tasks[0].Str("state") != "verified" || state.Counts.Blocking != 0 {
		t.Fatal("a verified task still blocks")
	}
	refuses(t, dir, `cannot go verified → `, "verified is not terminal", NewObj("type", "task.state", "taskId", "t_a1", "state", "open"))
	if len(state.Tasks[0].Get("history").([]any)) < 3 {
		t.Fatalf("the task kept no history: %s", Stringify(state.Tasks[0].Get("history"), 0))
	}

	// A declined proposal is information: it stays, with its reason.
	dir2 := t.TempDir()
	_, s2 := appendOK(t, dir2, taskOpened("t_b1", anchor(), "origin", "proposal", "finding", "story:3", "spec", "Rewrite settlement.", "state", "proposed", "acceptance", storyAcc()))
	if s2.Counts.Blocking != 0 || s2.Counts.Proposed != 1 {
		t.Fatal("a proposal must not block a merge on its own")
	}
	_, s2 = appendOK(t, dir2, NewObj("type", "task.state", "taskId", "t_b1", "state", "declined", "reason", "out of scope for this change"))
	if s2.Tasks[0].Get("declinedReason") != "out of scope for this change" {
		t.Fatal("the decline reason was dropped")
	}
	if s2.Counts.Declined != 1 || s2.Counts.Blocking != 0 {
		t.Fatal("a declined task still counted")
	}
}

func TestForwardCompatAndTornLine(t *testing.T) {
	dir := t.TempDir()
	appendOK(t, dir, note("question", anchor(), "first"))
	// An event kind only a newer whydiff knows, plus a line cut off mid-write.
	f, _ := os.OpenFile(filepath.Join(dir, ReviewLog), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"id":"ev_ffffff","at":"2026-08-06T00:00:00Z","by":"claude","type":"review.summarised","text":"x"}` + "\n")
	f.WriteString(`{"id":"ev_broke","type":"note.ad`)
	f.Close()
	_, skipped, state, err := ReadReview(dir)
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 1 {
		t.Fatalf("the torn line was not counted as skipped: %d", skipped)
	}
	if len(state.Notes) != 1 {
		t.Fatal("the torn line took a good note down with it")
	}
	if len(state.Unknown) != 1 || state.Unknown[0].Str("type") != "review.summarised" {
		t.Fatal("an event from a newer whydiff was not preserved")
	}
	// And appending still works after the torn line (in the returned state — see the
	// afterTornLine golden for what a later read sees: the glued line is lost, as in Node).
	_, after := appendOK(t, dir, note("question", anchor(), "second"))
	if len(after.Notes) != 2 {
		t.Fatal("could not append after a torn line")
	}
}

func TestRebindChains(t *testing.T) {
	sel := NewObj("kind", "selection", "key", "selection:abc", "quote", "settlement only runs from the fulfilment path")
	ev := func(kv ...any) any { return NewObj(kv...) }
	events := []any{
		ev("type", "note.added", "id", "ev_1", "noteId", "n_1", "at", "2026-08-06T10:00:00Z", "by", "reviewer", "kind", "question", "anchor", sel, "text", "q"),
		ev("type", "note.added", "id", "ev_2", "noteId", "n_2", "at", "2026-08-06T10:00:01Z", "by", "reviewer", "kind", "question", "anchor", anchor(), "text", "q2"),
		ev("type", "anchor.rebound", "id", "ev_3", "at", "2026-08-06T11:00:00Z", "by", "claude", "oldKey", "selection:abc", "newKey", "selection:def", "how", "quote", "mapId", "m_2"),
		ev("type", "anchor.rebound", "id", "ev_4", "at", "2026-08-06T11:00:01Z", "by", "claude", "oldKey", "selection:def", "newKey", "selection:ghi", "how", "exact", "mapId", "m_3"),
		ev("type", "anchor.rebound", "id", "ev_5", "at", "2026-08-06T11:00:02Z", "by", "claude", "oldKey", "story:3", "how", "stale", "mapId", "m_3"),
	}
	state := project(events)
	moved := state.Notes[0].Obj("anchor")
	if moved.Str("key") != "selection:ghi" {
		t.Fatalf("rebind chain not followed: %s", moved.Str("key"))
	}
	if moved.Str("reboundFrom") != "selection:abc" {
		t.Fatal("a rebound anchor did not keep where it came from")
	}
	lost := state.Notes[1].Obj("anchor")
	if lost.Get("stale") != true {
		t.Fatal("a stale anchor was not marked")
	}
	if lost.Str("label") != "customer: I get my money back" || len(lost.Get("files").([]any)) != 1 {
		t.Fatal("a stale anchor must keep what it was attached to, not be emptied")
	}

	// A rebind cycle must not hang the projection.
	cyclic := project(append(events[:2:2],
		ev("type", "anchor.rebound", "id", "ev_6", "at", "x", "by", "claude", "oldKey", "selection:abc", "newKey", "story:3", "how", "exact"),
		ev("type", "anchor.rebound", "id", "ev_7", "at", "x", "by", "claude", "oldKey", "story:3", "newKey", "selection:abc", "how", "exact"),
	))
	if len(cyclic.Notes) != 2 {
		t.Fatal("a rebind cycle broke the projection")
	}

	errs, _ := ValidateEvent(NewObj("type", "anchor.rebound", "at", "x", "by", "claude", "oldKey", "a", "how", "quote"), project(nil))
	if !strings.Contains(strings.Join(errs, "\n"), "needs a newKey") {
		t.Fatal("a quote rebind without a target was accepted")
	}
}

func TestMigrateThreadsOnce(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "threads.json"), []byte(`{"map":"/x/review-map.json","threads":[
		{"anchorKey":"story:0","anchor":{"kind":"story","key":"story:0","label":"caller"},"question":"Why partial?","answer":"The guard is missing.","steps":["read x.ts"],"at":"2026-08-05T09:00:00Z"},
		{"anchorKey":"diagram:1","anchor":{"kind":"diagram","key":"diagram:1"},"question":"What changed here?","answer":"The retry edge.","steps":[],"at":"2026-08-05T09:10:00Z"},
		{"anchorKey":"story:0","question":"Half a record","at":"2026-08-05T09:20:00Z"}]}`), 0o644)
	if n, err := MigrateThreads(dir); n != 2 || err != nil {
		t.Fatalf("migration did not convert both complete threads: %d %v", n, err)
	}
	_, _, state, _ := ReadReview(dir)
	if len(state.Notes) != 4 {
		t.Fatalf("expected 4 notes after migration, got %d", len(state.Notes))
	}
	if state.Counts.Unanswered != 0 {
		t.Fatal("migrated questions came back unanswered")
	}
	if state.Notes[0].Str("from") != "threads.json" {
		t.Fatal("migrated notes are not marked as migrated")
	}
	if state.Notes[0].Str("at") != "2026-08-05T09:00:00Z" {
		t.Fatal("migration invented a timestamp")
	}
	if len(state.Notes[1].Get("steps").([]any)) != 1 {
		t.Fatal("migration dropped the answer steps")
	}
	if exists(filepath.Join(dir, "threads.json")) {
		t.Fatal("threads.json was left in place to be migrated again")
	}
	if !exists(filepath.Join(dir, "threads.migrated.json")) {
		t.Fatal("the old answers were deleted instead of kept")
	}

	// Idempotent even if the old file comes back (a stash pop, a restored backup).
	b, _ := os.ReadFile(filepath.Join(dir, "threads.migrated.json"))
	os.WriteFile(filepath.Join(dir, "threads.json"), b, 0o644)
	if n, _ := MigrateThreads(dir); n != 0 {
		t.Fatal("migration ran twice")
	}
	if _, _, s, _ := ReadReview(dir); len(s.Notes) != 4 {
		t.Fatal("a second migration duplicated the notes")
	}
	// Nothing to migrate is not an error.
	if n, err := MigrateThreads(t.TempDir()); n != 0 || err != nil {
		t.Fatal("migrating an empty directory failed")
	}
}

// cli runs `whydiff review <dir> args…` and returns stdout, stderr and the exit code.
func cli(dir string, args ...string) (string, string, int) {
	var out, errb bytes.Buffer
	code := RunReview(append([]string{dir}, args...), &out, &errb)
	return out.String(), errb.String(), code
}

func TestWorkCLI(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, errOut, code := cli(dir, args...)
		if code != 0 {
			t.Fatalf("%v failed: %s", args, errOut)
		}
		return out
	}
	refusesCLI := func(args []string, re, msg string) {
		t.Helper()
		out, errOut, code := cli(dir, args...)
		if code == 0 {
			t.Fatalf("%s — the CLI accepted it", msg)
		}
		if !regexp.MustCompile(re).MatchString(errOut + out) {
			t.Fatalf("%s — wrong refusal: %s", msg, errOut)
		}
	}

	if !strings.Contains(run("--next"), "nothing to work") {
		t.Fatal("an empty journal did not say there is nothing to work")
	}
	iid := NewID("n", nil)
	appendOK(t, dir,
		note("instruction", anchor(), "Make refunds settle.", "noteId", iid, "by", "reviewer"),
		note("report", anchor(), "I would guard the unshipped path.", "by", "claude", "plan", NewObj("spec", "Settle refunds.", "acceptance", testAcc("test_settles")), "replyTo", iid),
		taskOpened("t_cli", anchor(), "threadKey", "story:3", "from", iid, "acceptance", testAcc("test_settles")),
		// A proposed task is not work anyone agreed to; --next must not offer it.
		taskOpened("t_prop", anchor(), "origin", "proposal", "finding", "story:3", "spec", "Rewrite settlement.", "acceptance", storyAcc(), "state", "proposed"),
	)
	next := run("--next")
	if !strings.Contains(next, "t_cli") || strings.Contains(next, "t_prop") {
		t.Fatalf("--next offered the wrong task:\n%s", next)
	}
	if !regexp.MustCompile(`proof\s+test: test_settles`).MatchString(next) {
		t.Fatal("--next did not state the criterion")
	}
	// The discussion behind the spec comes with it: that is the point of the journal.
	if !strings.Contains(next, "[reviewer instruction] Make refunds settle.") {
		t.Fatalf("--next dropped the discussion:\n%s", next)
	}

	if !strings.Contains(run("--start", "t_cli"), "in progress") {
		t.Fatal("--start did not report the transition")
	}
	if !strings.Contains(run("--thread", "t_cli"), "t_cli (in_progress)") {
		t.Fatal("--thread did not show the claimed state")
	}
	refusesCLI([]string{"--start", "t_nope"}, `unknown taskId`, "starting a task that does not exist")
	refusesCLI([]string{"--resolve", "t_cli"}, `missing patch`, "resolving with no patch")
	if !strings.Contains(run("--resolve", "t_cli", "--patch", ".whydiff/tasks/t_cli.patch", "--files", "api/refunds.py"), "patch") {
		t.Fatal("--resolve said nothing")
	}
	// Verification is earned: the CLI cannot record it without evidence.
	refusesCLI([]string{"--verify", "t_cli"}, `without evidence is an assertion`, "verifying with no evidence")
	if !strings.Contains(run("--verify", "t_cli", "--evidence", "pytest -k test_settles → 1 passed"), "verified") {
		t.Fatal("--verify said nothing")
	}
	refusesCLI([]string{"--decline", "t_cli"}, `declining needs a reason`, "declining with no reason")

	_, _, state, _ := ReadReview(dir)
	tk := state.Task("t_cli")
	if tk.Str("state") != "verified" || get(tk.Get("resolution"), "patch") == Undefined || !truthy(tk.Get("evidence")) {
		t.Fatalf("the CLI did not record the work: %s", Stringify(tk, 0))
	}
	if get(get(tk.Get("resolution"), "files"), "0") != "api/refunds.py" {
		t.Fatal("the resolved files were dropped")
	}

	// A note from a work session lands on the task's own thread.
	run("--report", "t_prop", "--text", "blocked: which currency does settlement use?")
	_, _, state, _ = ReadReview(dir)
	var noted *Obj
	for _, n := range state.Notes {
		if n.Str("kind") == "report" && strings.Contains(n.Str("text"), "blocked") {
			noted = n
		}
	}
	if noted == nil || noted.Str("taskId") != "t_prop" || noted.Str("by") != "claude" {
		t.Fatalf("the report note was not tied to its task: %v", noted)
	}
	if !strings.Contains(run("--next"), "nothing to work") {
		t.Fatal("--next offered a task after everything agreed was done")
	}
}

func TestLogIsTheSource(t *testing.T) {
	dir := t.TempDir()
	appendOK(t, dir, note("question", anchor(), "q"))
	os.WriteFile(filepath.Join(dir, ReviewState), []byte(`{"counts":{"notes":999}}`), 0o644)
	if _, _, s, _ := ReadReview(dir); s.Counts.Notes != 1 {
		t.Fatal("a corrupted projection was trusted over the log")
	}
	if ev, _, _ := ReadLog(dir); len(ev) != 1 {
		t.Fatal("the log lost an event")
	}
}

// Two writers appending at once never interleave inside a line: each batch is one
// O_APPEND write, so every line of the log still parses.
func TestConcurrentAppendsKeepLinesWhole(t *testing.T) {
	dir := t.TempDir()
	appendOK(t, dir, note("question", anchor(), "seed"))
	done := make(chan error)
	for w := 0; w < 8; w++ {
		go func(w int) {
			for i := 0; i < 20; i++ {
				big := strings.Repeat("x", 3000+w*100+i) // larger than a pipe buffer page
				if _, _, err := AppendEvents(dir, []*Obj{note("note", anchor(), big)}, AppendOptions{}); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}(w)
	}
	for w := 0; w < 8; w++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	events, skipped, err := ReadLog(dir)
	if err != nil || skipped != 0 {
		t.Fatalf("a concurrent append tore a line: %d skipped (%v)", skipped, err)
	}
	if len(events) != 1+8*20 {
		t.Fatalf("lost appends: %d events", len(events))
	}
}
