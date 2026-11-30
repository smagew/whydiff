// Package ojson reads and writes JSON the way the Node generator did, so files written by the Go
// binary are byte-for-byte what JSON.stringify wrote:
//
//   - Object keys keep their insertion order (Go maps sort them). Object is an ordered map.
//   - No HTML escaping: JSON.stringify leaves <, > and & alone; encoding/json turns them into
//     <… by default.
//   - U+2028 and U+2029 are written raw, as JSON.stringify does; encoding/json always escapes
//     them.
//
// Integer-like keys ("0", "12") are the one place JS objects do not keep insertion order (they
// sort first, ascending). No map whydiff writes uses such keys; Object does not emulate it.
package ojson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Object is a JSON object that remembers the order its keys were first set in.
type Object struct {
	keys []string
	vals map[string]json.RawMessage
}

// New returns an empty object.
func New() *Object { return &Object{vals: map[string]json.RawMessage{}} }

// Len is the number of keys.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Keys returns the keys in order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return append([]string(nil), o.keys...)
}

// Has reports whether key is set.
func (o *Object) Has(key string) bool {
	if o == nil {
		return false
	}
	_, ok := o.vals[key]
	return ok
}

// Raw returns the raw JSON of key, or nil.
func (o *Object) Raw(key string) json.RawMessage {
	if o == nil {
		return nil
	}
	return o.vals[key]
}

// Get decodes key into dst; it reports whether the key was present.
func (o *Object) Get(key string, dst any) (bool, error) {
	raw := o.Raw(key)
	if raw == nil {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

// Set sets key to v. An existing key keeps its position, a new one goes last — the way
// assigning to a JS object property behaves.
func (o *Object) Set(key string, v any) error {
	raw, err := Marshal(v)
	if err != nil {
		return err
	}
	if o.vals == nil {
		o.vals = map[string]json.RawMessage{}
	}
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = raw
	return nil
}

// Delete removes key.
func (o *Object) Delete(key string) {
	if !o.Has(key) {
		return
	}
	delete(o.vals, key)
	for i, k := range o.keys {
		if k == key {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

// MarshalJSON writes the keys in order.
func (o *Object) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, err := Marshal(k)
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON reads an object keeping its key order. A repeated key keeps its first position
// and its last value, as JSON.parse does.
func (o *Object) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return errors.New("ojson: not an object")
	}
	*o = Object{vals: map[string]json.RawMessage{}}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		k, ok := kt.(string)
		if !ok {
			return fmt.Errorf("ojson: object key %v", kt)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		if _, seen := o.vals[k]; !seen {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = append(json.RawMessage(nil), raw...)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("ojson: trailing data after object")
	}
	return nil
}

// Marshal is JSON.stringify(v): compact, no HTML escaping, U+2028/2029 raw.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return unescapeLineSeps(bytes.TrimSuffix(b.Bytes(), []byte("\n"))), nil
}

// Stringify is JSON.stringify(v, null, indent) for an indent of spaces (0 = compact).
func Stringify(v any, indent int) (string, error) {
	raw, err := Marshal(v)
	if err != nil {
		return "", err
	}
	if indent <= 0 {
		return string(raw), nil
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", strings.Repeat(" ", indent)); err != nil {
		return "", err
	}
	return string(unescapeLineSeps(b.Bytes())), nil
}

// unescapeLineSeps turns the U+2028 and U+2029 escapes encoding/json always writes back into the
// raw characters, leaving a literal backslash followed by "u2028" (an escaped backslash) alone.
func unescapeLineSeps(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u202`)) {
		return b
	}
	var out bytes.Buffer
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && i+5 < len(b) && b[i+1] == 'u' && b[i+2] == '2' && b[i+3] == '0' && b[i+4] == '2' && (b[i+5] == '8' || b[i+5] == '9') {
			if b[i+5] == '8' {
				out.WriteRune(0x2028)
			} else {
				out.WriteRune(0x2029)
			}
			i += 5
			continue
		}
		if b[i] == '\\' && i+1 < len(b) { // any other escape: copy both bytes, so "\\u2028" stays
			out.WriteByte(b[i])
			out.WriteByte(b[i+1])
			i++
			continue
		}
		out.WriteByte(b[i])
	}
	return out.Bytes()
}
