package main

// Merges the analysis passes' output files into review-map.json.
//
//   whydiff merge --repo <path> [--ref <rev-or-range>] [--out <file.json>]
//
// Every agent writes its own JSON into <repo>/.whydiff/ (see agents/*.md), so the
// orchestrator never retypes an agent's answer — that retyping used to cost more
// than the whole merge. This command reads those files, re-collects the manifest
// from git (authoritative: files can appear while the run is in flight), reconciles
// the two, and writes the map.
//
// Inputs in <repo>/.whydiff/ — all optional except narrative.json and one classifier:
//   narrative.json         orchestrator-authored: meta, intent, story, ops?, embedFull?
//   classifier*.json       one file per classifier pass (sharded runs: several)
//   diagrammer.json        { diagrams }
//   illustrator.json       { storyboard }
//   standards.json         { standards, blastRadius }
//   tests.json             { tests }
//   stories.json           { userStories }
//
// Exits non-zero when the result would not validate, listing what is wrong.
//
// The inputs are model output, so this works on JSON values with JS semantics (core.Prop,
// core.Truthy, …) rather than typed structs: a field of an unexpected type must be handled
// the way the Node merge handled it, not rejected by a decoder.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

func init() {
	commands["merge"] = command{run: runMerge, help: "merge the analysis passes' outputs into review-map.json"}
}

// mergeExit unwinds runMerge with an exit code once the message is printed (die()).
type mergeExit int

var (
	classifierFile = regexp.MustCompile(`^classifier[^\n\r\x{2028}\x{2029}]*\.json$`)
	namelessErr    = regexp.MustCompile(`^\$\.groups\[[0-9]+\]: missing required "(name|role|why)"$`)
)

