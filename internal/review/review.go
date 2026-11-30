// Package review is the review journal: the append-only record of everything said and
// decided about a change, plus the projection the viewer and the work skill read. It is
// the Go port of scripts/review.mjs and writes the same files byte for byte.
//
// Why a log and not a mutable review.json: two writers — the served page and a Claude
// Code session in the same repo — append without locking or clobbering, and the history
// the Tasks tab has to show IS the log, so nothing gets reconstructed. review.json beside
// it is a projection: derived, disposable, never hand-edited (the same status as
// `fullFiles` in a map).
//
// Why this lives outside review-map.json: a map is an observation of one snapshot. A
// question does not invalidate it; a finished task does. Tasks stored inside the map
// would make the observation mutable and import GitLab's outdated-comment problem by
// construction. See docs/review-loop.md.
package review

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smagew/whydiff/internal/jsstr"
)

const (
	ReviewLog   = "review.log.jsonl"
	ReviewState = "review.json"
)

var EventTypes = []string{
	"map.observed", "note.added", "task.opened", "task.state", "task.resolved",
	"task.verified", "anchor.rebound",
}

// NoteKinds: `note` is a bare reviewer remark on a place — no model, no reply, not a
// decision about a plan. It exists so a thought can be pinned to the map and read back.
var NoteKinds = []string{"question", "answer", "instruction", "proposal", "decision", "report", "note"}

var TaskStates = []string{"proposed", "open", "in_progress", "done", "verified", "declined"}

// A task can be reopened from `done` (the patch was reviewed and rejected) and from
// `declined` (we changed our mind); `verified` is the only terminal state, because it is
// the one backed by evidence.
var legalNext = map[string][]string{
	"proposed":    {"open", "declined"},
	"open":        {"in_progress", "done", "declined"},
	"in_progress": {"done", "open", "declined"},
	"done":        {"verified", "open", "declined"},
	"verified":    {},
	"declined":    {"open"},
}

// Acceptance is mandatory and typed so that `verified` can be re-derived by a pass instead
// of asserted by the model that did the work.
var acceptanceField = map[string]string{"test": "name", "story": "key", "finding": "key", "manual": "what"}

var acceptanceTypes = "test|story|finding|manual"

// The properties every JS plain object inherits. Looking one of them up on a plain-object
// table (`LEGAL_NEXT[x]`, `state.threads[key]`) finds the inherited function, not nothing.
var protoNames = map[string]bool{
	"constructor": true, "__defineGetter__": true, "__defineSetter__": true, "hasOwnProperty": true,
	"__lookupGetter__": true, "__lookupSetter__": true, "isPrototypeOf": true,
	"propertyIsEnumerable": true, "toString": true, "valueOf": true, "__proto__": true,
	"toLocaleString": true,
}

