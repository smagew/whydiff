package review

// The JS semantics review.mjs leans on, applied to the value model in value.go. The
// journal is read from a file anyone can edit, so a field may hold any JSON type; these
// helpers make the Go fold do what the JS fold did with such a value — including throw,
// where JS threw a TypeError (the exported functions turn that into an error).

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

func ojsonNumber(f float64) (string, error) {
	b, err := ojson.Marshal(f)
	return string(b), err
}

// TypeError is what JS would have thrown on a malformed value (reading a property of null,
// iterating a number, …). Exported functions return it as an error.
type TypeError struct{ Msg string }

func (e *TypeError) Error() string { return e.Msg }

func throw(format string, a ...any) { panic(&TypeError{fmt.Sprintf(format, a...)}) }

// catch turns a TypeError panic raised by fn into an error; any other panic propagates.
func catch(err *error) {
	if r := recover(); r != nil {
		if te, ok := r.(*TypeError); ok {
			*err = te
			return
		}
		panic(r)
	}
}

func isNullish(v any) bool { return v == nil || v == Undefined }

// truthy is JS ToBoolean.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil, undefinedType:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true // objects, arrays, ±Infinity
}

// or is `a || b`.
func or(a, b any) any {
	if truthy(a) {
		return a
	}
	return b
}

// orNull is `v || null`.
func orNull(v any) any { return or(v, nil) }

// strictEq is `===`. Objects compare by identity; two arrays are never the same array here
// (no value in the model is shared between two array slots that are compared).
func strictEq(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case undefinedType:
		return b == Undefined
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case nonFinite:
		y, ok := b.(nonFinite)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case *Obj:
		y, ok := b.(*Obj)
		return ok && x == y
	}
	return false
}

func isStr(v any, s string) bool { x, ok := v.(string); return ok && x == s }

// isObject is `v && typeof v === 'object'` — arrays count, null does not.
func isObject(v any) bool {
	switch v.(type) {
	case *Obj, []any:
		return true
	}
	return false
}

func isArray(v any) bool { _, ok := v.([]any); return ok }

// get is `v.key` (or `v[key]`): a TypeError on null/undefined, Undefined where JS finds
// nothing. Strings and arrays answer `length` and indexes.
func get(v any, key string) any {
	switch x := v.(type) {
	case nil:
		throw("Cannot read properties of null (reading '%s')", key)
	case undefinedType:
		throw("Cannot read properties of undefined (reading '%s')", key)
	case *Obj:
		if !x.Has(key) && protoNames[key] {
			return jsFunc(key)
		}
		return x.Get(key)
	case []any:
		if arrayProto[key] || protoNames[key] {
			return jsFunc(key)
		}
		if key == "length" {
			return float64(len(x))
		}
		if isArrayIndex(key) {
			if i, _ := strconv.Atoi(key); i < len(x) {
				return x[i]
			}
		}
	case string:
		if key == "length" {
			return float64(jsstr.Len(x))
		}
		if stringProto[key] || protoNames[key] {
			return jsFunc(key)
		}
		if isArrayIndex(key) {
			u := utf16.Encode([]rune(x))
			if i, _ := strconv.Atoi(key); i < len(u) {
				return string(utf16.Decode(u[i : i+1]))
			}
		}
	case float64, nonFinite:
		if numberProto[key] || protoNames[key] {
			return jsFunc(key)
		}
	case bool:
		if protoNames[key] {
			return jsFunc(key)
		}
	}
	return Undefined
}

// jsFunc is an inherited method found by a property read on a primitive or an array —
// `'x'.link`, `'x'.fixed`, `[].at` exist in JS. It is truthy, not iterable, and left out
// of JSON like undefined (written as null in an array).
type jsFunc string

func (jsFunc) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

func setOf(names string) map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(names) {
		m[n] = true
	}
	return m
}

var stringProto = setOf(`anchor at big blink bold charAt charCodeAt codePointAt concat endsWith fontcolor fontsize
	fixed includes indexOf italics lastIndexOf link localeCompare match matchAll normalize padEnd padStart repeat
	replace replaceAll search slice small split strike sub substr substring sup startsWith trim trimStart trimLeft
	trimEnd trimRight toLocaleLowerCase toLocaleUpperCase toLowerCase toUpperCase`)

var arrayProto = setOf(`at concat copyWithin fill find findIndex lastIndexOf pop push reverse shift unshift slice
	sort splice includes indexOf join keys entries values forEach filter flat flatMap map every some reduce reduceRight`)

var numberProto = setOf(`toExponential toFixed toPrecision`)

// optGet is `v?.key`.
func optGet(v any, key string) any {
	if isNullish(v) {
		return Undefined
	}
	return get(v, key)
}

// spread is `{ ...v }`: own enumerable properties of an object, the code units of a string
// as index keys, nothing for anything else.
func spread(v any) *Obj {
	switch x := v.(type) {
	case *Obj:
		return x.Clone()
	case []any:
		o := NewObj()
		for i, e := range x {
			o.Set(strconv.Itoa(i), e)
		}
		return o
	case string:
		o := NewObj()
		for i, u := range utf16.Encode([]rune(x)) {
			o.Set(strconv.Itoa(i), string(utf16.Decode([]uint16{u})))
		}
		return o
	}
	return NewObj()
}

// iterate is for-of / array spread: array elements, the code points of a string, and a
// TypeError for anything that is not iterable.
func iterate(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case string:
		out := []any{}
		for _, r := range x {
			out = append(out, string(r))
		}
		return out
	}
	throw("%s is not iterable", typeName(v))
	return nil
}

