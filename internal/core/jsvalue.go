package core

import (
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/smagew/whydiff/internal/ojson"
)

// JS operators over the value vocabulary of jsjson.go. They exist so the ported code can keep
// the Node code's shape (`x || []`, `${v}`, `o.k?.m`) without each call site re-deciding what
// JS would have done with an unexpected type in agent output.

// Prop is v[k] (and v?.[k]): an object member, an array's or string's length, else Undefined.
// Each call decodes the member afresh — fetch once and reuse in loops.
func Prop(v any, k string) any {
	switch x := v.(type) {
	case *ojson.Object:
		if raw := x.Raw(k); raw != nil {
			return decodeRaw(raw)
		}
	case []any:
		if k == "length" {
			return float64(len(x))
		}
		if i, ok := arrayIndex(k); ok && i < len(x) {
			return x[i]
		}
	case string:
		if k == "length" {
			return float64(len(utf16.Encode([]rune(x))))
		}
	}
	return Undefined
}

func arrayIndex(k string) (int, bool) {
	if k == "" || (len(k) > 1 && k[0] == '0') {
		return 0, false
	}
	n, err := strconv.Atoi(k)
	return n, err == nil && n >= 0
}

// Index is v[i] for an array or a string (one UTF-16 code unit).
func Index(v any, i int) any {
	switch x := v.(type) {
	case []any:
		if i >= 0 && i < len(x) {
			return x[i]
		}
	case string:
		u := utf16.Encode([]rune(x))
		if i >= 0 && i < len(u) {
			return string(utf16.Decode(u[i : i+1]))
		}
	}
	return Undefined
}

// Truthy is JS truthiness.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil, undefinedT:
		return false
	case bool:
		return x
	case float64:
		return x == x && x != 0
	case string:
		return x != ""
	}
	return true
}

// Or is `a || b`.
func Or(a, b any) any {
	if Truthy(a) {
		return a
	}
	return b
}

// Nullish reports `v == null` (null or undefined).
func Nullish(v any) bool { return v == nil || v == Undefined }

// ToString is String(v), what a template literal prints.
func ToString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case undefinedT:
		return "undefined"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return NumberToString(x)
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if !Nullish(e) {
				parts[i] = ToString(e)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// IsArray is Array.isArray.
func IsArray(v any) bool { _, ok := v.([]any); return ok }

// Obj returns v as an object, or nil.
func Obj(v any) *ojson.Object { o, _ := v.(*ojson.Object); return o }

// TypeOf is the checker's typeOf: JS typeof with null and array told apart.
func TypeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case undefinedT:
		return "undefined"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	}
	return "object"
}

// Keys is Object.keys(v) for the values JSON can produce (null/undefined would throw in JS;
// callers guard those, here they give no keys).
func Keys(v any) []string {
	switch x := v.(type) {
	case *ojson.Object:
		return x.Keys()
	case []any:
		out := make([]string, len(x))
		for i := range x {
			out[i] = strconv.Itoa(i)
		}
		return out
	case string:
		n := len(utf16.Encode([]rune(x)))
		out := make([]string, n)
		for i := range out {
			out[i] = strconv.Itoa(i)
		}
		return out
	}
	return nil
}

// Entry is one [key, value] pair of Object.entries.
type Entry struct {
	K string
	V any
}

// Entries is Object.entries(v).
func Entries(v any) []Entry {
	var out []Entry
	switch x := v.(type) {
	case *ojson.Object:
		for _, k := range x.Keys() {
			out = append(out, Entry{k, decodeRaw(x.Raw(k))})
		}
	default:
		for i, k := range Keys(v) {
			out = append(out, Entry{k, Index(v, i)})
		}
	}
	return out
}

// Iter is what `for (const x of v)` walks: an array's elements or a string's code points. JS
// throws a TypeError on anything else; the port skips the loop instead, and the schema check
// that runs alongside reports the wrong type.
func Iter(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case string:
		var out []any
		for _, r := range x {
			out = append(out, string(r))
		}
		return out
	}
	return nil
}

// FlatMap1 is the one-level flattening of Array.prototype.flatMap's callback result.
func FlatMap1(out []any, r any) []any {
	if a, ok := r.([]any); ok {
		return append(out, a...)
	}
	return append(out, r)
}

// StrictEq is ===.
func StrictEq(a, b any) bool {
	switch x := a.(type) {
	case nil, undefinedT, bool, string:
		return a == b
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		return ok && len(x) > 0 && len(y) > 0 && &x[0] == &y[0]
	case *ojson.Object:
		y, ok := b.(*ojson.Object)
		return ok && x == y
	}
	return false
}

// ValueKey is a map key with SameValueZero identity for primitives (what Set/Map use). Objects
// and arrays read from JSON are each distinct, so they get a key no other value shares.
func ValueKey(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case undefinedT:
		return "undefined"
	case bool:
		return "b:" + strconv.FormatBool(x)
	case float64:
		return "n:" + NumberToString(x)
	case string:
		return "s:" + x
	}
	uniq++
	return "o:" + strconv.Itoa(uniq)
}

var uniq int

// PropKey is the string a value becomes when used as a property name (obj[v]).
func PropKey(v any) string { return ToString(v) }

// Spread is `{ ...v }`: a shallow copy of an object's own members. A string spreads to its
// UTF-16 units by index and an array to its elements by index; anything else to nothing.
func Spread(v any) *ojson.Object {
	o := ojson.New()
	switch x := v.(type) {
	case *ojson.Object:
		for _, k := range x.Keys() {
			o.Set(k, rawValue(x.Raw(k)))
		}
	case []any, string:
		for _, e := range Entries(x) {
			SetProp(o, e.K, e.V)
		}
	}
	return o
}

// rawValue lets an already-encoded member be copied without decoding it.
type rawValue []byte

func (r rawValue) MarshalJSON() ([]byte, error) { return r, nil }

// ArrayCopy is `[...(v || [])]` for the arrays and strings JSON gives.
func ArrayCopy(v any) []any {
	if !Truthy(v) {
		return []any{}
	}
	return append([]any{}, Iter(v)...)
}
