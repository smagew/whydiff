package serve

import (
	"net/http"
	"strings"
	"time"

	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/review"
)

// normalizeAnchor: the journal needs a kind and a key on every anchor; a remark made with
// neither still belongs somewhere, so it lands on `unanchored`.
func normalizeAnchor(payload any) *review.Obj {
	var raw any = review.NewObj()
	if a := get(payload, "anchor"); truthy(a) && isObject(a) {
		raw = a
	}
	key := or(or(get(payload, "anchorKey"), get(raw, "key")), "unanchored")
	kind := get(raw, "kind")
	if !truthy(kind) {
		kind = or(strings.SplitN(str(key), ":", 2)[0], "unanchored")
	}
	out := toObj(raw)
	out.Set("key", key)
	out.Set("kind", kind)
	return out
}

func (s *Server) turnForLocked(key, requestID any) *review.Obj {
	all := s.turnsLocked()
	for _, t := range all {
		if strictEq(t.Get("requestId"), requestID) {
			return t
		}
	}
	var last *review.Obj
	for _, t := range all {
		if strictEq(t.Get("anchorKey"), key) {
			last = t
		}
	}
	return last
}

var exchangeField = map[string]string{"ask": "question", "instruct": "instruction", "propose": "finding"}
var exchangeSigil = map[string]string{"ask": "?", "instruct": "»", "propose": "*"}

// exchange is one exchange with the model: a question answered, an instruction planned, or a
// finding answered with options. All three stream the same NDJSON events to the page and all
// three end by journalling what was said, so the panel has a single renderer and the log a
// single shape.
func (s *Server) exchange(w http.ResponseWriter, payload any, mode string) {
	// A proposal is asked for by clicking a finding, so its "text" is that finding — which is
	// also what makes the citation impossible to omit.
	var t any = get(payload, exchangeField[mode])
	if !truthy(t) && mode == "propose" {
		t = get(payload, "anchorKey")
	}
	text := jsstr.Trim(str(or(t, "")))
	if text == "" {
		writeJSON(w, 400, review.NewObj("error", "empty "+exchangeField[mode]))
		return
	}
	// The text is passed to the CLI as an argv entry, never through a shell.
	anchor := normalizeAnchor(payload)
	var history []hist
	s.mu.Lock()
	for _, tr := range s.turnsLocked() {
		if strictEq(tr.Get("anchorKey"), anchor.Get("key")) {
			history = append(history, hist{tr.Get("request"), tr.Get("response")})
		}
	}
	s.mu.Unlock()
	s.inFlight.Add(1)
	s.logf("  %s %s: %s\n", exchangeSigil[mode], str(anchor.Get("key")), ellipsize(text, 70))
	st := startStream(w)
	defer func() { s.inFlight.Add(-1); st.end() }()

	steps := []any{}
	tail := "" // what the model has streamed, to spot the json fence
	var prompt string
	switch mode {
	case "ask":
		prompt = s.buildPrompt(anchor, text, history)
	case "instruct":
		prompt = s.buildPlanPrompt(anchor, text, history)
	default:
		prompt = s.buildProposePrompt(anchor, text, history)
	}
	reply, err := s.run(prompt, func(ev event) {
		if ev.Kind == "step" {
			steps = append(steps, ev.Text)
		}
		// A plan and a proposal both end in a machine-readable block the reviewer has no
		// reason to watch being typed. It is always last, so suppressing from the fence on
		// hides it without hiding anything else.
		if mode != "ask" && (ev.Kind == "delta" || ev.Kind == "text") {
			if ev.Kind == "text" {
				tail = ev.Text
			} else {
				tail += ev.Text
			}
			if strings.Contains(tail, "```json") {
				return
			}
		}
		st.emit(ev.obj())
	}, runOpts{})
	if err != nil {
		s.logf("  ✗ %s\n", err.Error())
		st.emit(review.NewObj("kind", "error", "error", err.Error()))
		return
	}
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	prose := reply
	var plan, proposal any = nil, nil
	var proposalObj *review.Obj
	switch mode {
	case "instruct":
		var p *review.Obj
		prose, p = s.splitPlan(reply, text)
		plan = p
	case "propose":
		prose, proposalObj = s.splitProposal(reply, str(anchor.Get("key")))
		proposal = proposalObj
	}
	// A proposal with neither options nor a reason is not an answer. It is shown — the
	// reviewer paid for it — but nothing that empty goes into the log.
	emptyProposal := mode == "propose" && len(proposalObj.Get("variants").([]any)) == 0 && proposalObj.Get("noFixNeeded") == nil
	var request any = text
	if mode == "propose" {
		request = nil
	}
	// Persist, but never at the cost of the reply: the reviewer already paid for it, so a
	// rejected append is reported and the reply still shown.
	turn := review.NewObj("anchorKey", anchor.Get("key"), "anchor", anchor, "at", at, "kind", mode, "request", request,
		"response", prose, "steps", steps, "plan", plan, "proposal", proposal, "task", nil, "decision", nil)
	func() {
		if emptyProposal {
			s.logf("  ! not journalled: %s\n", "the model returned no options and no reason")
			return
		}
		reqID := review.NewID("n", nil)
		var events []*review.Obj
		switch mode {
		case "ask":
			events = []*review.Obj{
				review.NewObj("type", "note.added", "noteId", reqID, "by", "reviewer", "kind", "question", "anchor", anchor, "text", text),
				review.NewObj("type", "note.added", "by", "claude", "kind", "answer", "anchor", anchor, "text", prose, "steps", steps, "replyTo", reqID),
			}
		case "instruct":
			events = []*review.Obj{
				review.NewObj("type", "note.added", "noteId", reqID, "by", "reviewer", "kind", "instruction", "anchor", anchor, "text", text),
				review.NewObj("type", "note.added", "by", "claude", "kind", "report", "anchor", anchor, "text", prose, "steps", steps, "plan", plan, "replyTo", reqID),
			}
		default:
			events = []*review.Obj{
				review.NewObj("type", "note.added", "noteId", reqID, "by", "claude", "kind", "proposal", "anchor", anchor, "text", prose, "steps", steps, "proposal", proposal),
			}
		}
		if err := s.append(events, review.AppendOptions{Now: at}); err != nil {
			s.logf("  ! not journalled: %s\n", err.Error())
			return
		}
		s.mu.Lock()
		if t := s.turnForLocked(anchor.Get("key"), reqID); t != nil {
			turn = t
		}
		s.mu.Unlock()
	}()
	what := "answered"
	switch mode {
	case "instruct":
		what = "planned"
	case "propose":
		what = itoa(len(proposalObj.Get("variants").([]any))) + " option(s)"
	}
	s.logf("  ✓ %s (%d chars, %d step(s))\n", what, jsstr.Len(prose), len(steps))
	st.emit(review.NewObj("kind", "done", "turn", turn))
}

func itoa(n int) string { return str(float64(n)) }
