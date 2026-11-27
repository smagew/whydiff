package review

// State is the projection: what the Tasks tab and the work skill read. Its JSON is
// review.json, field for field and key for key what review.mjs wrote. Notes, tasks,
// threads and the rest are kept as *Obj because they carry the journal's own values
// (an anchor keeps every field it was written with); read them with Obj.Get / Obj.Str.
//
//	note:   noteId at by kind anchor text [proposal plan applied steps replyTo taskId from] [answered]
//	task:   taskId threadKey anchor origin from finding spec acceptance state declinedReason
//	        resolution evidence supersedes openedAt history
//	thread: anchorKey anchor noteIds taskIds   (State.Threads is keyed by anchor key)
type State struct {
	Maps    []*Obj `json:"maps"`
	Notes   []*Obj `json:"notes"`
	Threads *Obj   `json:"threads"`
	Tasks   []*Obj `json:"tasks"`
	Rebinds []*Obj `json:"rebinds"`
	Unknown []*Obj `json:"unknown"`
	Counts  Counts `json:"counts"`
}

// Counts summarises the projection. Blocking is what stops a merge: work agreed or under
// way, plus questions nobody has answered. A `proposed` task is a suggestion, not a blocker.
type Counts struct {
	Blocking   int `json:"blocking"`
	Proposed   int `json:"proposed"`
	Open       int `json:"open"`
	InProgress int `json:"in_progress"`
	Done       int `json:"done"`
	Verified   int `json:"verified"`
	Declined   int `json:"declined"`
	Questions  int `json:"questions"`
	Unanswered int `json:"unanswered"`
	Notes      int `json:"notes"`
	Tasks      int `json:"tasks"`
}

// WithCoverage is `{ ...state, coverage }`, the shape `review --json` prints and the
// viewer's Review tab reads.
type WithCoverage struct {
	*State
	Coverage *Coverage `json:"coverage"`
}

// Task returns the task with this id (the first, as Array.find does), or nil.
func (s *State) Task(id string) *Obj { return s.findTask(id) }

func (s *State) findTask(id any) *Obj {
	for _, t := range s.Tasks {
		if strictEq(t.Get("taskId"), id) {
			return t
		}
	}
	return nil
}

// valueMap is a JS Map: keys compared with SameValueZero, a repeated set replaces the value.
type valueMap struct {
	keys []any
	vals []*Obj
}

func (m *valueMap) set(k any, v *Obj) {
	for i, x := range m.keys {
		if strictEq(x, k) {
			m.vals[i] = v
			return
		}
	}
	m.keys = append(m.keys, k)
	m.vals = append(m.vals, v)
}

func (m *valueMap) get(k any) *Obj {
	for i, x := range m.keys {
		if strictEq(x, k) {
			return m.vals[i]
		}
	}
	return nil
}

func mergeAnchor(into *Obj, from any) {
	for _, k := range []string{"label", "files", "quote", "context", "mapId", "lang"} {
		if into.Get(k) == Undefined && optGet(from, k) != Undefined {
			into.Set(k, optGet(from, k))
		}
	}
}

// Project folds the journal into the state the Tasks tab and the work skill read.
//
// An event type this version does not know is collected in `unknown` instead of
// failing: appending an unknown type is refused (ValidateEvent), but *reading* a log
// written by a newer whydiff must never take the review down. The error is a TypeError
// where review.mjs threw on a malformed event (a note with no anchor, a `null` line).
func Project(events []any) (state *State, err error) {
	defer catch(&err)
	return project(events), nil
}

