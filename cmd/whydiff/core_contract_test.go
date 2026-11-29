package main

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Contract tests ported from tests/merge.mjs, tests/shards.mjs, tests/timing.mjs and the merge
// half of tests/manifest-status.mjs. They replay the same scenarios as the golden test but
// assert the invariants each Node test stated, so a re-captured golden cannot hide a broken
// behaviour.

func coreRunsOf(t *testing.T, name string) ([]coreStep, []*coreOut) {
	t.Helper()
	steps := coreScenarios(t)[name]
	var runs []coreStep
	for _, s := range steps {
		if s.Run != "" {
			runs = append(runs, s)
		}
	}
	return runs, replayCore(t, steps)
}

func coreFile(t *testing.T, o *coreOut, name string, v any) bool {
	t.Helper()
	s := o.Files[name]
	if s == nil {
		return false
	}
	if err := json.Unmarshal([]byte(*s), v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return true
}

type coreMapFile struct {
	Service, Role, Why, Status, From string
	Add, Del                         *float64
	IsNew                            *bool
	EmbedFull                        bool
	FragAnchor                       *string
	Frag, Preview                    [][]string
}

type coreMap struct {
	Meta struct {
		Project, GeneratedAt string
		Stats                map[string]float64
	}
	Groups []struct {
		ID, Why string
		Files   []string
	}
	Files    map[string]map[string]json.RawMessage
	Edges    [][]string
	Manifest [][]any
	Ops      struct {
		Note       string
		Migrations []string
		Deploy     []string
	}
	Storyboard *struct {
		Cards []struct {
			ID    string
			Files []string
		}
		Arrows []struct{ From, To string }
	}
}

func (m coreMap) file(t *testing.T, p string) *coreMapFile {
	raw, ok := m.Files[p]
	if !ok {
		return nil
	}
	b, _ := json.Marshal(raw)
	var f coreMapFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	_, f2 := raw["fragAnchor"]
	if f2 {
		s := "present"
		f.FragAnchor = &s
	}
	return &f
}

func TestMergeContract(t *testing.T) {
	_, outs := coreRunsOf(t, "merge")
	if outs[0].Code != 0 {
		t.Fatalf("merge exited %d:\n%s", outs[0].Code, outs[0].Stderr)
	}
	var rm coreMap
	if !coreFile(t, outs[0], ".whydiff/review-map.json", &rm) {
		t.Fatal("merge wrote no map")
	}
	for p := range rm.Files {
		if strings.HasPrefix(p, ".whydiff/") {
			t.Errorf(".whydiff/ artifact leaked into files: %s", p)
		}
	}
	for _, r := range rm.Manifest {
		if strings.HasPrefix(r[0].(string), ".whydiff/") {
			t.Errorf(".whydiff/ artifact leaked into the manifest: %v", r[0])
		}
	}
	kept := rm.file(t, "kept.txt")
	if kept == nil || *kept.Add != 1 || *kept.Del != 0 {
		t.Errorf("line counts must come from git, got %+v", kept)
	}
	if kept.IsNew != nil {
		t.Error("a tracked file must not be marked isNew")
	}
	if f := rm.file(t, "fresh.txt"); f == nil || f.IsNew == nil || !*f.IsNew {
		t.Error("an untracked file must be marked isNew even when the shard said otherwise")
	}
	if rm.file(t, "gone.txt") != nil {
		t.Error("a described file absent from the diff must be dropped")
	}
	for _, e := range rm.Edges {
		if rm.Files[e[0]] == nil || rm.Files[e[1]] == nil {
			t.Errorf("edge to a dropped file survived: %v", e)
		}
	}
	owners := 0
	var g1Why string
	for _, g := range rm.Groups {
		for _, p := range g.Files {
			if p == "kept.txt" {
				owners++
			}
		}
		if g.ID == "g1" {
			g1Why = g.Why
		}
		if g.ID == "unused" {
			t.Error("a group with no files must be dropped")
		}
	}
	if owners != 1 {
		t.Errorf("kept.txt must belong to exactly one group, got %d", owners)
	}
	if g1Why != "authored once, by the orchestrator" {
		t.Errorf("group metadata must come from narrative.json, got %q", g1Why)
	}
	hasLine := func(frag [][]string, cls, text string) bool {
		for _, l := range frag {
			if (cls == "" || l[0] == cls) && strings.Contains(l[1], text) {
				return true
			}
		}
		return false
	}
	if !hasLine(kept.Frag, "add", "three") || len(kept.Preview) < 1 || len(kept.Preview) > 2 {
		t.Errorf("kept.txt fragment/preview must come from the patch, got %v / %v", kept.Frag, kept.Preview)
	}
	for _, l := range kept.Frag {
		if l[0] != "add" && l[0] != "del" && l[0] != "ctx" {
			t.Errorf("bad fragment class %q", l[0])
		}
	}
	nd := rm.file(t, "nobody-described.txt")
	if hasLine(nd.Frag, "", "INVENTED LINE") || !hasLine(nd.Frag, "", "x") {
		t.Errorf("a model-supplied fragment must be replaced by the file's real lines, got %v", nd.Frag)
	}
	cf := rm.file(t, "code.php")
	if !hasLine(cf.Frag, "", "interestingOne") {
		t.Errorf("fragAnchor was ignored, got %v", cf.Frag)
	}
	if cf.FragAnchor != nil {
		t.Error("fragAnchor must not survive into the map")
	}
	if rm.file(t, "generated.json").Frag != nil {
		t.Error("a file listed in narrative.skip must get no fragment")
	}
	unclassified := false
	for _, g := range rm.Groups {
		if g.ID == "unclassified" && len(g.Files) == 1 && g.Files[0] == "orphan.txt" {
			unclassified = true
		}
	}
	if rm.file(t, "orphan.txt") == nil || !unclassified {
		t.Error("a diff file no pass described must reach the map, in the unclassified group")
	}
	if !kept.EmbedFull {
		t.Error("embedFull from narrative.json was not applied")
	}
	if rm.Meta.Stats["filesChanged"] != 3 || rm.Meta.Stats["filesNew"] != 4 {
		t.Errorf("stats must come from git, got %v", rm.Meta.Stats)
	}
	if rm.Ops.Note != "from a from b" {
		t.Errorf("shard ops must concatenate, got %q", rm.Ops.Note)
	}
	if len(rm.Manifest) != len(rm.Files) {
		t.Error("manifest and files must cover the same set")
	}
	for _, r := range rm.Manifest {
		found := false
		for _, g := range rm.Groups {
			found = found || g.ID == r[3]
		}
		if !found {
			t.Errorf("manifest row names no real group: %v", r)
		}
	}

	// A map that cannot validate must not be written.
	if outs[3].Code == 0 || outs[3].Files[".whydiff/review-map.json"] != nil {
		t.Error("merge must exit non-zero and write nothing when the map would not validate")
	}
	// Group metadata nobody supplied: refuse, and say where it belongs.
	if e := outs[4].Stderr; outs[4].Code == 0 || !strings.Contains(e, "g1") || !strings.Contains(e, "narrative.json") || !regexp.MustCompile(`\bname\b`).MatchString(e) {
		t.Errorf("the refusal must name the group, the missing field and narrative.json, got:\n%s", e)
	}
	// ops lists are strings; an agent's { name, note } objects are flattened.
	var m2 coreMap
	if outs[5].Code != 0 || !coreFile(t, outs[5], ".whydiff/review-map.json", &m2) {
		t.Fatalf("object-form ops entries must be flattened, not refused:\n%s", outs[5].Stderr)
	}
	if strings.Join(m2.Ops.Migrations, "|") != "0806_add_flag — adds a nullable column|plain string" || strings.Join(m2.Ops.Deploy, "|") != "run migrate" {
		t.Errorf("ops must be strings, got %q / %q", m2.Ops.Migrations, m2.Ops.Deploy)
	}
	// Storyboard: repaired where it can be, refused where it cannot.
	var m3 coreMap
	if outs[6].Code != 0 || !coreFile(t, outs[6], ".whydiff/review-map.json", &m3) || m3.Storyboard == nil {
		t.Fatalf("a repairable storyboard must be accepted:\n%s", outs[6].Stderr)
	}
	sb := m3.Storyboard
	if len(sb.Cards) != 2 || strings.Join(sb.Cards[1].Files, ",") != "kept.txt" || sb.Cards[1].ID != "1" || len(sb.Arrows) != 1 || sb.Arrows[0].To != "1" {
		t.Errorf("card files outside the diff and arrows to no card must be dropped, ids made strings; got %+v", sb)
	}
	if e := outs[6].Stderr; !strings.Contains(e, "not-in-diff.txt") || !strings.Contains(e, "to nowhere") {
		t.Errorf("the repairs must be reported as warnings, got:\n%s", e)
	}
	if outs[7].Code == 0 || !strings.Contains(outs[7].Stderr, "no card is added, changed or removed") {
		t.Errorf("a storyboard that shows no change must be refused, got:\n%s", outs[7].Stderr)
	}
	if outs[8].Code == 0 || !strings.Contains(outs[8].Stderr, `kind: "robot" is not one of`) {
		t.Errorf("an unknown card kind must be refused by the schema, got:\n%s", outs[8].Stderr)
	}
}

// merge fills meta.generatedAt with today's local date when the orchestrator left it out.
func TestMergeFillsGeneratedAt(t *testing.T) {
	steps := append([]coreStep(nil), coreScenarios(t)["mergeStatus"]...)
	for i, s := range steps {
		if s.Write == ".whydiff/narrative.json" {
			n := `{"meta":{"lang":"en"},"intent":"i","story":[],"groups":[{"id":"g","name":"G","role":"read","why":"w"}]}`
			steps[i].B64 = base64.StdEncoding.EncodeToString([]byte(n))
		}
	}
	outs := replayCore(t, steps)
	var rm coreMap
	if !coreFile(t, outs[0], ".whydiff/review-map.json", &rm) {
		t.Fatalf("merge failed:\n%s", outs[0].Stderr)
	}
	if want := time.Now().Format("2006-01-02"); rm.Meta.GeneratedAt != want {
		t.Errorf("generatedAt = %q, want today %q", rm.Meta.GeneratedAt, want)
	}
	if rm.Meta.Project != "<REPONAME>" {
		t.Errorf("project must default to the repo's base name, got %q", rm.Meta.Project)
	}
}

// The map's files carry git's status and the old path of a rename.
func TestMergeCarriesGitStatus(t *testing.T) {
	_, outs := coreRunsOf(t, "mergeStatus")
	var rm coreMap
	if !coreFile(t, outs[0], ".whydiff/review-map.json", &rm) {
		t.Fatalf("merge failed:\n%s", outs[0].Stderr)
	}
	want := map[string][2]string{"src/edit.ts": {"modified"}, "src/added.ts": {"added"}, "src/gone.ts": {"deleted"}, "src/new/name.ts": {"renamed", "src/old/name.ts"}, "untracked.md": {"added"}}
	for p, w := range want {
		f := rm.file(t, p)
		if f == nil || f.Status != w[0] || f.From != w[1] {
			t.Errorf("map: %s = %+v, want status %s from %q", p, f, w[0], w[1])
		}
	}
	if f := rm.file(t, "src/new/name.ts"); f == nil || len(f.Frag) == 0 {
		t.Error("a renamed file still gets its code fragment from the patch")
	}
}

type coreShardPlan struct {
	Files, SubstantiveFiles, TotalBytes, EstSlowestSeconds float64
	Shards                                                 []struct {
		ID         *string
		Files      []string
		EstSeconds float64
	}
}

func TestShardsContract(t *testing.T) {
	_, outs := coreRunsOf(t, "shards")
	plans := make([]coreShardPlan, len(outs))
	for i, o := range outs {
		if o.Code != 0 || !coreFile(t, o, ".whydiff/plan.json", &plans[i]) {
			t.Fatalf("shards run %d failed:\n%s", i+1, o.Stderr)
		}
	}
	plan := plans[0]
	if len(plan.Shards) < 2 {
		t.Errorf("a 42-file diff at a 120s budget should shard, got %d", len(plan.Shards))
	}
	if plan.SubstantiveFiles != 41 {
		t.Errorf("a 50k-line blob must not count as substantive: want 41, got %v", plan.SubstantiveFiles)
	}
	seen := map[string]int{}
	lo, hi := math.Inf(1), 0.0
	for _, s := range plan.Shards {
		for _, f := range s.Files {
			seen[f]++
		}
		lo, hi = math.Min(lo, s.EstSeconds), math.Max(hi, s.EstSeconds)
	}
	if float64(len(seen)) != plan.Files {
		t.Errorf("shards must cover every file: %d of %v", len(seen), plan.Files)
	}
	for f, n := range seen {
		if n != 1 {
			t.Errorf("%s appears in %d shards, want exactly one", f, n)
		}
	}
	if hi/lo > 1.35 {
		t.Errorf("shards must be balanced, spread %.2fx", hi/lo)
	}
	if plan.EstSlowestSeconds > 120 {
		t.Errorf("slowest shard must fit the budget, got %vs", plan.EstSlowestSeconds)
	}
	if skipped := plans[1]; skipped.SubstantiveFiles != plan.SubstantiveFiles-1 || skipped.TotalBytes >= plan.TotalBytes {
		t.Errorf("--skip must drop a file from the substantive count and lower the estimate: %v/%v vs %v/%v", skipped.SubstantiveFiles, skipped.TotalBytes, plan.SubstantiveFiles, plan.TotalBytes)
	}
	if tight := plans[2]; len(tight.Shards) != 2 || tight.EstSlowestSeconds <= 5 || !strings.Contains(outs[2].Stderr, "do not fit") {
		t.Errorf("--max-shards must cap the split and an impossible budget be reported, got %d shards, %vs, stderr %q", len(tight.Shards), tight.EstSlowestSeconds, outs[2].Stderr)
	}
	if roomy := plans[3]; len(roomy.Shards) != 1 {
		t.Errorf("a generous budget needs no sharding, got %d", len(roomy.Shards))
	}
}

func TestTimingContract(t *testing.T) {
	_, outs := coreRunsOf(t, "timing")
	row := func(md, phase string) string {
		for _, l := range strings.Split(md, "\n") {
			if strings.HasPrefix(l, "| "+phase+" |") {
				return l
			}
		}
		return ""
	}
	md := *outs[0].Files[".whydiff/timing-report.md"]
	// With review_done: the 22s review is its own phase, validation is only the script.
	if r := row(md, "Main model: review the merged map"); !strings.Contains(r, "| 22.0s |") {
		t.Errorf("review phase should be 22.0s: %q", r)
	}
	if r := row(md, "Validation + fixes"); !strings.Contains(r, "| 0.5s |") {
		t.Errorf("validation should be 0.5s once review is split out: %q", r)
	}
	if strings.Contains(md, "Unattributed") {
		t.Error("nothing should be unattributed when every boundary was logged")
	}
	// No validate after the review: the assemble span starts from the review.
	md2 := *outs[1].Files[".whydiff/timing-report.md"]
	if r := row(md2, "Main model: review the merged map"); !strings.Contains(r, "| 22.0s |") {
		t.Errorf("review phase without a validate step: %q", r)
	}
	if r := row(md2, "Assemble HTML"); !strings.Contains(r, "| 2.0s |") {
		t.Errorf("assemble should start at review_done: %q", r)
	}
	if strings.Contains(md2, "Unattributed") {
		t.Error("no gap when validation was skipped")
	}
}
