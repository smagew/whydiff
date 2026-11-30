package review

// Contract test for rebinding a journal onto a regenerated map (RunRebind, PlanRebinds),
// ported from tests/rebind.mjs.
//
// The property under test: nothing is dropped. A place that moved is rebound, a place
// that is gone is kept and labelled stale, and a stale place whose text came back is
// revived — and running it twice changes nothing.

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const mapV1JSON = `{
  "meta": {"project":"p","ref":"working tree","generatedAt":"2026-08-06T10:00:00Z"},
  "intent": "Refunds settle on agreement.",
  "story": [
    {"label":"Goal","text":"The API accepts a refund for an agreed order."},
    {"link":"so that"},
    {"label":"Step 1","text":"Settlement runs from the fulfilment path only."}
  ],
  "groups": [], "files": {}, "edges": [], "manifest": [],
  "standards": [
    {"severity":"warn","finding":"The 60-second window is a literal inside the middleware."},
    {"severity":"ok","finding":"Naming matches the project."}
  ],
  "tests": {"gaps": ["nothing covers an unshipped order","no test for the burst window"]},
  "userStories": {"stories": [
    {"actor":"customer","story":"I get my money back after my refund is agreed","status":"broken","why":"settlement is skipped"},
    {"actor":"operator","story":"I see why a refund failed","status":"delivered","why":"logged"}
  ]},
  "diagrams": [{"kind":"flow-diff","title":"Refund settlement","mermaid":"graph TD"}]
}`

func mustParse(t *testing.T, s string) *Obj {
	t.Helper()
	v, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*Obj)
}

func TestAnchorOffersMatchTheViewer(t *testing.T) {
	var keys []string
	for _, o := range anchorOffers(mustParse(t, mapV1JSON)) {
		keys = append(keys, o.Str("key"))
	}
	if strings.Join(keys, ",") != "story:0,story:1,finding:0,gap:0,gap:1,diagram:0,block:0,block:1" {
		t.Fatalf("the map does not offer the keys the viewer stamps: %v", keys)
	}
	// A delivered story is not a finding but is still a place to attach a remark to.
	if keys[1] != "story:1" {
		t.Fatal("a delivered story cannot be remarked on")
	}
}