func project(events []any) *State {
	state := &State{Maps: []*Obj{}, Notes: []*Obj{}, Threads: NewObj(), Tasks: []*Obj{}, Rebinds: []*Obj{}, Unknown: []*Obj{}}
	taskByID := &valueMap{}

	thread := func(anchor any) *Obj {
		key := get(anchor, "key")
		name := toStr(key)
		if protoNames[name] && !state.Threads.Has(name) {
			// `state.threads[key]` finds an inherited member and reads `.anchor` of it.
			throw("Cannot read properties of undefined (reading 'label')")
		}
		th := state.Threads.Obj(name)
		if th == nil {
			th = NewObj("anchorKey", key, "anchor", spread(anchor), "noteIds", []any{}, "taskIds", []any{})
			state.Threads.Set(name, th)
		} else {
			mergeAnchor(th.Obj("anchor"), anchor)
		}
		return th
	}
	push := func(o *Obj, key string, v any) { o.Set(key, append(o.Get(key).([]any), v)) }

	for _, ev := range events {
		typ := get(ev, "type")
		s, _ := typ.(string)
		switch s {
		case "map.observed":
			state.Maps = append(state.Maps, NewObj("mapId", get(ev, "mapId"), "ref", get(ev, "ref"), "base", get(ev, "base"), "head", get(ev, "head"),
				"generatedAt", or(get(ev, "generatedAt"), get(ev, "at")), "stats", get(ev, "stats")))
		case "note.added":
			note := NewObj(
				"noteId", or(get(ev, "noteId"), get(ev, "id")), "at", get(ev, "at"), "by", get(ev, "by"), "kind", get(ev, "kind"),
				"anchor", spread(get(ev, "anchor")), "text", or(get(ev, "text"), ""),
			)
			for _, k := range []string{"proposal", "plan", "applied"} {
				if v := get(ev, k); truthy(v) {
					note.Set(k, v)
				}
			}
			// `applied` is set when a patch was applied to the working tree: the fact
			// belongs on the note that recorded the decision, not on a new event type.
			if steps := get(ev, "steps"); truthy(optGet(steps, "length")) {
				note.Set("steps", steps)
			}
			for _, k := range []string{"replyTo", "taskId", "from"} {
				if v := get(ev, k); truthy(v) {
					note.Set(k, v)
				}
			}
			if isStr(note.Get("kind"), "question") {
				note.Set("answered", false)
			}
			state.Notes = append(state.Notes, note)
			th := thread(get(ev, "anchor"))
			push(th, "noteIds", note.Get("noteId"))
			if isStr(note.Get("kind"), "answer") {
				// Prefer the question the answer names; otherwise the newest open
				// question on the same anchor, which is what a reader assumes.
				var target *Obj
				if replyTo := note.Get("replyTo"); truthy(replyTo) {
					for _, n := range state.Notes {
						if strictEq(n.Get("noteId"), replyTo) && isStr(n.Get("kind"), "question") {
							target = n
							break
						}
					}
				}
				if target == nil {
					key := note.Obj("anchor").Get("key")
					for i := len(state.Notes) - 1; i >= 0; i-- {
						n := state.Notes[i]
						if isStr(n.Get("kind"), "question") && strictEq(n.Obj("anchor").Get("key"), key) && !truthy(n.Get("answered")) {
							target = n
							break
						}
					}
				}
				if target != nil {
					target.Set("answered", true)
				}
			}
		case "task.opened":
			anchor := get(ev, "anchor")
			task := NewObj(
				"taskId", get(ev, "taskId"), "threadKey", or(get(ev, "threadKey"), optGet(anchor, "key")), "anchor", spread(anchor),
				"origin", get(ev, "origin"), "from", orNull(get(ev, "from")), "finding", orNull(get(ev, "finding")),
				"spec", get(ev, "spec"), "acceptance", get(ev, "acceptance"), "state", get(ev, "state"),
				"declinedReason", nil, "resolution", nil, "evidence", nil,
				"supersedes", orNull(get(ev, "supersedes")), "openedAt", get(ev, "at"),
				"history", []any{[]any{get(ev, "at"), get(ev, "state")}},
			)
			state.Tasks = append(state.Tasks, task)
			taskByID.set(task.Get("taskId"), task)
			push(thread(anchor), "taskIds", task.Get("taskId"))
		case "task.state":
			t := taskByID.get(get(ev, "taskId"))
			if t == nil {
				break
			}
			st := get(ev, "state")
			t.Set("state", st)
			if isStr(st, "declined") {
				t.Set("declinedReason", orNull(get(ev, "reason")))
			} else {
				t.Set("declinedReason", nil)
			}
			entry := []any{}
			for _, v := range []any{get(ev, "at"), st, get(ev, "reason")} {
				if v != Undefined {
					entry = append(entry, v)
				}
			}
			push(t, "history", entry)
		case "task.resolved":
			t := taskByID.get(get(ev, "taskId"))
			if t == nil {
				break
			}
			t.Set("resolution", NewObj("files", or(get(ev, "files"), []any{}), "patch", get(ev, "patch"),
				"commit", orNull(get(ev, "commit")), "followUpMapId", orNull(get(ev, "followUpMapId"))))
			// Resolving IS reaching done — a separate task.state would be ceremony.
			if !isStr(t.Get("state"), "done") {
				t.Set("state", "done")
				push(t, "history", []any{get(ev, "at"), "done"})
			}
		case "task.verified":
			t := taskByID.get(get(ev, "taskId"))
			if t == nil {
				break
			}
			t.Set("evidence", get(ev, "evidence"))
			t.Set("state", "verified")
			push(t, "history", []any{get(ev, "at"), "verified"})
		case "anchor.rebound":
			state.Rebinds = append(state.Rebinds, NewObj("oldKey", get(ev, "oldKey"), "newKey", orNull(get(ev, "newKey")),
				"how", get(ev, "how"), "mapId", orNull(get(ev, "mapId"))))
		default:
			state.Unknown = append(state.Unknown, NewObj("type", typ, "id", get(ev, "id")))
		}
	}

	// Rebinds are applied last so a chain (a → b → stale) resolves in one pass and the
	// order events arrived in cannot change the answer.
	if len(state.Rebinds) > 0 {
		hop := &valueMap{}
		for _, r := range state.Rebinds {
			hop.set(r.Get("oldKey"), r)
		}
		resolve := func(key any) (any, bool) {
			k := key
			for i := 0; i < 32; i++ {
				r := hop.get(k)
				if r == nil {
					break
				}
				if isStr(r.Get("how"), "stale") {
					return k, true
				}
				nk := r.Get("newKey")
				if !truthy(nk) || strictEq(nk, k) {
					break
				}
				k = nk
			}
			return k, false
		}
		rebind := func(holder *Obj) {
			a := holder.Obj("anchor")
			key, stale := resolve(a.Get("key"))
			if stale {
				a.Set("stale", true)
				return
			}
			if !strictEq(key, a.Get("key")) {
				a.Set("reboundFrom", a.Get("key"))
				a.Set("key", key)
			}
		}
		for _, n := range state.Notes {
			rebind(n)
		}
		for _, t := range state.Tasks {
			rebind(t)
		}
	}

	byState := func(s string) int {
		n := 0
		for _, t := range state.Tasks {
			if isStr(t.Get("state"), s) {
				n++
			}
		}
		return n
	}
	questions, unanswered := 0, 0
	for _, n := range state.Notes {
		if isStr(n.Get("kind"), "question") {
			questions++
			if !truthy(n.Get("answered")) {
				unanswered++
			}
		}
	}
	state.Counts = Counts{
		Blocking: byState("open") + byState("in_progress") + unanswered,
		Proposed: byState("proposed"), Open: byState("open"), InProgress: byState("in_progress"),
		Done: byState("done"), Verified: byState("verified"), Declined: byState("declined"),
		Questions: questions, Unanswered: unanswered,
		Notes: len(state.Notes), Tasks: len(state.Tasks),
	}
	return state
}
