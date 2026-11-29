package core

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"unicode/utf16"

	"github.com/smagew/whydiff/internal/ojson"
)

// The Node scripts read agent output with JSON.parse and then poked at it with plain JS
// semantics. The Go side keeps the same values in a small, fixed vocabulary:
//
//	nil (JSON null), bool, float64, string, []any, *ojson.Object, and Undefined
//
// Objects are *ojson.Object so key order — which is observable in every file written — stays
// the JS insertion order. Numbers are float64, as in JS, so "1.0" reads back as 1 and is written
// as 1, like JSON.stringify does.

type undefinedT struct{}

// Undefined is JS undefined: a property that is not there.
var Undefined any = undefinedT{}

// ParseJSON is JSON.parse over a file's bytes read as UTF-8 (readFileSync(p, 'utf8')). Its
// error messages are V8's (Node 17), because the scripts print e.message to the user.
func ParseJSON(data []byte) (any, error) {
	p := &jparser{u: utf16.Encode([]rune(DecodeUTF8(data)))}
	p.ws()
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	p.ws()
	if p.i < len(p.u) {
		return nil, p.unexpected(p.i)
	}
	return v, nil
}

type jparser struct {
	u []uint16
	i int
}

// unexpected is V8's ReportUnexpectedToken: the message names the token class that starts at pos.
func (p *jparser) unexpected(pos int) error {
	if pos >= len(p.u) {
		return fmt.Errorf("Unexpected end of JSON input")
	}
	c := p.u[pos]
	switch {
	case c == '"':
		return fmt.Errorf("Unexpected string in JSON at position %d", pos)
	case c == '-' || (c >= '0' && c <= '9'):
		return fmt.Errorf("Unexpected number in JSON at position %d", pos)
	}
	return fmt.Errorf("Unexpected token %s in JSON at position %d", string(rune(c)), pos)
}

func (p *jparser) ws() {
	for p.i < len(p.u) {
		switch p.u[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *jparser) peek() int {
	if p.i >= len(p.u) {
		return -1
	}
	return int(p.u[p.i])
}

func (p *jparser) value() (any, error) {
	switch c := p.peek(); {
	case c == '"':
		return p.str()
	case c == '-' || (c >= '0' && c <= '9'):
		return p.num()
	case c == '{':
		return p.object()
	case c == '[':
		return p.array()
	case c == 't':
		return true, p.literal("true")
	case c == 'f':
		return false, p.literal("false")
	case c == 'n':
		return nil, p.literal("null")
	}
	return nil, p.unexpected(p.i)
}

func (p *jparser) literal(word string) error {
	for k := 0; k < len(word); k++ {
		if p.i >= len(p.u) || p.u[p.i] != uint16(word[k]) {
			return p.unexpected(p.i)
		}
		p.i++
	}
	return nil
}

func isDigit(c int) bool { return c >= '0' && c <= '9' }

func (p *jparser) num() (any, error) {
	start := p.i
	if p.peek() == '-' {
		p.i++
	}
	switch c := p.peek(); {
	case c == '0':
		p.i++
		if isDigit(p.peek()) {
			return nil, p.unexpected(p.i)
		}
	case c >= '1' && c <= '9':
		for isDigit(p.peek()) {
			p.i++
		}
	default:
		return nil, p.unexpected(p.i)
	}
	if p.peek() == '.' {
		p.i++
		if !isDigit(p.peek()) {
			return nil, p.unexpected(p.i)
		}
		for isDigit(p.peek()) {
			p.i++
		}
	}
	if c := p.peek(); c == 'e' || c == 'E' {
		p.i++
		if c := p.peek(); c == '+' || c == '-' {
			p.i++
		}
		if !isDigit(p.peek()) {
			return nil, p.unexpected(p.i)
		}
		for isDigit(p.peek()) {
			p.i++
		}
	}
	b := make([]byte, p.i-start)
	for k := range b {
		b[k] = byte(p.u[start+k])
	}
	f, _ := strconv.ParseFloat(string(b), 64) // out of range gives ±Inf, as JS does
	return f, nil
}

func hexVal(c uint16) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func (p *jparser) str() (string, error) {
	p.i++ // opening quote
	var out []uint16
	for {
		if p.i >= len(p.u) {
			return "", p.unexpected(p.i)
		}
		c := p.u[p.i]
		switch {
		case c == '"':
			p.i++
			return string(utf16.Decode(out)), nil
		case c < 0x20:
			return "", p.unexpected(p.i)
		case c == '\\':
			p.i++
			if p.i >= len(p.u) {
				return "", p.unexpected(p.i)
			}
			e := p.u[p.i]
			switch e {
			case '"', '\\', '/':
				out = append(out, e)
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'u':
				v := 0
				for k := 1; k <= 4; k++ {
					if p.i+k >= len(p.u) {
						return "", p.unexpected(p.i + k)
					}
					h := hexVal(p.u[p.i+k])
					if h < 0 {
						return "", p.unexpected(p.i + k)
					}
					v = v<<4 | h
				}
				out = append(out, uint16(v))
				p.i += 4
			default:
				return "", p.unexpected(p.i)
			}
			p.i++
		default:
			out = append(out, c)
			p.i++
		}
	}
}

func (p *jparser) object() (any, error) {
	p.i++
	o := ojson.New()
	p.ws()
	if p.peek() == '}' {
		p.i++
		return o, nil
	}
	for {
		p.ws()
		if p.peek() != '"' {
			return nil, p.unexpected(p.i)
		}
		k, err := p.str()
		if err != nil {
			return nil, err
		}
		p.ws()
		if p.peek() != ':' {
			return nil, p.unexpected(p.i)
		}
		p.i++
		p.ws()
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		SetProp(o, k, v)
		p.ws()
		switch p.peek() {
		case ',':
			p.i++
		case '}':
			p.i++
			return o, nil
		default:
			return nil, p.unexpected(p.i)
		}
	}
}

func (p *jparser) array() (any, error) {
	p.i++
	arr := []any{}
	p.ws()
	if p.peek() == ']' {
		p.i++
		return arr, nil
	}
	for {
		p.ws()
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		arr = append(arr, v)
		p.ws()
		switch p.peek() {
		case ',':
			p.i++
		case ']':
			p.i++
			return arr, nil
		default:
			return nil, p.unexpected(p.i)
		}
	}
}

// jsonable turns a value into what ojson.Marshal writes the way JSON.stringify does: -0 as 0,
// a non-finite number as null.
func jsonable(v any) any {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		if x == 0 {
			return 0.0
		}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonable(e)
		}
		return out
	}
	return v
}

