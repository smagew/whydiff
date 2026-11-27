package review

// The journal is dynamic JSON written by several writers (the served page, a terminal
// session, older and newer whydiff versions), and review.mjs handles it with plain JS
// objects: unknown fields survive, key order is preserved, a missing field is
// `undefined` (dropped when written) rather than null. Obj and Undefined model exactly
// that, so the Go projection writes byte-for-byte what JSON.stringify wrote.
//
// Values held in an Obj or a []any are: nil (JSON null), bool, float64, string, []any,
// *Obj, and Undefined (a key that exists in memory but is omitted when written — the
// `commit: val('--commit') || undefined` case).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"

	"github.com/smagew/whydiff/internal/ojson"
)

type undefinedType struct{}

// Undefined is JS `undefined`: Obj.Get returns it for a missing key; an object key holding it
// is omitted when written, an array slot holding it is written as null (as JSON.stringify does).
var Undefined any = undefinedType{}

func (undefinedType) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// nonFinite is a number JSON.parse produced that is not finite (1e999). JSON.stringify
// writes it as null; encoding/json would refuse it.
type nonFinite float64

func (nonFinite) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// Obj is a JS plain object: ordered keys, any values. Keys enumerate the way JS does —
// array-index keys ("0", "12") first in ascending order, then the rest in insertion order.
type Obj struct {
	keys []string
	vals map[string]any
}

// NewObj builds an object from alternating keys and values: NewObj("type", "task.state", "taskId", id).
func NewObj(kv ...any) *Obj {
	o := &Obj{vals: map[string]any{}}
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

// Get returns the value of key, or Undefined when the object has no such key.
func (o *Obj) Get(key string) any {
	if o == nil {
		return Undefined
	}
	if v, ok := o.vals[key]; ok {
		return v
	}
	return Undefined
}

// Has reports whether key is an own property (possibly holding Undefined).
func (o *Obj) Has(key string) bool {
	if o == nil {
		return false
	}
	_, ok := o.vals[key]
	return ok
}

// Set assigns key. An existing key keeps its position; a new key goes last.
func (o *Obj) Set(key string, v any) *Obj {
	if o.vals == nil {
		o.vals = map[string]any{}
	}
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = normalize(v)
	return o
}

// Str returns key's value when it is a string, else "".
func (o *Obj) Str(key string) string {
	s, _ := o.Get(key).(string)
	return s
}

// Obj returns key's value when it is an object, else nil.
func (o *Obj) Obj(key string) *Obj {
	x, _ := o.Get(key).(*Obj)
	return x
}

// Keys returns the own keys in JS enumeration order.
func (o *Obj) Keys() []string {
	if o == nil {
		return nil
	}
	var idx, rest []string
	for _, k := range o.keys {
		if isArrayIndex(k) {
			idx = append(idx, k)
		} else {
			rest = append(rest, k)
		}
	}
	if len(idx) == 0 {
		return append([]string(nil), o.keys...)
	}
	sort.SliceStable(idx, func(i, j int) bool {
		a, _ := strconv.ParseUint(idx[i], 10, 64)
		b, _ := strconv.ParseUint(idx[j], 10, 64)
		return a < b
	})
	return append(idx, rest...)
}

// Clone is `{ ...o }`: a shallow copy with the same keys in the same order.
func (o *Obj) Clone() *Obj {
	c := &Obj{vals: make(map[string]any, len(o.keys))}
	for _, k := range o.Keys() {
		c.Set(k, o.vals[k])
	}
	return c
}

// isArrayIndex is the JS "array index" key test: a canonical decimal below 2^32-1.
func isArrayIndex(k string) bool {
	if k == "" || len(k) > 10 || (len(k) > 1 && k[0] == '0') {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < '0' || k[i] > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(k, 10, 64)
	return err == nil && n < math.MaxUint32
}

// normalize maps Go-native values a caller may pass to Set into the JS value model.
func normalize(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case float64:
		if x == 0 {
			return float64(0) // -0 is written as 0 by JSON.stringify
		}
		return x
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []*Obj:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return v
}

// MarshalJSON writes the keys in JS order, leaving out the ones holding Undefined.
func (o *Obj) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, k := range o.Keys() {
		v := o.vals[k]
		if _, fn := v.(jsFunc); fn || v == Undefined {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		kb, err := ojson.Marshal(k)
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		vb, err := ojson.Marshal(v)
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Stringify is JSON.stringify(v, null, indent).
func Stringify(v any, indent int) string {
	s, err := ojson.Stringify(v, indent)
	if err != nil {
		panic(fmt.Sprintf("review: unmarshalable value: %v", err)) // only model values reach here
	}
	return s
}

// Parse is JSON.parse: one JSON value, objects as *Obj (key order kept, a repeated key keeps
// its first position and its last value), numbers as float64.
func Parse(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // a literal that overflows float64 is Infinity in JS, an error in encoding/json
	v, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after JSON value")
	}
	return v, nil
}

func parseValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch x := t.(type) {
	case json.Delim:
		switch x {
		case '{':
			o := &Obj{vals: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, fmt.Errorf("object key %v", kt)
				}
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				o.Set(k, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, fmt.Errorf("unexpected %v", x)
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		if math.IsInf(f, 0) {
			return nonFinite(f), nil
		}
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, err
		}
		return normalize(f), nil
	}
	return t, nil // string, bool, nil
}
