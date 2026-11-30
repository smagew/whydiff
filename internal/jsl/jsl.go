// Package jsl runs the logic the viewer and the generator share (templates/viewer-logic.mjs)
// inside the Go binary, through the goja JavaScript engine. There is one source of truth: the
// viewer ships the same file, so a translation applied here and one applied in the browser
// can never disagree.
//
// Values cross the boundary as JSON text. goja can wrap Go maps and slices directly, but a
// wrapped slice is not a JS Array (Array.isArray is false on it), and the shared code relies on
// real arrays and objects throughout.
package jsl

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/dop251/goja"

	"github.com/smagew/whydiff"
)

// exportDecl matches a top-level ES module export declaration; its name is captured.
var exportDecl = regexp.MustCompile(`(?m)^export (const|let|function\*?|class) ([A-Za-z_$][\w$]*)`)

// Module is a loaded ES module: its exported functions, callable with JSON arguments.
// A goja runtime is not safe for concurrent use, so calls are serialised.
type Module struct {
	mu      sync.Mutex
	rt      *goja.Runtime
	exports *goja.Object
}

// asScript turns a module with no imports into a script whose completion value is an object of
// its exports. viewer-logic.mjs is written that way on purpose (assemble.mjs inlines it into the
// viewer by the same rewrite).
func asScript(src string) (string, error) {
	if regexp.MustCompile(`(?m)^import\s`).MatchString(src) {
		return "", fmt.Errorf("jsl: modules with imports are not supported")
	}
	var names []string
	body := exportDecl.ReplaceAllStringFunc(src, func(m string) string {
		sm := exportDecl.FindStringSubmatch(m)
		names = append(names, sm[2])
		return sm[1] + " " + sm[2]
	})
	if strings.Contains(body, "\nexport ") || strings.HasPrefix(body, "export ") {
		return "", fmt.Errorf("jsl: an export form other than a declaration")
	}
	return "(() => {\n" + body + "\n;return {" + strings.Join(names, ", ") + "}\n})()", nil
}

// Load compiles a module from its source.
func Load(name, src string) (*Module, error) {
	script, err := asScript(src)
	if err != nil {
		return nil, err
	}
	rt := goja.New()
	v, err := rt.RunScript(name, script)
	if err != nil {
		return nil, fmt.Errorf("jsl: %s: %w", name, err)
	}
	return &Module{rt: rt, exports: v.ToObject(rt)}, nil
}

var (
	viewerOnce sync.Once
	viewer     *Module
	viewerErr  error
)

// Viewer is templates/viewer-logic.mjs as embedded in this binary, loaded once.
func Viewer() (*Module, error) {
	viewerOnce.Do(func() {
		viewer, viewerErr = Load("viewer-logic.mjs", string(whydiff.File("templates/viewer-logic.mjs")))
	})
	return viewer, viewerErr
}

// Call invokes an exported function. Each argument is marshalled to JSON and parsed in JS;
// the result comes back as JSON text ("undefined" results come back as "null").
func (m *Module) Call(fn string, args ...any) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := goja.AssertFunction(m.exports.Get(fn))
	if !ok {
		return nil, fmt.Errorf("jsl: %s is not an exported function", fn)
	}
	parse, _ := goja.AssertFunction(m.rt.Get("JSON").ToObject(m.rt).Get("parse"))
	stringify, _ := goja.AssertFunction(m.rt.Get("JSON").ToObject(m.rt).Get("stringify"))
	vals := make([]goja.Value, len(args))
	for i, a := range args {
		var raw []byte
		switch t := a.(type) {
		case json.RawMessage:
			raw = t
		default:
			b, err := json.Marshal(a)
			if err != nil {
				return nil, fmt.Errorf("jsl: %s argument %d: %w", fn, i, err)
			}
			raw = b
		}
		v, err := parse(goja.Undefined(), m.rt.ToValue(string(raw)))
		if err != nil {
			return nil, fmt.Errorf("jsl: %s argument %d: %w", fn, i, err)
		}
		vals[i] = v
	}
	res, err := f(goja.Undefined(), vals...)
	if err != nil {
		return nil, fmt.Errorf("jsl: %s: %w", fn, err)
	}
	if goja.IsUndefined(res) {
		return json.RawMessage("null"), nil
	}
	out, err := stringify(goja.Undefined(), res)
	if err != nil {
		return nil, fmt.Errorf("jsl: %s result: %w", fn, err)
	}
	return json.RawMessage(out.String()), nil
}

// CallInto calls fn and decodes its JSON result into dst.
func (m *Module) CallInto(dst any, fn string, args ...any) error {
	raw, err := m.Call(fn, args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

// Run evaluates script in the module's own runtime, with the module's exports bound to the global
// __L, and returns the completion value as JSON. It is for values that cannot cross as JSON on
// the way in — the viewer's label table holds functions, and uiTemplates must call them.
func (m *Module) Run(name, script string) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.rt.Set("__L", m.exports); err != nil {
		return nil, err
	}
	v, err := m.rt.RunScript(name, script)
	if err != nil {
		return nil, fmt.Errorf("jsl: %s: %w", name, err)
	}
	stringify, _ := goja.AssertFunction(m.rt.Get("JSON").ToObject(m.rt).Get("stringify"))
	out, err := stringify(goja.Undefined(), v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out.String()), nil
}

// Eval runs a standalone script in a fresh runtime and returns its completion value as JSON.
// translate reads the viewer's I18N table this way (the table is a JS object literal with
// functions in it, not JSON).
func Eval(name, script string) (json.RawMessage, error) {
	rt := goja.New()
	v, err := rt.RunScript(name, script)
	if err != nil {
		return nil, fmt.Errorf("jsl: %s: %w", name, err)
	}
	stringify, _ := goja.AssertFunction(rt.Get("JSON").ToObject(rt).Get("stringify"))
	out, err := stringify(goja.Undefined(), v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out.String()), nil
}
