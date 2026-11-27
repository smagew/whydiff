package review

import (
	"sort"
	"strconv"
	"strings"

	"github.com/smagew/whydiff/internal/jsstr"
)

// Turns returns the completed exchanges, in the shape the viewer's panel renders. Three
// kinds — a question answered (`ask`), an instruction planned (`instruct`) and a set of
// fix variants offered (`proposal`) — so one renderer covers all of them, plus a bare
// reviewer `note`.
//
// Only complete exchanges appear. A request whose reply never arrived was never
// journalled (see serve), and an *open* item belongs to the Tasks tab, which reads the
// projection instead of this.
func Turns(state *State) (out []*Obj, err error) {
	defer catch(&err)
	return turns(state), nil
}

func turnTask(task *Obj) any {
	if task == nil {
		return nil
	}
	return NewObj("taskId", task.Get("taskId"), "state", task.Get("state"), "spec", task.Get("spec"),
		"acceptance", task.Get("acceptance"), "declinedReason", task.Get("declinedReason"))
}

func turns(state *State) []*Obj {
	out := []*Obj{}
	taskFrom := func(noteID any) *Obj {
		for _, t := range state.Tasks {
			if strictEq(t.Get("from"), noteID) {
				return t
			}
		}
		return nil
	}
	decisionOn := func(noteID any) *Obj {
		for _, n := range state.Notes {
			if isStr(n.Get("kind"), "decision") && strictEq(n.Get("replyTo"), noteID) {
				return n
			}
		}
		return nil
	}
	decisionText := func(d *Obj) any {
		if d == nil {
			return nil
		}
		return orNull(d.Get("text"))
	}
	for _, req := range state.Notes {
		anchor := req.Obj("anchor")
		kind := req.Get("kind")
		// A bare reviewer note is a turn on its own — a remark with no reply to wait for.
		// It surfaces so the map can mark its place and the panel can read it back.
		if isStr(kind, "note") {
			out = append(out, NewObj(
				"anchorKey", anchor.Get("key"), "anchor", anchor, "at", req.Get("at"), "kind", "note", "by", req.Get("by"),
				"requestId", req.Get("noteId"), "request", req.Get("text"), "response", nil, "steps", []any{},
				"plan", nil, "proposal", nil, "decision", nil, "task", nil,
			))
			continue
		}
		// A proposal has no request to pair with: Claude speaks first, prompted by a
		// finding rather than by something the reviewer typed.
		if isStr(kind, "proposal") {
			id := req.Get("noteId")
			out = append(out, NewObj(
				"anchorKey", anchor.Get("key"), "anchor", anchor, "at", req.Get("at"), "kind", "proposal",
				"requestId", id, "request", nil, "response", req.Get("text"), "steps", or(req.Get("steps"), []any{}),
				"proposal", req.Get("proposal"), "plan", nil, "decision", decisionText(decisionOn(id)),
				"task", turnTask(taskFrom(id)),
			))
			continue
		}
		var replyKind string
		switch toStr(kind) {
		case "question":
			replyKind = "answer"
		case "instruction":
			replyKind = "report"
		default:
			continue
		}
		id := req.Get("noteId")
		var reply *Obj
		for _, n := range state.Notes {
			if isStr(n.Get("kind"), replyKind) && strictEq(n.Get("replyTo"), id) {
				reply = n
				break
			}
		}
		if reply == nil {
			for _, n := range state.Notes {
				if isStr(n.Get("kind"), replyKind) && !truthy(n.Get("replyTo")) &&
					strictEq(n.Obj("anchor").Get("key"), anchor.Get("key")) && gte(n.Get("at"), req.Get("at")) {
					reply = n
					break
				}
			}
		}
		if reply == nil {
			continue
		}
		turnKind := "instruct"
		if isStr(kind, "question") {
			turnKind = "ask"
		}
		// "Not now" on a plan is a decision, and it has to stay visible: otherwise the
		// page would keep offering to open a task that was already turned down.
		out = append(out, NewObj(
			"anchorKey", anchor.Get("key"), "anchor", anchor, "at", req.Get("at"),
			"kind", turnKind,
			"requestId", id, "request", req.Get("text"),
			"response", reply.Get("text"), "steps", or(reply.Get("steps"), []any{}),
			"plan", orNull(reply.Get("plan")),
			"decision", decisionText(decisionOn(id)),
			"task", turnTask(taskFrom(id)),
		))
	}
	return out
}

// eachOf is `(v || []).<method>(…)` over a review-map field (rm is any JSON value, normally *Obj).
func eachOf(v any, method string) []any { return arrayMethod(v, method) }