func contains(list []string, v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// NewID makes an opaque id: `<prefix>_` and 6 hex digits. Opaque, not counters: two
// writers append to the same log with no coordination, so a "next number" would collide.
// Order comes from position in the log, never from the id.
func NewID(prefix string, taken map[string]bool) string {
	for {
		var b [3]byte
		if _, err := rand.Read(b[:]); err != nil {
			panic(err)
		}
		id := prefix + "_" + hex.EncodeToString(b[:])
		if !taken[id] {
			return id
		}
	}
}

// nowISO is `new Date().toISOString()`.
func nowISO() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func anchorErrors(a any, where string) []string {
	if !truthy(a) || !isObject(a) {
		return []string{where + ": missing anchor"}
	}
	var errs []string
	if !nonEmpty(get(a, "kind")) {
		errs = append(errs, where+": anchor has no kind")
	}
	if !nonEmpty(get(a, "key")) {
		errs = append(errs, where+": anchor has no key")
	}
	return errs
}

func acceptanceErrors(acc any, where string) []string {
	if !truthy(acc) || !isObject(acc) {
		return []string{where + ": acceptance is required (how will we know it is done?)"}
	}
	typ := get(acc, "type")
	key := toStr(typ)
	field, ok := acceptanceField[key]
	if !ok && protoNames[key] {
		// ACCEPTANCE_FIELD[type] found an inherited member; JS then indexes by its String().
		ok = true
		switch key {
		case "__proto__":
			field = "[object Object]"
		case "constructor":
			field = "function Object() { [native code] }"
		default:
			field = "function " + key + "() { [native code] }"
		}
	}
	if !ok {
		return []string{fmt.Sprintf("%s: unknown acceptance type %s (expected %s)", where, jsonStr(typ), acceptanceTypes)}
	}
	if nonEmpty(get(acc, field)) {
		return nil
	}
	return []string{fmt.Sprintf("%s: acceptance of type %s needs a non-empty %s", where, toStr(typ), field)}
}

// ValidateEvent checks one event against the state built from everything before it.
// It returns error strings; empty means the event may be appended. The error is a
// TypeError where review.mjs would have thrown on a malformed state.
func ValidateEvent(ev any, state *State) (errs []string, err error) {
	defer catch(&err)
	return validateEvent(ev, state), nil
}

func validateEvent(ev any, state *State) []string {
	if !truthy(ev) || !isObject(ev) {
		return []string{"event is not an object"}
	}
	var errs []string
	typ := get(ev, "type")
	at := toStr(or(typ, "?"))
	if !contains(EventTypes, typ) {
		return []string{at + ": unknown event type (appending an unknown type would make the log unreadable to this version)"}
	}
	if !nonEmpty(get(ev, "at")) {
		errs = append(errs, at+": missing timestamp")
	}
	if by := get(ev, "by"); !isStr(by, "reviewer") && !isStr(by, "claude") {
		errs = append(errs, fmt.Sprintf("%s: author must be reviewer or claude, got %s", at, jsonStr(by)))
	}
	task := func(id any) *Obj { return state.findTask(id) }
	taskID := get(ev, "taskId")

	switch typ.(string) {
	case "map.observed":
		if !nonEmpty(get(ev, "mapId")) {
			errs = append(errs, "map.observed: missing mapId")
		}
	case "note.added":
		errs = append(errs, anchorErrors(get(ev, "anchor"), "note.added")...)
		kind := get(ev, "kind")
		if !contains(NoteKinds, kind) {
			errs = append(errs, "note.added: unknown note kind "+jsonStr(kind))
		}
		// A proposal carries its variants as payload; its prose is a summary and may be
		// empty. Every other kind is the utterance itself.
		if isStr(kind, "proposal") {
			p := get(ev, "proposal")
			if !truthy(p) || !isObject(p) {
				errs = append(errs, "note.added: a proposal needs a proposal payload")
			} else {
				if !nonEmpty(get(p, "finding")) {
					errs = append(errs, "note.added: a proposal must cite the finding it descends from")
				}
				variants, _ := get(p, "variants").([]any)
				if len(variants) == 0 && !nonEmpty(get(p, "noFixNeeded")) {
					errs = append(errs, "note.added: a proposal needs variants, or noFixNeeded with a reason")
				}
				for i, v := range variants {
					if k := optGet(v, "kind"); !isStr(k, "local") && !isStr(k, "root") && !isStr(k, "document") {
						errs = append(errs, fmt.Sprintf("note.added: variant %d has no kind (local|root|document)", i))
					}
					if !nonEmpty(optGet(v, "what")) {
						errs = append(errs, fmt.Sprintf("note.added: variant %d says nothing", i))
					}
					// A variant is what a task opens from, so it needs the criterion that
					// task would be judged by — chosen now, not invented later.
					errs = append(errs, acceptanceErrors(optGet(v, "acceptance"), fmt.Sprintf("note.added: variant %d", i))...)
				}
			}
		} else if !nonEmpty(get(ev, "text")) {
			errs = append(errs, "note.added: empty "+toStr(kind))
		}
		// A plan is what the reviewer approves to open a task, so it has to carry enough
		// to open one — otherwise the Agree button would have nothing to do.
		if plan := get(ev, "plan"); truthy(plan) {
			if !nonEmpty(get(plan, "spec")) {
				errs = append(errs, "note.added: a plan needs a spec")
			}
			errs = append(errs, acceptanceErrors(get(plan, "acceptance"), "note.added: plan")...)
		}
		if truthy(taskID) && task(taskID) == nil {
			errs = append(errs, "note.added: unknown taskId "+toStr(taskID))
		}
	case "task.opened":
		if !nonEmpty(taskID) {
			errs = append(errs, "task.opened: missing taskId")
		} else if task(taskID) != nil {
			errs = append(errs, fmt.Sprintf("task.opened: %s already exists", toStr(taskID)))
		}
		errs = append(errs, anchorErrors(get(ev, "anchor"), "task.opened")...)
		if !nonEmpty(get(ev, "spec")) {
			errs = append(errs, "task.opened: empty spec")
		}
		origin := get(ev, "origin")
		if !isStr(origin, "reviewer") && !isStr(origin, "proposal") {
			errs = append(errs, "task.opened: origin must be reviewer or proposal, got "+jsonStr(origin))
		}
		if isStr(origin, "proposal") && !nonEmpty(get(ev, "finding")) {
			errs = append(errs, "task.opened: a task born from a proposal must keep the finding it descends from")
		}
		if st := get(ev, "state"); !isStr(st, "proposed") && !isStr(st, "open") {
			errs = append(errs, "task.opened: a task opens at proposed or open, got "+jsonStr(st))
		}
		errs = append(errs, acceptanceErrors(get(ev, "acceptance"), "task.opened")...)
	case "task.state":
		t := task(taskID)
		if t == nil {
			errs = append(errs, "task.state: unknown taskId "+toStr(taskID))
			break
		}
		st := get(ev, "state")
		if !contains(TaskStates, st) {
			errs = append(errs, "task.state: unknown state "+jsonStr(st))
			break
		}
		cur := t.Get("state")
		next, ok := legalNext[toStr(cur)]
		if !ok {
			if protoNames[toStr(cur)] {
				throw("LEGAL_NEXT[t.state].includes is not a function")
			}
			throw("Cannot read properties of undefined (reading 'includes')")
		}
		if !contains(next, st) {
			errs = append(errs, fmt.Sprintf("task.state: %s cannot go %s → %s", toStr(taskID), toStr(cur), toStr(st)))
		}
		// A declined proposal is information: the next run must not re-propose it, and a
		// reviewer weeks later must see the decision was deliberate.
		if isStr(st, "declined") && !nonEmpty(get(ev, "reason")) {
			errs = append(errs, "task.state: declining needs a reason")
		}
	case "task.resolved":
		t := task(taskID)
		if t == nil {
			errs = append(errs, "task.resolved: unknown taskId "+toStr(taskID))
			break
		}
		if isStr(t.Get("state"), "verified") {
			errs = append(errs, fmt.Sprintf("task.resolved: %s is already verified", toStr(taskID)))
		}
		if !isArray(get(ev, "files")) {
			errs = append(errs, "task.resolved: files must be an array")
		}
		if !nonEmpty(get(ev, "patch")) {
			errs = append(errs, "task.resolved: missing patch — a resolution nobody can look at is not one")
		}
	case "task.verified":
		t := task(taskID)
		if t == nil {
			errs = append(errs, "task.verified: unknown taskId "+toStr(taskID))
			break
		}
		if !isStr(t.Get("state"), "done") {
			errs = append(errs, fmt.Sprintf("task.verified: %s is %s, not done", toStr(taskID), toStr(t.Get("state"))))
		}
		if !nonEmpty(get(ev, "evidence")) {
			errs = append(errs, "task.verified: verification without evidence is an assertion")
		}
	case "anchor.rebound":
		if !nonEmpty(get(ev, "oldKey")) {
			errs = append(errs, "anchor.rebound: missing oldKey")
		}
		how := get(ev, "how")
		if !isStr(how, "exact") && !isStr(how, "quote") && !isStr(how, "stale") {
			errs = append(errs, "anchor.rebound: how must be exact|quote|stale, got "+jsonStr(how))
		}
		if !isStr(how, "stale") && !nonEmpty(get(ev, "newKey")) {
			errs = append(errs, "anchor.rebound: a non-stale rebind needs a newKey")
		}
	}
	return errs
}

// ReadLog reads the journal. A half-written line — the page died mid-append, the disk
// filled — must cost that one line and nothing else, so unparseable lines are counted
// and skipped rather than thrown. Events are JSON values (normally *Obj).
func ReadLog(dir string) (events []any, skipped int, err error) {
	data, err := os.ReadFile(filepath.Join(dir, ReviewLog))
	if errors.Is(err, fs.ErrNotExist) {
		return []any{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	events, skipped = ParseLog(string(data))
	return events, skipped, nil
}

// ParseLog splits journal text into events, skipping (and counting) unparseable lines.
func ParseLog(text string) (events []any, skipped int) {
	events = []any{}
	for _, line := range strings.Split(text, "\n") {
		if jsstr.Trim(line) == "" {
			continue
		}
		v, perr := Parse([]byte(line))
		if perr != nil {
			skipped++
			continue
		}
		events = append(events, v)
	}
	return events, skipped
}

// ReadReview is the journal plus its projection.
func ReadReview(dir string) (events []any, skipped int, state *State, err error) {
	events, skipped, err = ReadLog(dir)
	if err != nil {
		return nil, 0, nil, err
	}
	state, err = Project(events)
	return events, skipped, state, err
}

// WriteState writes the projection beside the log (JSON.stringify(state, null, 1)).
func WriteState(dir string, state *State) error {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ReviewState), []byte(Stringify(state, 1)), 0o666)
}

// AppendOptions: By is the author stamped on events that do not name one ("reviewer" when
// empty); Now replaces the current time as the stamp when set.
type AppendOptions struct {
	By  string
	Now string
}

// RejectedError is a refused event: nothing was written.
type RejectedError struct {
	Type   string
	Errors []string
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("rejected %s: %s", e.Type, strings.Join(e.Errors, "; "))
}

// AppendEvents stamps, validates and appends events, then refreshes the projection.
//
// Validation runs against the state as of each event, so a batch that opens a task and
// immediately moves it is checked the way it will later be read. One append write per
// call keeps a concurrent writer from interleaving inside a line. It fails on the first
// invalid event (a *RejectedError) and writes nothing.
func AppendEvents(dir string, incoming []*Obj, opt AppendOptions) (stamped []*Obj, state *State, err error) {
	defer catch(&err)
	if len(incoming) == 0 {
		_, _, state, err = ReadReview(dir)
		return []*Obj{}, state, err
	}
	events, _, err := ReadLog(dir)
	if err != nil {
		return nil, nil, err
	}
	by := opt.By
	if by == "" {
		by = "reviewer"
	}
	state = project(events)
	taken := map[string]bool{}
	for _, e := range events {
		if s, ok := get(e, "id").(string); ok {
			taken[s] = true
		}
	}
	all := append([]any(nil), events...)
	stamped = []*Obj{}
	for _, raw := range incoming {
		at := opt.Now
		if at == "" {
			at = nowISO()
		}
		ev := NewObj("id", NewID("ev", taken), "at", at, "by", by)
		for _, k := range raw.Keys() {
			ev.Set(k, raw.Get(k))
		}
		if s, ok := ev.Get("id").(string); ok {
			taken[s] = true
		}
		if isStr(ev.Get("type"), "note.added") && !truthy(ev.Get("noteId")) {
			id := NewID("n", taken)
			ev.Set("noteId", id)
			taken[id] = true
		}
		if errs := validateEvent(ev, state); len(errs) > 0 {
			return nil, nil, &RejectedError{Type: toStr(ev.Get("type")), Errors: errs}
		}
		stamped = append(stamped, ev)
		all = append(all, ev)
		// Fold as we go: the next event in the batch is checked against this one.
		state = project(all)
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, nil, err
	}
	var b strings.Builder
	for _, e := range stamped {
		b.WriteString(Stringify(e, 0))
		b.WriteByte('\n')
	}
	// O_APPEND and a single write: the whole batch lands as one append.
	f, err := os.OpenFile(filepath.Join(dir, ReviewLog), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return nil, nil, err
	}
	_, werr := f.Write([]byte(b.String()))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, nil, werr
	}
	state = project(all)
	if err := WriteState(dir, state); err != nil {
		return nil, nil, err
	}
	return stamped, state, nil
}

