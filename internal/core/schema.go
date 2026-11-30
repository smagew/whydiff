package core

// A minimal JSON-Schema checker for the review-map contract — exactly the keywords
// schema/review-map.schema.json uses (type, required, properties,
// additionalProperties, items, prefixItems, minItems, maxItems, enum, oneOf), with
// no dependency. Annotation keywords (description, default, examples) are ignored.
//
// Why it exists: the agents write the map, and an agent sometimes drifts from the
// format — groups with only {id, files}, ops.migrations as {name, note} objects. The
// structural checks in lib.go looked at cross-references only, so such a map passed
// as "valid" and the viewer printed "undefined" / "[object Object]". The schema is
// the contract; this makes it enforced rather than documented.

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

var (
	schemaOnce sync.Once
	schemaVal  any
)

// ReviewMapSchema is the embedded schema/review-map.schema.json, parsed once.
func ReviewMapSchema() any {
	schemaOnce.Do(func() {
		v, err := ParseJSON(whydiff.File("schema/review-map.schema.json"))
		if err != nil {
			panic("core: embedded schema does not parse: " + err.Error())
		}
		schemaVal = v
	})
	return schemaVal
}

func typeOk(v any, t string) bool {
	switch t {
	case "integer":
		f, ok := v.(float64)
		return ok && !math.IsInf(f, 0) && f == math.Trunc(f)
	case "number":
		f, ok := v.(float64)
		return ok && !math.IsInf(f, 0) && !math.IsNaN(f)
	}
	return TypeOf(v) == t
}

func show(v any) string {
	if v == Undefined {
		return "undefined"
	}
	s := Stringify(v, 0)
	if jsstr.Len(s) > 60 {
		return jsstr.Slice(s, 0, 57) + "…"
	}
	return s
}

var identKey = regexp.MustCompile(`^[A-Za-z_$][0-9A-Za-z_$]*$`)

// CheckSchema returns errors for value against schema, each prefixed with its JSON path
// ("$" at the top). A nil schema means the review-map schema.
func CheckSchema(value any, schema any) []string {
	if schema == nil {
		schema = ReviewMapSchema()
	}
	return checkSchema(value, schema, "$")
}

// sNode is one schema object, decoded once: the checker walks it for every value in a map
// with thousands of files.
type sNode struct {
	oneOf                   []*sNode
	hasOneOf                bool
	enum                    []any
	hasEnum                 bool
	typ                     string
	required                []any
	properties              map[string]*sNode
	addl                    *sNode
	minItems                any
	maxItems                any
	prefix                  []*sNode
	hasPrefix, prefixTruthy bool
	items                   *sNode
}

var (
	compiled   = map[any]*sNode{}
	compiledMu sync.Mutex
)

// compile returns nil for anything that is not an object: such a (sub)schema checks nothing.
func compile(v any) *sNode {
	o := Obj(v)
	if o == nil {
		return nil
	}
	n := &sNode{}
	get := func(k string) any { return Prop(o, k) }
	if a, ok := get("oneOf").([]any); ok {
		n.hasOneOf = true
		for _, e := range a {
			n.oneOf = append(n.oneOf, compile(e))
		}
	}
	if a, ok := get("enum").([]any); ok {
		n.hasEnum, n.enum = true, a
	}
	if t := get("type"); Truthy(t) {
		n.typ = ToString(t)
	}
	n.required = Iter(Or(get("required"), []any{}))
	if p := Obj(get("properties")); p != nil {
		n.properties = map[string]*sNode{}
		for _, e := range Entries(p) {
			if Truthy(e.V) {
				n.properties[e.K] = compile(e.V)
			}
		}
	}
	n.addl = compile(get("additionalProperties"))
	n.minItems, n.maxItems = get("minItems"), get("maxItems")
	if pi := get("prefixItems"); !Nullish(pi) {
		n.hasPrefix, n.prefixTruthy = true, Truthy(pi)
		for _, e := range Iter(pi) {
			n.prefix = append(n.prefix, compile(e))
		}
	}
	n.items = compile(get("items"))
	return n
}

func compiledSchema(schema any) *sNode {
	compiledMu.Lock()
	defer compiledMu.Unlock()
	key := any(schema)
	if o := Obj(schema); o != nil {
		key = o
	} else {
		return nil
	}
	if n, ok := compiled[key]; ok {
		return n
	}
	n := compile(schema)
	compiled[key] = n
	return n
}

func checkSchema(value any, schema any, path string) []string {
	return checkNode(value, compiledSchema(schema), path)
}

func checkNode(value any, s *sNode, path string) []string {
	var out []string
	if s == nil {
		return out
	}
	if s.hasOneOf {
		fits := 0
		tries := make([][]string, len(s.oneOf))
		for i, sub := range s.oneOf {
			tries[i] = checkNode(value, sub, path)
			if len(tries[i]) == 0 {
				fits++
			}
		}
		if fits != 1 {
			// Report the branch that came closest, so the message names the real problem.
			if fits > 0 {
				out = append(out, path+": matches more than one allowed shape")
			} else if len(tries) > 0 {
				sort.SliceStable(tries, func(i, j int) bool { return len(tries[i]) < len(tries[j]) })
				out = append(out, tries[0]...)
			}
		}
	}
	if s.hasEnum {
		hit := false
		for _, e := range s.enum {
			if StrictEq(e, value) {
				hit = true
			}
		}
		if !hit {
			names := make([]string, len(s.enum))
			for i, e := range s.enum {
				if !Nullish(e) {
					names[i] = ToString(e)
				}
			}
			out = append(out, fmt.Sprintf("%s: %s is not one of %s", path, show(value), strings.Join(names, " | ")))
		}
	}
	if s.typ != "" && !typeOk(value, s.typ) {
		out = append(out, fmt.Sprintf("%s: expected %s, got %s %s", path, s.typ, TypeOf(value), show(value)))
		return out // the rest of the keywords assume the right type
	}
	switch v := value.(type) {
	case *ojson.Object:
		for _, k := range s.required {
			ks := PropKey(k)
			if !v.Has(ks) || Nullish(Prop(v, ks)) {
				out = append(out, fmt.Sprintf(`%s: missing required "%s"`, path, ToString(k)))
			}
		}
		for _, e := range Entries(v) {
			sub, ok := s.properties[e.K]
			if !ok {
				sub = s.addl
			}
			if sub != nil {
				key := e.K
				if !identKey.MatchString(key) {
					key = Stringify(key, 0)
				}
				out = append(out, checkNode(e.V, sub, path+"."+key)...)
			}
		}
	case []any:
		if n, ok := s.minItems.(float64); ok && float64(len(v)) < n {
			out = append(out, fmt.Sprintf("%s: needs at least %s item(s), has %d", path, NumberToString(n), len(v)))
		}
		if n, ok := s.maxItems.(float64); ok && float64(len(v)) > n {
			out = append(out, fmt.Sprintf("%s: allows at most %s item(s), has %d", path, NumberToString(n), len(v)))
		}
		for i, e := range v {
			var sub *sNode
			if s.prefixTruthy {
				if i < len(s.prefix) {
					sub = s.prefix[i]
				}
			} else {
				sub = s.items
			}
			out = append(out, checkNode(e, sub, fmt.Sprintf("%s[%d]", path, i))...)
		}
	}
	return out
}