func TestMovedGoneUntouched(t *testing.T) {
	dir := t.TempDir()
	A := func(key, kind, label string, kv ...any) *Obj {
		return NewObj(append([]any{"kind", kind, "key", key, "label", label}, kv...)...)
	}
	story := func() *Obj { return A("story:0", "story", "customer: I get my money back after my refund is agreed") }
	appendOK(t, dir,
		// On the broken story, which will move to another index.
		note("question", story(), "why?", "noteId", "n_q1"),
		note("answer", story(), "because", "by", "claude", "replyTo", "n_q1"),
		// On a gap that gets fixed and disappears from the map.
		taskOpened("t_gap", A("gap:1", "gap", "no test for the burst window"), "threadKey", "gap:1", "spec", "cover the burst window", "acceptance", testAcc("test_burst")),
		// On a finding that stays exactly where it is.
		note("question", A("finding:0", "finding", "The 60-second window is a literal inside the middleware."), "is it?"),
		// A quoted phrase from the intent, and one from a sentence that will be dropped.
		note("question", A("sel:refunds-settle", "selection", "Refunds settle on agreement", "quote", "Refunds settle on agreement"), "q"),
		note("question", A("sel:gone-phrase", "selection", "Settlement runs from the fulfilment path only", "quote", "Settlement runs from the fulfilment path only"), "q"),
		// A Logic block that will be reworded but keeps its meaning-bearing sentence.
		note("question", A("block:1", "block", "Step 1", "context", "Step 1 Settlement runs from the fulfilment path only."), "q"),
		// Kinds a script must not guess about.
		note("question", A("blocks:0+1", "blocks", "two blocks"), "q"),
	)

	// The regenerated map: the story moved to index 1, its second gap is fixed, the
	// Logic step and one quoted sentence are gone, the finding is untouched.
	mapV2 := mustParse(t, mapV1JSON)
	mapV2.Set("meta", NewObj("project", "p", "ref", "working tree", "generatedAt", "2026-08-07T10:00:00Z"))
	mapV2.Set("story", mustParse(t, `{"s":[{"label":"Goal","text":"The API accepts a refund for an agreed order."},{"label":"Step 1","text":"Settlement now runs from both paths."}]}`).Get("s"))
	mapV2.Set("tests", NewObj("gaps", []any{"nothing covers an unshipped order"}))
	mapV2.Set("userStories", mustParse(t, `{"stories":[
		{"actor":"operator","story":"I see why a refund failed","status":"delivered","why":"logged"},
		{"actor":"customer","story":"I get my money back after my refund is agreed","status":"partial","why":"still slow"}]}`))

	_, _, state, _ := ReadReview(dir)
	plan, err := PlanRebinds(mapV2, state, "m_two")
	if err != nil {
		t.Fatal(err)
	}
	by := func(k string) *Obj {
		for _, e := range plan.Events {
			if e.Str("oldKey") == k {
				return e
			}
		}
		return nil
	}
	if e := by("story:0"); e == nil || e.Str("newKey") != "story:1" || e.Str("how") != "quote" {
		t.Fatalf("the moved story was not rebound: %s", Stringify(plan.Events, 0))
	}
	if e := by("gap:1"); e == nil || e.Str("how") != "stale" {
		t.Fatal("a gap that disappeared was not marked stale")
	}
	if by("finding:0") != nil {
		t.Fatal("an untouched finding was rebound anyway")
	}
	if by("sel:refunds-settle") != nil {
		t.Fatal("a quote that still reads was disturbed")
	}
	if e := by("sel:gone-phrase"); e == nil || e.Str("how") != "stale" {
		t.Fatal("a quote that is gone was not marked stale")
	}
	if e := by("block:1"); e == nil || e.Str("how") != "stale" {
		t.Fatal("a reworded Logic block was not marked stale")
	}
	if by("blocks:0+1") != nil {
		t.Fatal("a multi-block anchor was guessed about")
	}
	if plan.Summary.Skipped != 1 {
		t.Fatalf("unrebindable kinds were not counted: %+v", plan.Summary)
	}
	for _, e := range plan.Events {
		if e.Str("mapId") != "m_two" {
			t.Fatal("rebinds do not say which map they were decided against")
		}
	}

	// Applying it: the thread follows its story, the stale ones keep their text.
	appendOK(t, dir, plan.Events...)
	_, _, state, _ = ReadReview(dir)
	var moved *Obj
	for _, n := range state.Notes {
		if n.Str("noteId") == "n_q1" {
			moved = n.Obj("anchor")
		}
	}
	if moved.Str("key") != "story:1" || moved.Str("reboundFrom") != "story:0" {
		t.Fatalf("the note did not follow its story: %s", Stringify(moved, 0))
	}
	staleTask := state.Task("t_gap")
	if staleTask.Obj("anchor").Get("stale") != true {
		t.Fatal("the task on a vanished gap is not marked stale")
	}
	if staleTask.Obj("anchor").Str("label") != "no test for the burst window" {
		t.Fatal("a stale anchor lost the text it was attached to")
	}
	if staleTask.Str("state") != "open" {
		t.Fatal("a stale anchor silently changed the task state")
	}
	for _, n := range state.Notes {
		if n.Str("text") == "" {
			t.Fatal("rebinding dropped a note")
		}
	}

	// Idempotent: the same map again decides nothing new.
	if p, _ := PlanRebinds(mapV2, state, "m_two"); len(p.Events) != 0 {
		t.Fatal("rebinding twice against the same map emitted events again")
	}

	// And a place that comes back is revived rather than staying dead.
	revive, _ := PlanRebinds(mustParse(t, mapV1JSON), state, "m_one")
	var back []string
	for _, e := range revive.Events {
		if e.Str("how") == "quote" {
			back = append(back, e.Str("oldKey"))
		}
	}
	sort.Strings(back)
	joined := strings.Join(back, ",")
	if !strings.Contains(joined, "gap:1") || !strings.Contains(joined, "sel:gone-phrase") || !strings.Contains(joined, "block:1") {
		t.Fatalf("places that came back were not revived: %s", Stringify(revive.Events, 0))
	}
	appendOK(t, dir, revive.Events...)
	_, _, state, _ = ReadReview(dir)
	if truthy(state.Task("t_gap").Obj("anchor").Get("stale")) {
		t.Fatal("a revived anchor is still marked stale")
	}
}

func TestRebindCLI(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := RunRebind(args, &out, &errb); code != 0 {
			t.Fatalf("rebind %v: exit %d %s", args, code, errb.String())
		}
		return out.String()
	}
	// No journal: the pipeline calls this unconditionally, so it must be a no-op.
	if quiet := run("--dir", dir); !strings.Contains(quiet, "nothing to rebind") {
		t.Fatalf("an empty directory was not a no-op: %s", quiet)
	}
	if exists(filepath.Join(dir, ReviewLog)) {
		t.Fatal("the no-op created a journal")
	}

	os.WriteFile(filepath.Join(dir, "review-map.json"), []byte(mapV1JSON), 0o644)
	appendOK(t, dir, note("question", NewObj("kind", "gap", "key", "gap:9", "label", "a gap that no longer exists"), "q"))
	dry := run("--dir", dir, "--dry")
	if !strings.Contains(dry, "now stale") || !strings.Contains(dry, "nothing written") {
		t.Fatalf("--dry did not report a plan: %s", dry)
	}
	if _, _, s, _ := ReadReview(dir); len(s.Rebinds) != 0 {
		t.Fatal("--dry wrote to the journal")
	}

	out := run("--dir", dir)
	if !regexp.MustCompile(`stale\s+gap:9`).MatchString(out) {
		t.Fatalf("the CLI did not name what went stale: %s", out)
	}
	_, _, state, _ := ReadReview(dir)
	if len(state.Rebinds) != 1 {
		t.Fatal("the CLI wrote no rebind")
	}
	// The journal also records which observation it was rebound against.
	if len(state.Maps) != 1 || !regexp.MustCompile(`^m_[0-9a-f]{6}$`).MatchString(state.Maps[0].Str("mapId")) {
		t.Fatalf("the map was not recorded: %s", Stringify(state.Maps, 0))
	}
	if twice := run("--dir", dir); !strings.Contains(twice, "already matches this map") {
		t.Fatalf("a second run was not a no-op: %s", twice)
	}
	if _, _, s, _ := ReadReview(dir); len(s.Maps) != 1 {
		t.Fatal("the same map was recorded twice")
	}
}