// arrayMethod is `(v || [])` followed by an Array.prototype method: arrays pass, a falsy value
// is the empty array, and anything else has no such method — a TypeError.
func arrayMethod(v any, method string) []any {
	if !truthy(v) {
		return nil
	}
	if a, ok := v.([]any); ok {
		return a
	}
	throw("%s.%s is not a function", typeName(v), method)
	return nil
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case undefinedType:
		return "undefined"
	case string:
		return "string"
	case float64, nonFinite:
		return "number"
	case bool:
		return "boolean"
	case jsFunc:
		return "function"
	}
	return "object"
}

// toStr is JS String(v) / template-literal conversion.
func toStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case undefinedType:
		return "undefined"
	case jsFunc:
		if x == "__proto__" {
			return "[object Object]"
		}
		if x == "constructor" {
			return "function Object() { [native code] }"
		}
		return "function " + string(x) + "() { [native code] }"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return numberToString(x)
	case nonFinite:
		if x > 0 {
			return "Infinity"
		}
		return "-Infinity"
	case string:
		return x
	case []any:
		return join(x, ",")
	}
	return "[object Object]"
}

// join is Array.prototype.join: null and undefined become "".
func join(a []any, sep string) string {
	parts := make([]string, len(a))
	for i, e := range a {
		if !isNullish(e) {
			parts[i] = toStr(e)
		}
	}
	return strings.Join(parts, sep)
}

// numberToString is Number.prototype.toString() for a finite number.
func numberToString(f float64) string {
	if f == 0 {
		return "0"
	}
	if math.IsNaN(f) {
		return "NaN"
	}
	if math.IsInf(f, 0) {
		if f > 0 {
			return "Infinity"
		}
		return "-Infinity"
	}
	b, _ := ojsonNumber(f)
	return b
}

// jsonStr is JSON.stringify(v) for a message ("undefined" where JSON.stringify returns undefined).
func jsonStr(v any) string {
	if v == Undefined {
		return "undefined"
	}
	return Stringify(v, 0)
}

// nonEmpty is `typeof v === 'string' && v.trim().length > 0`.
func nonEmpty(v any) bool {
	s, ok := v.(string)
	return ok && jsstr.Trim(s) != ""
}

// collapseSpace is `s.replace(/\s+/g, ' ')` with the JS whitespace set.
func collapseSpace(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		if jsstr.IsSpace(r) {
			if !in {
				b.WriteByte(' ')
			}
			in = true
			continue
		}
		in = false
		b.WriteRune(r)
	}
	return b.String()
}

// stripTags is `s.replace(/<[^>]+>/g, ”)`.
func stripTags(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '<' {
			if j := strings.IndexByte(s[i+1:], '>'); j > 0 {
				i += j + 1
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// toLower is String.prototype.toLowerCase: the simple mappings plus the two full mappings
// that differ from them — U+0130 and the final sigma.
func toLower(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i, r := range rs {
		switch {
		case r == 0x130:
			b.WriteRune('i')
			b.WriteRune(0x307)
		case r == 0x3a3:
			if finalSigma(rs, i) {
				b.WriteRune(0x3c2)
			} else {
				b.WriteRune(0x3c3)
			}
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func cased(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) }

func caseIgnorable(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk) ||
		r == '\'' || r == '.' || r == ':' || r == 0xb7 || r == 0x2019
}

// finalSigma: preceded by a cased letter and not followed by one (case-ignorables skipped).
func finalSigma(rs []rune, i int) bool {
	before := false
	for j := i - 1; j >= 0; j-- {
		if caseIgnorable(rs[j]) {
			continue
		}
		before = cased(rs[j])
		break
	}
	if !before {
		return false
	}
	for j := i + 1; j < len(rs); j++ {
		if caseIgnorable(rs[j]) {
			continue
		}
		return !cased(rs[j])
	}
	return true
}

// compare16 orders two strings by UTF-16 code units, as JS relational operators do.
func compare16(a, b string) int {
	ua, ub := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			if ua[i] < ub[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(ua) < len(ub):
		return -1
	case len(ua) > len(ub):
		return 1
	}
	return 0
}

// gte is `a >= b` on arbitrary values.
func gte(a, b any) bool {
	pa, pb := toPrimitive(a), toPrimitive(b)
	sa, aok := pa.(string)
	sb, bok := pb.(string)
	if aok && bok {
		return compare16(sa, sb) >= 0
	}
	na, nb := toNumber(pa), toNumber(pb)
	if math.IsNaN(na) || math.IsNaN(nb) {
		return false
	}
	return na >= nb
}

func toPrimitive(v any) any {
	switch v.(type) {
	case *Obj, []any:
		return toStr(v)
	}
	return v
}

func toNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case undefinedType:
		return math.NaN()
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case nonFinite:
		return float64(x)
	case string:
		s := jsstr.Trim(x)
		if s == "" {
			return 0
		}
		switch s {
		case "Infinity", "+Infinity":
			return math.Inf(1)
		case "-Infinity":
			return math.Inf(-1)
		}
		if len(s) > 2 && s[0] == '0' && strings.ContainsRune("xXoObB", rune(s[1])) {
			base := map[byte]int{'x': 16, 'X': 16, 'o': 8, 'O': 8, 'b': 2, 'B': 2}[s[1]]
			if n, err := strconv.ParseUint(s[2:], base, 64); err == nil {
				return float64(n)
			}
			return math.NaN()
		}
		for _, c := range s {
			if !strings.ContainsRune("0123456789+-.eE", c) {
				return math.NaN()
			}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil && !math.IsInf(f, 0) {
			return math.NaN()
		}
		return f
	}
	return toNumber(toPrimitive(v))
}