// MapFindings returns the problems the map itself reported, as anchors. Keys are
// `<kind>:<index>` — the same format the viewer puts on those elements, so a remark made
// on screen and a finding counted here are the same thing. Reordering across a
// regeneration is what `anchor.rebound` is for; a key is not a content hash.
// Each finding is {key, kind, text, file}.
func MapFindings(rm any) (out []*Obj, err error) {
	defer catch(&err)
	return mapFindings(rm), nil
}

func mapFindings(rm any) []*Obj {
	out := []*Obj{}
	for i, s := range eachOf(get(rm, "standards"), "forEach") {
		if isStr(get(s, "severity"), "warn") {
			out = append(out, NewObj("key", "finding:"+strconv.Itoa(i), "kind", "finding", "text", get(s, "finding"), "file", orNull(get(s, "file"))))
		}
	}
	for i, g := range eachOf(optGet(get(rm, "tests"), "gaps"), "forEach") {
		out = append(out, NewObj("key", "gap:"+strconv.Itoa(i), "kind", "gap", "text", g, "file", nil))
	}
	for i, s := range eachOf(optGet(get(rm, "userStories"), "stories"), "forEach") {
		if !isStr(get(s, "status"), "delivered") {
			out = append(out, NewObj("key", "story:"+strconv.Itoa(i), "kind", "story", "text", get(s, "story"),
				"file", orNull(get(or(get(s, "files"), []any{}), "0"))))
		}
	}
	return out
}

// AnchorOffers lists every place in a map that a remark can attach to, with the text that
// identifies it — the offer side of rebinding. Keys match what the viewer stamps on those
// elements, which is what lets a script decide whether a note's place still exists.
//
// Left out on purpose: multi-block selections (`blocks:1+2`), single diagram nodes
// (`diagram:0:label`) and `unanchored`. Their identity is not derivable from the map
// alone, so rebinding would be guessing — they are never touched. Each offer is
// {key, kind, text}.
func AnchorOffers(rm any) (out []*Obj, err error) {
	defer catch(&err)
	return anchorOffers(rm), nil
}

func anchorOffers(rm any) []*Obj {
	out := []*Obj{}
	offer := func(key, kind string, text any) { out = append(out, NewObj("key", key, "kind", kind, "text", text)) }
	for i, s := range eachOf(optGet(get(rm, "userStories"), "stories"), "forEach") {
		offer("story:"+strconv.Itoa(i), "story", get(s, "story"))
	}
	for i, s := range eachOf(get(rm, "standards"), "forEach") {
		if isStr(get(s, "severity"), "warn") {
			offer("finding:"+strconv.Itoa(i), "finding", get(s, "finding"))
		}
	}
	for i, g := range eachOf(optGet(get(rm, "tests"), "gaps"), "forEach") {
		offer("gap:"+strconv.Itoa(i), "gap", g)
	}
	if sb := get(rm, "storyboard"); truthy(sb) {
		offer("diagram:story", "diagram", or(get(sb, "title"), "storyboard"))
	}
	for i, d := range eachOf(get(rm, "diagrams"), "forEach") {
		offer("diagram:"+strconv.Itoa(i), "diagram", get(d, "title"))
	}
	// Logic blocks are positional over the story's steps, exactly as the viewer numbers them.
	block := 0
	for _, item := range iterate(or(get(rm, "story"), []any{})) {
		if truthy(get(item, "link")) {
			continue
		}
		offer("block:"+strconv.Itoa(block), "block", get(item, "text"))
		block++
	}
	return out
}

// norm is `String(s || ”).replace(/<[^>]+>/g, ”).replace(/\s+/g, ' ').trim().toLowerCase()`.
func norm(s any) string {
	return toLower(jsstr.Trim(collapseSpace(stripTags(toStr(or(s, ""))))))
}

const minMatch = 12