func runMerge(args []string) (code int) {
	defer func() {
		if r := recover(); r != nil {
			if c, ok := r.(mergeExit); ok {
				code = int(c)
				return
			}
			panic(r)
		}
	}()
	repo := core.Resolve(core.OptOr(args, "--repo", "."))
	ref := core.OptOr(args, "--ref", "")
	dir := filepath.Join(repo, core.Workdir)
	out := core.OptOr(args, "--out", filepath.Join(dir, "review-map.json"))

	die := func(msg string) { core.Warn(msg); panic(mergeExit(1)) }
	read := func(name string) any {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil {
			return core.Undefined // null in JS; both are nullish and falsy
		}
		v, err := core.ReadJSONFile(p)
		if err != nil {
			die(fmt.Sprintf("- %s: JSON parse error: %s", name, err.Error()))
		}
		return v
	}
	P := core.Prop

	// ── inputs ────────────────────────────────────────────────────────────────
	narrative := read("narrative.json")
	if !core.Truthy(narrative) {
		die(fmt.Sprintf("- missing %s/narrative.json (meta, intent, story — written by the orchestrator)", core.Workdir))
	}

	var shardNames []string
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if classifierFile.MatchString(e.Name()) {
				shardNames = append(shardNames, e.Name())
			}
		}
	}
	core.SortUTF16(shardNames)
	if len(shardNames) == 0 {
		die(fmt.Sprintf("- no %s/classifier*.json found (the classifier pass writes its own output)", core.Workdir))
	}
	type shard struct {
		name string
		data any
	}
	shards := make([]shard, len(shardNames))
	for i, n := range shardNames {
		shards[i] = shard{n, read(n)}
	}

	diagrams := core.Or(P(read("diagrammer.json"), "diagrams"), []any{})
	standards := core.Or(P(read("standards.json"), "standards"), []any{})
	blastRadius := core.Or(P(read("standards.json"), "blastRadius"), []any{})
	tests := core.Or(P(read("tests.json"), "tests"), nil)
	userStories := core.Or(P(read("stories.json"), "userStories"), nil)
	storyboardIn := core.Or(P(read("illustrator.json"), "storyboard"), nil)
	// Which optional passes actually ran — by whether their file exists, so a pass that
	// ran and found nothing still counts as generated (and shows its empty result, not
	// a Generate button). Lets the viewer offer to generate the rest on demand.
	generated := []any{}
	for _, s := range [][2]string{{"standards", "standards.json"}, {"tests", "tests.json"}, {"stories", "stories.json"}} {
		if v := read(s[1]); !core.Nullish(v) {
			generated = append(generated, s[0])
		}
	}

	S := map[string]any{
		"unclassifiedGroup": "Not described by any pass",
		"unclassified":      "No analysis pass described this file.",
	}
	for _, e := range core.Entries(core.Or(P(narrative, "strings"), ojson.New())) {
		S[e.K] = e.V
	}

	// ── the manifest is the authority ─────────────────────────────────────────
	man, err := core.CollectManifest(repo, ref)
	if err != nil {
		die(err.Error())
	}
	rows := man.Rows
	real := map[string]core.Row{}
	for _, r := range rows {
		real[r.Path] = r
	}

	// ── files: union of the shards, deterministic fields from git ────────────
	files := ojson.New()
	fileObj := map[string]*ojson.Object{} // the live objects; written into files at the end
	from := map[string]string{}
	var dupes []string
	for _, s := range shards {
		for _, e := range core.Entries(core.Or(P(s.data, "files"), ojson.New())) {
			if _, ok := fileObj[e.K]; ok {
				dupes = append(dupes, fmt.Sprintf("%s (also in %s)", e.K, from[e.K]))
			}
			f := core.Spread(e.V)
			core.SetProp(f, "__from", s.name)
			if !files.Has(e.K) {
				files.Set(e.K, true) // claims the key's position; the value is set at the end
			}
			fileObj[e.K] = f
			from[e.K] = s.name
		}
	}
	fileKeys := func() []string { return files.Keys() }
	if len(dupes) > 0 {
		core.Warn(fmt.Sprintf("warning: %d file(s) described by more than one shard, last wins:\n  - %s", len(dupes), strings.Join(dupes, "\n  - ")))
	}

	setGitFields := func(f *ojson.Object, row core.Row) {
		core.SetProp(f, "add", row.Add)
		core.SetProp(f, "del", row.Del)
		if row.IsNew {
			core.SetProp(f, "isNew", true)
		} else {
			f.Delete("isNew")
		}
		// What git says happened to the file — the viewer's A/M/D/R mark. Never the model's.
		core.SetProp(f, "status", statusOf(row))
		if row.From != "" {
			core.SetProp(f, "from", row.From)
		} else {
			f.Delete("from")
		}
	}
	// Drop what git no longer reports; take add/del/isNew from git, never from the model.
	var dropped []string
	for _, path := range fileKeys() {
		row, ok := real[path]
		if !ok {
			dropped = append(dropped, path)
			files.Delete(path)
			delete(fileObj, path)
			continue
		}
		setGitFields(fileObj[path], row)
	}
	if len(dropped) > 0 {
		core.Warn(fmt.Sprintf("warning: %d described file(s) are not in the diff, dropped:\n  - %s", len(dropped), strings.Join(dropped, "\n  - ")))
	}
	hasFile := func(p any) bool { _, ok := fileObj[core.PropKey(p)]; return ok }

	// ── groups: metadata from the orchestrator, membership from the shards ────
	// Seeding from narrative.json keeps name/role/why authored once instead of once
	// per shard, and keeps shards from describing the same group three different ways.
	type group struct {
		obj   *ojson.Object
		files []any
	}
	var groups []*group
	byID := map[string]*group{}
	addGroup := func(g any) {
		cp := &group{obj: core.Spread(g), files: core.ArrayCopy(P(g, "files"))}
		core.SetProp(cp.obj, "files", []any{}) // keeps the key's position; filled at the end
		byID[core.ValueKey(P(g, "id"))] = cp
		groups = append(groups, cp)
	}
	for _, g := range core.Iter(core.Or(P(narrative, "groups"), []any{})) {
		addGroup(g)
	}
	groupMeta := []string{"name", "role", "tag", "why", "collapsed"}
	for _, s := range shards {
		for _, g := range core.Iter(core.Or(P(s.data, "groups"), []any{})) {
			seen, ok := byID[idKeyOf(P(g, "id"))]
			if !ok {
				addGroup(g)
				continue
			}
			for _, p := range core.Iter(core.Or(P(g, "files"), []any{})) {
				if !includes(seen.files, p) {
					seen.files = append(seen.files, p)
				}
			}
			// The orchestrator's metadata wins; a shard only fills what it left out.
			for _, k := range groupMeta {
				if core.Nullish(P(seen.obj, k)) && !core.Nullish(P(g, k)) {
					core.SetProp(seen.obj, k, P(g, k))
				}
			}
		}
	}

	// Files git reports that no pass described: keep the map complete rather than
	// silently short. Loud, because it usually means a shard missed its scope.
	var undescribed []string
	for _, r := range rows {
		if _, ok := fileObj[r.Path]; !ok {
			undescribed = append(undescribed, r.Path)
		}
	}
	if len(undescribed) > 0 {
		gid := "unclassified"
		g, ok := byID[core.ValueKey(gid)]
		if !ok {
			o := core.Meta("id", gid, "name", S["unclassifiedGroup"], "role", "plumbing", "why", S["unclassified"], "collapsed", true, "files", []any{})
			g = &group{obj: o, files: []any{}}
			byID[core.ValueKey(gid)] = g
			groups = append(groups, g)
		}
		for _, path := range undescribed {
			row := real[path]
			f := core.Meta("service", "other", "role", "plumbing", "add", row.Add, "del", row.Del)
			if row.IsNew {
				core.SetProp(f, "isNew", true)
			}
			core.SetProp(f, "status", statusOf(row))
			if row.From != "" {
				core.SetProp(f, "from", row.From)
			}
			core.SetProp(f, "why", S["unclassified"])
			if !files.Has(path) {
				files.Set(path, true)
			}
			fileObj[path] = f
			if !includes(g.files, path) {
				g.files = append(g.files, path)
			}
		}
		core.Warn(fmt.Sprintf("warning: %d file(s) in the diff were not described by any pass, filed under \"%s\":\n  - %s", len(undescribed), gid, strings.Join(undescribed, "\n  - ")))
	}

	// Prune members that no longer exist, and hold every file to exactly one group
	// (principle 1) — first claim wins. Groups left empty by either pass are dropped.
	groupOf := map[string]any{}
	for _, g := range groups {
		own := []any{}
		for _, p := range g.files {
			k := core.ValueKey(p)
			if _, claimed := groupOf[k]; !hasFile(p) || claimed {
				continue
			}
			groupOf[k] = P(g.obj, "id")
			own = append(own, p)
		}
		g.files = own
	}
	var liveGroups []*group
	for _, g := range groups {
		if len(g.files) > 0 {
			liveGroups = append(liveGroups, g)
		}
	}

	// ── frag/preview come from the patch, not from the model ─────────────────
	// These are verbatim source lines. A pass that retypes them spends its slowest
	// resource — generation — on bytes already sitting on disk.
	anchors := map[string]string{}
	for _, path := range fileKeys() {
		if a := P(fileObj[path], "fragAnchor"); core.Truthy(a) {
			anchors[path] = core.ToString(a)
		}
	}
	var skip []string
	for _, s := range core.Iter(core.Or(P(narrative, "skip"), []any{})) {
		if str, ok := s.(string); ok { // a Set of whatever was listed; only strings can equal a path
			skip = append(skip, str)
		}
	}
	patch := core.OptOr(args, "--patch", filepath.Join(dir, "diff.patch"))
	frags := core.ExtractFragments(repo, patch, fileKeys(), anchors, skip)
	anchoredHits := 0
	for _, path := range fileKeys() {
		f := fileObj[path]
		f.Delete("fragAnchor")
		got, ok := frags[path]
		if !ok {
			f.Delete("frag")
			f.Delete("preview")
			continue
		}
		core.SetProp(f, "frag", core.LinesJS(got.Frag))
		core.SetProp(f, "preview", core.LinesJS(got.Preview))
		if a, ok := anchors[path]; ok {
			for _, l := range got.Frag {
				if strings.Contains(l.Text, a) {
					anchoredHits++
					break
				}
			}
		}
	}
	if misses := len(anchors) - anchoredHits; misses > 0 {
		core.Warn(fmt.Sprintf("warning: %d fragAnchor(s) matched no hunk; those files got their first changed hunk instead", misses))
	}

	// ── edges: dedupe, keep only those whose both ends survived ──────────────
	edges := []any{}
	edgeSeen := map[string]bool{}
	for _, s := range shards {
		for _, e := range core.Iter(core.Or(P(s.data, "edges"), []any{})) {
			arr, ok := e.([]any)
			if !ok || len(arr) != 3 {
				continue
			}
			if !hasFile(arr[0]) || !hasFile(arr[1]) {
				continue
			}
			k := core.ToString(arr[0]) + "\x00" + core.ToString(arr[1])
			if edgeSeen[k] {
				continue
			}
			edgeSeen[k] = true
			edges = append(edges, e)
		}
	}

	// ── ops: the orchestrator's version wins; otherwise concatenate the shards ───
	var rawOps any = P(narrative, "ops")
	if !core.Truthy(rawOps) {
		var shardOps []any
		for _, s := range shards {
			if o := P(s.data, "ops"); core.Truthy(o) {
				shardOps = append(shardOps, o)
			}
		}
		cat := func(k string) []any {
			out := []any{}
			for _, o := range shardOps {
				out = core.FlatMap1(out, core.Or(P(o, k), []any{}))
			}
			return out
		}
		var notes []string
		for _, o := range shardOps {
			if n := P(o, "note"); core.Truthy(n) {
				notes = append(notes, core.ToString(n))
			}
		}
		rawOps = core.Meta("env", cat("env"), "migrations", cat("migrations"), "deploy", cat("deploy"), "note", strings.Join(notes, " "))
	}
	// migrations/deploy are lists of strings (the schema, and what the viewer renders).
	// An agent sometimes emits { name, note } objects instead — the viewer then printed
	// "[object Object]". Nothing is lost by joining an object's string fields, so do it
	// here rather than fail the run.
	asLine := func(e any) any {
		o := core.Obj(e)
		if o == nil {
			return e
		}
		var parts []string
		for _, kv := range core.Entries(o) {
			if s, ok := kv.V.(string); ok && jsstr.Trim(s) != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " — ")
	}
	ops := core.Spread(rawOps)
	for _, k := range []string{"migrations", "deploy"} {
		if a, ok := P(ops, k).([]any); ok {
			mapped := make([]any, len(a))
			for i, e := range a {
				mapped[i] = asLine(e)
			}
			core.SetProp(ops, k, mapped)
		}
	}

	// ── storyboard: keep what is real, drop what is not ───────────────────────
	// A card's files are a drill-down, so a path the diff does not have is dropped (with a
	// warning) rather than failing the run; so is an arrow to a card that does not exist.
	// What cannot be repaired — fewer than two cards, nothing marked as changed — is left
	// for ValidateStructure to refuse.
	var storyboard *ojson.Object
	if cardsIn, ok := P(storyboardIn, "cards").([]any); core.Truthy(storyboardIn) && ok {
		sb := core.Spread(storyboardIn)
		ids := map[string]bool{}
		var droppedFiles, droppedArrows []string
		cards := make([]any, len(cardsIn))
		for i, c := range cardsIn {
			card := core.Spread(c)
			id := core.ToString(P(c, "id"))
			core.SetProp(card, "id", id)
			ids[id] = true
			cf := core.Or(P(card, "files"), []any{})
			var keep []any
			for _, p := range core.Iter(cf) {
				if hasFile(p) {
					keep = append(keep, p)
				} else {
					droppedFiles = append(droppedFiles, core.ToString(p))
				}
			}
			if len(keep) > 0 {
				core.SetProp(card, "files", keep)
			} else {
				card.Delete("files")
			}
			cards[i] = card
		}
		core.SetProp(sb, "cards", cards)
		var arrows []any
		for _, a := range core.Iter(core.Or(P(storyboardIn, "arrows"), []any{})) {
			arrow := core.Spread(a)
			fromID, toID := core.ToString(P(a, "from")), core.ToString(P(a, "to"))
			core.SetProp(arrow, "from", fromID)
			core.SetProp(arrow, "to", toID)
			if ids[fromID] && ids[toID] {
				arrows = append(arrows, arrow)
				continue
			}
			label := P(a, "label")
			if core.Truthy(label) {
				droppedArrows = append(droppedArrows, core.ToString(label))
			} else {
				droppedArrows = append(droppedArrows, fromID+"→"+toID)
			}
		}
		if arrows == nil {
			arrows = []any{}
		}
		core.SetProp(sb, "arrows", arrows)
		if len(droppedFiles) > 0 {
			core.Warn(fmt.Sprintf("warning: storyboard cards named %d file(s) not in the diff, dropped:\n  - %s", len(droppedFiles), strings.Join(droppedFiles, "\n  - ")))
		}
		if len(droppedArrows) > 0 {
			core.Warn("warning: storyboard arrows to no card, dropped: " + strings.Join(droppedArrows, ", "))
		}
		storyboard = sb
	}

	// ── assemble ──────────────────────────────────────────────────────────────
	intent := P(narrative, "intent")
	if !core.Truthy(intent) {
		intent = core.Undefined
		for _, s := range shards {
			if v := P(s.data, "intent"); core.Truthy(v) {
				intent = v
				break
			}
		}
	}
	// Summary (story) is a lazy pass now: a default run writes none, so story defaults
	// to []. It arrives from the summariser (story.json), or — for back-compat — from
	// an orchestrator/classifier that still authored one.
	story := core.Or(P(read("story.json"), "story"), P(narrative, "story"))
	if !core.Truthy(story) {
		story = core.Undefined
		for _, s := range shards {
			if v := P(s.data, "story"); core.Truthy(v) {
				story = v
				break
			}
		}
		story = core.Or(story, []any{})
	}
	// Present story ⇒ mark it generated, so the viewer shows it rather than a Generate
	// button. Tying this to content (not just a file) keeps the two in step.
	if a, ok := story.([]any); ok && len(a) > 0 && !includes(generated, "story") {
		generated = append(generated, "story")
	}
	attentionFiles := P(narrative, "attentionFiles")
	if core.Nullish(attentionFiles) {
		var sum any = 0.0
		for _, s := range shards {
			sum = jsAdd(sum, core.Or(P(s.data, "attentionFiles"), 0.0))
		}
		attentionFiles = sum
	}

	for _, path := range core.Iter(core.Or(P(narrative, "embedFull"), []any{})) {
		if f, ok := fileObj[core.PropKey(path)]; ok {
			core.SetProp(f, "embedFull", true)
		} else {
			core.Warn(fmt.Sprintf("warning: embedFull lists %s, which is not in the map", core.ToString(path)))
		}
	}
	for _, path := range fileKeys() {
		f := fileObj[path]
		f.Delete("__from")
		core.SetProp(files, path, f)
	}
	groupsJS := make([]any, len(liveGroups))
	for i, g := range liveGroups {
		core.SetProp(g.obj, "files", g.files)
		groupsJS[i] = g.obj
	}

	meta := P(narrative, "meta")
	refLabel := ref
	if refLabel == "" {
		refLabel = "working tree"
	}
	stats := man.Totals.JS()
	core.SetProp(stats, "attentionFiles", attentionFiles)
	rm := core.Meta(
		"meta", core.Meta(
			"project", core.Or(P(meta, "project"), core.Basename(repo)),
			"lang", core.Or(P(meta, "lang"), "en"),
			"ref", core.Or(P(meta, "ref"), refLabel),
			"generatedAt", core.Or(P(meta, "generatedAt"), time.Now().Format("2006-01-02")),
			"title", core.Or(P(meta, "title"), ""),
			"stats", stats,
		),
		"intent", intent,
		"story", story,
		"groups", groupsJS,
		"files", files,
		"edges", edges,
	)
	if storyboard != nil {
		core.SetProp(rm, "storyboard", storyboard)
	}
	if core.Truthy(P(diagrams, "length")) {
		core.SetProp(rm, "diagrams", diagrams)
	}
	if core.Truthy(P(standards, "length")) {
		core.SetProp(rm, "standards", standards)
	}
	if core.Truthy(P(blastRadius, "length")) {
		core.SetProp(rm, "blastRadius", blastRadius)
	}
	if core.Truthy(tests) {
		core.SetProp(rm, "tests", tests)
	}
	if core.Truthy(userStories) {
		core.SetProp(rm, "userStories", userStories)
	}
	core.SetProp(rm, "generated", generated)
	core.SetProp(rm, "ops", ops)
	manifest := make([]any, len(rows))
	for i, r := range rows {
		gid, ok := groupOf[core.ValueKey(r.Path)]
		if !ok || !core.Truthy(gid) {
			gid = "unclassified"
		}
		manifest[i] = []any{r.Path, r.Add, r.Del, gid, r.IsNew}
	}
	core.SetProp(rm, "manifest", manifest)

	// The same two checks validate runs, so a map merge wrote needs no second
	// validate pass unless someone edits it afterwards.
	// A group's name/role/why come from narrative.json `groups` (or a shard that wrote a
	// full group object). When neither did — the orchestrator passed GROUPS: to the
	// classifier, which rightly emitted { id, files }, then left `groups` out of the
	// narrative — say exactly where the metadata belongs; the viewer would otherwise
	// show the group with no heading.
	var errors []string
	for _, g := range liveGroups {
		id := core.ToString(P(g.obj, "id"))
		for _, k := range []string{"name", "role", "why"} {
			if s, ok := P(g.obj, k).(string); !ok || jsstr.Trim(s) == "" {
				errors = append(errors, fmt.Sprintf(`group %s: no "%s" — add { "id": "%s", "name", "role", "why" } to "groups" in %s/narrative.json (the list you passed the classifier as GROUPS:)`, id, k, id, core.Workdir))
			}
		}
	}
	for _, e := range core.ValidateStructure(rm, true) {
		if !namelessErr.MatchString(e) {
			errors = append(errors, e)
		}
	}
	cross, err := core.CrossCheckManifest(rm, repo, ref)
	if err != nil {
		die(err.Error())
	}
	errors = append(errors, cross...)
	if len(errors) > 0 {
		core.Warn("- " + strings.Join(errors, "\n- "))
		core.Warn(fmt.Sprintf("\nFAILED: the merged map has %d error(s); nothing written", len(errors)))
		return 1
	}

	if err := os.WriteFile(out, []byte(core.Stringify(rm, 1)), 0o666); err != nil {
		die(err.Error())
	}
	core.LogTiming(dir, "map_written", core.Meta("shards", float64(len(shards)), "files", float64(files.Len())), false)
	sbNote := ""
	if storyboard != nil {
		sbNote = fmt.Sprintf(", storyboard %s cards", core.ToString(P(P(storyboard, "cards"), "length")))
	}
	core.Log(fmt.Sprintf("OK: %s (%d classifier shard(s), %d files, %d groups, %d edges, %s diagrams%s)",
		out, len(shards), files.Len(), len(liveGroups), len(edges), core.ToString(P(diagrams, "length")), sbNote))
	return 0
}

// statusOf is `row[4] || (row[3] ? 'added' : 'modified')`.
func statusOf(r core.Row) string {
	if r.Status != "" {
		return r.Status
	}
	if r.IsNew {
		return "added"
	}
	return "modified"
}

// idKeyOf is the key byId.get(g.id) looks up.
func idKeyOf(v any) string { return core.ValueKey(v) }

// includes is Array.prototype.includes (SameValueZero).
func includes(a []any, v any) bool {
	for _, e := range a {
		if core.StrictEq(e, v) {
			return true
		}
	}
	return false
}

// jsAdd is `a + b` for numbers and strings: two numbers add, anything else concatenates.
func jsAdd(a, b any) any {
	x, okA := a.(float64)
	y, okB := b.(float64)
	if okA && okB {
		return x + y
	}
	return core.ToString(a) + core.ToString(b)
}
