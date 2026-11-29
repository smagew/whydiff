package serve

import (
	"regexp"
	"strings"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/review"
)

// The request bodies, the model's JSON tails and the journal are dynamic JSON that serve.mjs
// handled with plain JS semantics. They are held here in the journal's value vocabulary
// (review.Parse: nil, bool, float64, string, []any, *review.Obj, review.Undefined), and these
// helpers are the few JS operators the port needs over it.

var undef = review.Undefined

// get is v?.[k] for an object, else undefined.
func get(v any, k string) any {
	if o, ok := v.(*review.Obj); ok {
		return o.Get(k)
	}
	return undef
}

func nullish(v any) bool { return v == nil || v == undef }

// truthy is JS truthiness.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x == x && x != 0
	case string:
		return x != ""
	}
	return v != undef
}

// or is `a || b`.
func or(a, b any) any {
	if truthy(a) {
		return a
	}
	return b
}

// str is String(v), what a template literal prints.
func str(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return core.NumberToString(x)
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if !nullish(e) {
				parts[i] = str(e)
			}
		}
		return strings.Join(parts, ",")
	case *review.Obj:
		return "[object Object]"
	}
	return "undefined"
}

// isObject is `v && typeof v === 'object'` (arrays included).
func isObject(v any) bool {
	switch v.(type) {
	case *review.Obj, []any:
		return true
	}
	return false
}

func isArray(v any) bool { _, ok := v.([]any); return ok }

// strictEq is === over primitives; objects compare by identity.
func strictEq(a, b any) bool {
	switch x := a.(type) {
	case nil, bool, string:
		return a == b
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case *review.Obj:
		y, ok := b.(*review.Obj)
		return ok && x == y
	}
	return a == undef && b == undef
}

// sliceArr is Array.prototype.slice(0, n) on an array.
func sliceArr(v any, n int) []any {
	a, _ := v.([]any)
	if len(a) > n {
		a = a[:n]
	}
	return append([]any{}, a...)
}

// length is v.length for a string (UTF-16 units) or an array; 0 otherwise.
func length(v any) int {
	switch x := v.(type) {
	case string:
		return jsstr.Len(x)
	case []any:
		return len(x)
	}
	return 0
}

// join is Array.prototype.join for an array value (String(v) of anything else).
func join(v any, sep string) string {
	a, ok := v.([]any)
	if !ok {
		return str(v)
	}
	parts := make([]string, len(a))
	for i, e := range a {
		if !nullish(e) {
			parts[i] = str(e)
		}
	}
	return strings.Join(parts, sep)
}

var (
	tagRe   = regexp.MustCompile(`<[^>]+>`)
	spaceRe = regexp.MustCompile(`[` + jsstr.SpaceClass + `]+`)
)

// collapse replaces each run of JS whitespace (/\s+/g) with one space; stripTags removes
// every /<[^>]+>/ tag.
func collapse(s string) string  { return spaceRe.ReplaceAllLiteralString(s, " ") }
func stripTags(s string) string { return tagRe.ReplaceAllLiteralString(s, "") }

// ellipsize cuts t to n UTF-16 units and marks the cut with an ellipsis.
func ellipsize(t string, n int) string {
	if jsstr.Len(t) > n {
		return jsstr.Slice(t, 0, n) + "…"
	}
	return t
}

// toObj is `{ ...v }` for an object (a copy), or a fresh empty object.
func toObj(v any) *review.Obj {
	if o, ok := v.(*review.Obj); ok {
		return o.Clone()
	}
	if a, ok := v.([]any); ok { // spreading an array copies its elements by index
		o := review.NewObj()
		for i, e := range a {
			o.Set(core.NumberToString(float64(i)), e)
		}
		return o
	}
	return review.NewObj()
}

// strs turns Go strings into an array value.
func strs(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}