// corpusOf is everything human-readable in a map, for deciding whether a quoted phrase survived.
func corpusOf(rm any) string {
	parts := []any{get(rm, "intent")}
	add := func(v ...any) { parts = append(parts, v...) }
	for _, s := range eachOf(get(rm, "story"), "flatMap") {
		add(get(s, "link"), get(s, "label"), get(s, "text"))
		for _, b := range eachOf(get(s, "branches"), "flat") {
			if a, ok := b.([]any); ok {
				add(a...)
			} else {
				add(b)
			}
		}
	}
	for _, g := range eachOf(get(rm, "groups"), "flatMap") {
		add(get(g, "name"), get(g, "why"), get(g, "tag"))
	}
	for _, f := range objectValues(or(get(rm, "files"), NewObj())) {
		add(get(f, "why"))
	}
	for _, e := range eachOf(get(rm, "edges"), "map") {
		add(get(e, "2"))
	}
	for _, d := range eachOf(get(rm, "diagrams"), "flatMap") {
		add(get(d, "title"), get(d, "caption"))
	}
	for _, s := range eachOf(get(rm, "standards"), "flatMap") {
		add(get(s, "finding"), get(s, "pattern"))
	}
	tests := get(rm, "tests")
	add(optGet(tests, "summary"))
	add(iterate(or(optGet(tests, "fixed"), []any{}))...)
	add(iterate(or(optGet(tests, "gaps"), []any{}))...)
	us := get(rm, "userStories")
	add(optGet(us, "summary"))
	for _, s := range eachOf(optGet(us, "stories"), "flatMap") {
		add(get(s, "story"), get(s, "why"))
	}
	for _, b := range eachOf(get(rm, "blastRadius"), "map") {
		add(get(b, "why"))
	}
	add(optGet(get(rm, "ops"), "note"))
	kept := []any{}
	for _, p := range parts {
		if truthy(p) {
			kept = append(kept, p)
		}
	}
	return norm(join(kept, " ␟ "))
}

// objectValues is Object.values(v) for a truthy v.
func objectValues(v any) []any {
	switch x := v.(type) {
	case *Obj:
		out := []any{}
		for _, k := range x.Keys() {
			if val := x.Get(k); true {
				out = append(out, val)
			}
		}
		return out
	case []any:
		return x
	case string:
		return iterateUnits(x)
	}
	return []any{}
}

func iterateUnits(s string) []any {
	o := spread(s)
	out := []any{}
	for _, k := range o.Keys() {
		out = append(out, o.Get(k))
	}
	return out
}

// Rebinds is what PlanRebinds decides.
type Rebinds struct {
	Summary RebindSummary
	Events  []*Obj
}

// RebindSummary counts the anchors by what regenerating the map did to them.
type RebindSummary struct {
	Unchanged int `json:"unchanged"`
	Moved     int `json:"moved"`
	Stale     int `json:"stale"`
	Revived   int `json:"revived"`
	Skipped   int `json:"skipped"`
}

// PlanRebinds works out what regenerating the map does to the journal's anchors. It
// returns the events that record it — never a mutation, so the caller can print the plan
// instead of writing. mapID, when not empty, is stamped on every event.
//
// The rule that matters: nothing is dropped. A place that moved is rebound, a place that
// is gone is marked `stale` with its original text intact, and a stale place whose text
// came back is revived. The one moment a review tool has to be trusted is when it says a
// remark no longer applies.
func PlanRebinds(rm any, state *State, mapID string) (plan Rebinds, err error) {
	defer catch(&err)
	return planRebinds(rm, state, mapID), nil
}

func planRebinds(rm any, state *State, mapID string) Rebinds {
	offers := anchorOffers(rm)
	corpus := corpusOf(rm)
	var seenKeys []any
	seen := &valueMap{}
	for _, holder := range append(append([]*Obj{}, state.Notes...), state.Tasks...) {
		a := holder.Obj("anchor")
		if seen.get(a.Get("key")) == nil {
			seen.set(a.Get("key"), a)
			seenKeys = append(seenKeys, a.Get("key"))
		}
	}
	events := []*Obj{}
	var sum RebindSummary
	matches := func(stored, text any) bool {
		s, t := norm(stored), norm(text)
		if s == "" || t == "" {
			return false
		}
		if s == t {
			return true
		}
		return (jsstr.Len(s) >= minMatch && strings.Contains(t, s)) || (jsstr.Len(t) >= minMatch && strings.Contains(s, t))
	}

	for _, key := range seenKeys {
		a := seen.get(key)
		ks, ok := key.(string)
		if !ok {
			throw("key.split is not a function")
		}
		kind := strings.SplitN(ks, ":", 2)[0]
		if kind == "sel" {
			// A quoted phrase has no key to move to: it either still reads somewhere in
			// the report or it does not.
			q := norm(or(a.Get("quote"), a.Get("label")))
			alive := jsstr.Len(q) >= minMatch && strings.Contains(corpus, q)
			stale := truthy(a.Get("stale"))
			switch {
			case alive && stale:
				events = append(events, NewObj("oldKey", ks, "newKey", ks, "how", "quote"))
				sum.Revived++
			case !alive && !stale:
				events = append(events, NewObj("oldKey", ks, "how", "stale"))
				sum.Stale++
			default:
				sum.Unchanged++
			}
			continue
		}
		var candidates []*Obj
		for _, o := range offers {
			if o.Str("kind") == kind {
				candidates = append(candidates, o)
			}
		}
		if len(candidates) == 0 && !contains([]string{"story", "finding", "gap", "diagram", "block"}, kind) {
			sum.Skipped++
			continue
		}
		stored := a.Get("label")
		if kind == "block" {
			stored = or(a.Get("context"), a.Get("label"))
		}
		var hit *Obj
		for _, o := range candidates {
			if o.Str("key") == ks && matches(stored, o.Get("text")) {
				hit = o
				break
			}
		}
		if hit == nil {
			for _, o := range candidates {
				if matches(stored, o.Get("text")) {
					hit = o
					break
				}
			}
		}
		if hit == nil {
			if !truthy(a.Get("stale")) {
				events = append(events, NewObj("oldKey", ks, "how", "stale"))
				sum.Stale++
			} else {
				sum.Unchanged++
			}
			continue
		}
		switch {
		case hit.Str("key") != ks:
			events = append(events, NewObj("oldKey", ks, "newKey", hit.Get("key"), "how", "quote"))
			sum.Moved++
		case truthy(a.Get("stale")):
			events = append(events, NewObj("oldKey", ks, "newKey", ks, "how", "quote"))
			sum.Revived++
		default:
			sum.Unchanged++
		}
	}
	out := make([]*Obj, len(events))
	for i, e := range events {
		ev := NewObj("type", "anchor.rebound", "by", "claude")
		for _, k := range e.Keys() {
			ev.Set(k, e.Get(k))
		}
		if mapID != "" {
			ev.Set("mapId", mapID)
		}
		out[i] = ev
	}
	return Rebinds{Summary: sum, Events: out}
}