// SetProp is o[k] = v. Setting undefined deletes the key: JSON.stringify skips such a key, and
// nothing in the ported scripts reads one back.
func SetProp(o *ojson.Object, k string, v any) {
	if v == Undefined {
		o.Delete(k)
		return
	}
	isNew := !o.Has(k)
	if err := o.Set(k, jsonable(v)); err != nil {
		panic("core: value not encodable: " + err.Error())
	}
	if isNew {
		if _, ok := indexKey(k); ok {
			reorderIndexKeys(o)
		}
	}
}

// indexKey reports whether k is an array index ("0", "12", not "012"), the keys JS objects
// list first, in ascending numeric order, whatever order they were set in.
func indexKey(k string) (uint64, bool) {
	if k == "" || len(k) > 10 || (len(k) > 1 && k[0] == '0') {
		return 0, false
	}
	n, err := strconv.ParseUint(k, 10, 64)
	return n, err == nil && n < 1<<32-1
}

// reorderIndexKeys puts o's array-index keys first, ascending, the rest after in insertion
// order. ojson.Object keeps plain insertion order, so the object is rebuilt.
func reorderIndexKeys(o *ojson.Object) {
	keys := o.Keys()
	var idx, rest []string
	for _, k := range keys {
		if _, ok := indexKey(k); ok {
			idx = append(idx, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.SliceStable(idx, func(i, j int) bool { a, _ := indexKey(idx[i]); b, _ := indexKey(idx[j]); return a < b })
	n := ojson.New()
	for _, k := range append(idx, rest...) {
		n.Set(k, rawValue(o.Raw(k)))
	}
	*o = *n
}

// decodeRaw turns a stored object member back into a value.
func decodeRaw(raw []byte) any {
	v, err := ParseJSON(raw)
	if err != nil {
		panic("core: stored JSON does not parse: " + err.Error())
	}
	return v
}

// Stringify is JSON.stringify(v, null, indent); indent 0 is the compact form.
func Stringify(v any, indent int) string {
	if v == Undefined {
		return "undefined" // what a template literal prints for JSON.stringify(undefined)
	}
	s, err := ojson.Stringify(jsonable(v), indent)
	if err != nil {
		panic("core: value not encodable: " + err.Error())
	}
	return s
}