// MigrateThreads brings a pre-journal .whydiff forward: every stored question/answer pair
// becomes two notes. Idempotent — the migrated events carry `from: 'threads.json'`, so a
// second run finds them and does nothing. The old file is kept, renamed, rather than
// deleted: it is the only copy of those answers. Returns the number of pairs migrated.
func MigrateThreads(dir string) (n int, err error) {
	defer catch(&err)
	legacy := filepath.Join(dir, "threads.json")
	if _, serr := os.Stat(legacy); serr != nil {
		return 0, nil
	}
	events, _, err := ReadLog(dir)
	if err != nil {
		return 0, err
	}
	for _, e := range events {
		if isStr(get(e, "from"), "threads.json") {
			return 0, nil
		}
	}
	data, rerr := os.ReadFile(legacy)
	if rerr != nil {
		return 0, nil
	}
	doc, perr := Parse(data)
	if perr != nil || isNullish(doc) {
		return 0, nil
	}
	threads := or(get(doc, "threads"), []any{})
	var batch []*Obj
	for _, t := range iterate(threads) {
		if !truthy(optGet(t, "question")) || !truthy(optGet(t, "answer")) {
			continue
		}
		tAnchor := get(t, "anchor")
		anchorKey := get(t, "anchorKey")
		kindFromKey := any("")
		if k := or(anchorKey, ""); true {
			s, ok := k.(string)
			if !ok {
				throw("(t.anchorKey || '').split is not a function")
			}
			kindFromKey = strings.SplitN(s, ":", 2)[0]
		}
		anchor := NewObj(
			"kind", or(or(optGet(tAnchor, "kind"), kindFromKey), "unknown"),
			"key", or(or(anchorKey, optGet(tAnchor, "key")), "unanchored"),
		)
		sp := spread(tAnchor)
		for _, k := range sp.Keys() {
			anchor.Set(k, sp.Get(k))
		}
		anchor.Set("key", or(anchorKey, anchor.Get("key")))
		noteID := NewID("n", nil)
		// Both notes carry the legacy timestamp: the old record never stored when the
		// answer landed, and inventing a time would be worse than repeating one.
		batch = append(batch,
			NewObj("type", "note.added", "noteId", noteID, "by", "reviewer", "at", get(t, "at"), "kind", "question", "anchor", anchor, "text", get(t, "question"), "from", "threads.json"),
			NewObj("type", "note.added", "by", "claude", "at", get(t, "at"), "kind", "answer", "anchor", anchor, "text", get(t, "answer"), "replyTo", noteID, "steps", or(get(t, "steps"), []any{}), "from", "threads.json"),
		)
	}
	if len(batch) == 0 {
		return 0, nil
	}
	if _, _, err := AppendEvents(dir, batch, AppendOptions{}); err != nil {
		return 0, err
	}
	if err := os.Rename(legacy, filepath.Join(dir, "threads.migrated.json")); err != nil {
		return 0, err
	}
	return len(batch) / 2, nil
}
