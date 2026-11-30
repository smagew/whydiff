package serve

import (
	"os"
	"regexp"
	"strings"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/review"
)

func jsSlice(s string, start, end int) string { return jsstr.Slice(s, start, end) }

// fenceRe is /\n?```json\s*([\s\S]*?)```\s*$/ — the machine-readable tail, split off the prose
// the reviewer reads. A model that ignored the format costs the structured fields, not the
// reply. \s is the JS whitespace class; $ (no m flag) is the end of the text.
var fenceRe = regexp.MustCompile("\\n?```json[" + jsstr.SpaceClass + "]*((?s:.)*?)```[" + jsstr.SpaceClass + "]*$")

// tailJSON splits a reply into its prose and its trailing fenced json (raw is undefined when
// there is none or it does not parse — JSON.parse failures are swallowed).
func tailJSON(text string) (prose string, raw any) {
	m := fenceRe.FindStringSubmatchIndex(text)
	if m == nil {
		return jsstr.Trim(text), nil
	}
	raw = nil
	if _, err := core.ParseJSON([]byte(text[m[2]:m[3]])); err == nil {
		raw, _ = review.Parse([]byte(text[m[2]:m[3]]))
	}
	prose = jsstr.Trim(text[:m[0]])
	if prose == "" {
		prose = jsstr.Trim(text)
	}
	return prose, raw
}

func manual() *review.Obj {
	return review.NewObj("type", "manual", "what", "the reviewer checks the change")
}

var variantKinds = []string{"local", "root", "document"}

// offersForKeys: a `story`/`finding` criterion is only worth anything if it names a key
// something can re-check. A first live run had the model answer with the story's prose
// instead, which reads fine and verifies nothing — so the prompt is given the actual menu of
// keys, and whatever comes back is matched against it. The map is re-read every time, as
// serve.mjs did (a Generate may have added findings).
func (s *Server) offersForKeys() []*review.Obj {
	data, err := os.ReadFile(s.mapPath)
	if err != nil {
		return nil
	}
	rm, err := review.Parse(data)
	if err != nil {
		return nil
	}
	all, err := review.AnchorOffers(rm)
	if err != nil {
		return nil
	}
	var out []*review.Obj
	for _, o := range all {
		k := o.Get("kind")
		if strictEq(k, "story") || strictEq(k, "finding") || strictEq(k, "gap") {
			out = append(out, o)
		}
	}
	return out
}

func (s *Server) keyMenu() string {
	offers := s.offersForKeys()
	if len(offers) == 0 {
		return ""
	}
	rows := make([]string, len(offers))
	for i, o := range offers {
		rows[i] = "  " + str(o.Get("key")) + " — " + jsSlice(collapse(stripTags(str(o.Get("text")))), 0, 90)
	}
	return "Keys you may use in an acceptance criterion (use the key exactly, never its wording):\n" + strings.Join(rows, "\n")
}

func flat(v any) string {
	return toLowerJS(jsstr.Trim(collapse(stripTags(str(or(v, ""))))))
}

// toLowerJS is String.prototype.toLowerCase for the common case (Go's per-rune mapping).
func toLowerJS(s string) string { return strings.ToLower(s) }

func (s *Server) fixAcceptance(acc any) any {
	if !truthy(get(acc, "type")) {
		return manual()
	}
	t := get(acc, "type")
	if !strictEq(t, "story") && !strictEq(t, "finding") {
		return acc
	}
	offers := s.offersForKeys()
	key := jsstr.Trim(str(or(get(acc, "key"), "")))
	for _, o := range offers {
		if strictEq(o.Get("key"), key) {
			return acc
		}
	}
	// The model answered with the wording; find the key that wording belongs to.
	for _, o := range offers {
		ft := flat(o.Get("text"))
		if ft != "" && (strings.Contains(flat(key), ft) || strings.Contains(ft, flat(key))) {
			out := toObj(acc)
			kind := o.Get("kind")
			if strictEq(kind, "gap") {
				kind = "finding"
			}
			out.Set("type", kind)
			out.Set("key", o.Get("key"))
			return out
		}
	}
	// Nothing to re-check: say so, rather than storing a criterion no pass can close.
	what := key
	if what == "" {
		what = "the reviewer checks the change"
	}
	return review.NewObj("type", "manual", "what", what)
}

// splitProposal is normalised here so the journal can insist on a typed criterion without a
// sloppy reply costing the reviewer the whole proposal they just paid for.
func (s *Server) splitProposal(text, finding string) (string, *review.Obj) {
	prose, raw := tailJSON(text)
	seen := map[string]bool{}
	variants := []any{}
	vs, _ := get(raw, "variants").([]any)
	for _, v := range vs {
		kind, _ := get(v, "kind").(string)
		ok := false
		for _, k := range variantKinds {
			ok = ok || kind == k && strictEq(get(v, "kind"), k)
		}
		if !ok || jsstr.Trim(str(or(get(v, "what"), ""))) == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		if len(variants) == 3 {
			continue
		}
		what := jsstr.Trim(str(get(v, "what")))
		blast := []any{}
		if b := get(v, "blast"); isArray(b) {
			blast = sliceArr(b, 20)
		}
		var acceptance any
		if truthy(get(get(v, "acceptance"), "type")) {
			acceptance = s.fixAcceptance(get(v, "acceptance"))
		} else {
			acceptance = review.NewObj("type", "manual", "what", "the reviewer checks: "+jsSlice(what, 0, 120))
		}
		variants = append(variants, review.NewObj(
			"kind", kind, "what", what,
			"cost", jsstr.Trim(str(or(get(v, "cost"), ""))), "risk", jsstr.Trim(str(or(get(v, "risk"), ""))),
			"blast", blast, "acceptance", acceptance,
		))
	}
	var noFix any = nil
	if nf, ok := get(raw, "noFixNeeded").(string); ok && len(variants) == 0 && jsstr.Trim(nf) != "" {
		noFix = jsstr.Trim(nf)
	}
	return prose, review.NewObj("finding", finding, "variants", variants, "noFixNeeded", noFix)
}

func (s *Server) splitPlan(text, instruction string) (string, *review.Obj) {
	prose, raw := tailJSON(text)
	var acc any = manual()
	if a := get(raw, "acceptance"); truthy(a) && isObject(a) && truthy(get(a, "type")) {
		acc = a
	}
	spec := jsstr.Trim(str(or(get(raw, "spec"), instruction)))
	if spec == "" {
		spec = instruction
	}
	arr := func(k string, n int) []any {
		if v := get(raw, k); isArray(v) {
			return sliceArr(v, n)
		}
		return []any{}
	}
	return prose, review.NewObj(
		"spec", spec,
		"acceptance", s.fixAcceptance(acc),
		"files", arr("files", 40),
		"risks", arr("risks", 10),
		"questions", arr("questions", 10),
	)
}