// Coverage is the completeness manifest for decisions.
type Coverage struct {
	Total   int    `json:"total"`
	Decided int    `json:"decided"`
	Open    []*Obj `json:"open"`
}

// CoverageOf is the completeness manifest for decisions, the counterpart of the file
// manifest: every problem the map found either has a decision or is openly undecided. It
// is a report, not a gate — proposals are generated on demand, so a run with none is
// normal, and what matters is that the number is stated rather than implied.
//
// A finding counts as decided when something on its anchor says so: a task (of any
// origin), a declined proposal, a `noFixNeeded`, or a reviewer decision.
func CoverageOf(rm any, state *State) (cov *Coverage, err error) {
	defer catch(&err)
	return coverage(rm, state), nil
}

func coverage(rm any, state *State) *Coverage {
	decided := &valueMap{}
	mark := func(v any) { decided.set(v, NewObj()) }
	for _, t := range state.Tasks {
		mark(or(t.Get("finding"), t.Obj("anchor").Get("key")))
	}
	for _, n := range state.Notes {
		if isStr(n.Get("kind"), "decision") {
			mark(n.Obj("anchor").Get("key"))
		}
		if isStr(n.Get("kind"), "proposal") && truthy(optGet(n.Get("proposal"), "noFixNeeded")) {
			mark(or(get(n.Get("proposal"), "finding"), n.Obj("anchor").Get("key")))
		}
	}
	findings := mapFindings(rm)
	open := []*Obj{}
	for _, f := range findings {
		if decided.get(f.Get("key")) == nil {
			open = append(open, f)
		}
	}
	return &Coverage{Total: len(findings), Decided: len(findings) - len(open), Open: open}
}

// NextTask is the next task to work: blocking first (in progress before open), oldest first.
func NextTask(state *State) (task *Obj, err error) {
	defer catch(&err)
	var list []*Obj
	for _, t := range state.Tasks {
		if isStr(t.Get("state"), "in_progress") || isStr(t.Get("state"), "open") {
			list = append(list, t)
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if !strictEq(a.Get("state"), b.Get("state")) {
			return isStr(a.Get("state"), "in_progress")
		}
		as, aok := a.Get("openedAt").(string)
		bs, bok := b.Get("openedAt").(string)
		if !aok || !bok {
			throw("a.openedAt.localeCompare is not a function")
		}
		return as < bs
	})
	if len(list) == 0 {
		return nil, nil
	}
	return list[0], nil
}

// ThreadOf is everything said on a task's anchor, oldest first — the context behind its spec.
func ThreadOf(state *State, task *Obj) []*Obj {
	key := or(task.Get("threadKey"), task.Obj("anchor").Get("key"))
	out := []*Obj{}
	for _, n := range state.Notes {
		if strictEq(n.Obj("anchor").Get("key"), key) {
			out = append(out, n)
		}
	}
	return out
}
