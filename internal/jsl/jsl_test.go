package jsl

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smagew/whydiff/internal/golden"
)

// The shared viewer logic run by goja returns exactly what golden.json records. The golden was
// captured by running templates/viewer-logic.mjs in Node before the Node capture scripts were
// removed; it is now the regression baseline. Compared as canonical JSON: same values, same
// order inside arrays, object keys in any order. After changing viewer-logic.mjs or the example
// map, `WHYDIFF_UPDATE_GOLDEN=1 go test ./internal/jsl` rebuilds it (see internal/golden).
func TestViewerLogicGolden(t *testing.T) {
	if golden.Update(t) {
		updateViewerLogicGolden(t)
		return
	}
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]struct {
		Args []json.RawMessage `json:"args"`
		Out  json.RawMessage   `json:"out"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 6 {
		t.Fatalf("golden has %d cases, want at least 6", len(cases))
	}
	m, err := Viewer()
	if err != nil {
		t.Fatal(err)
	}
	for fn, c := range cases {
		args := make([]any, len(c.Args))
		for i, a := range c.Args {
			args[i] = a
		}
		got, err := m.Call(fn, args...)
		if err != nil {
			t.Errorf("%s: %v", fn, err)
			continue
		}
		if !bytes.Equal(canon(t, got), canon(t, c.Out)) {
			t.Errorf("%s: goja result differs from the golden\n got: %.300s\nwant: %.300s", fn, canon(t, got), canon(t, c.Out))
		}
	}
}

func canon(t *testing.T, b []byte) []byte {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(v) // map keys sorted
	return out
}

func TestAsScriptRejectsImports(t *testing.T) {
	if _, err := asScript("import x from 'y'\nexport const a = 1"); err == nil {
		t.Fatal("a module with imports must be refused, not silently mis-run")
	}
}

// goldenCases builds the golden's cases from the example map in the viewer logic's own
// runtime, exactly as the Node capture did: a catalog translating every other string
// (upper-cased outside code spans), and each function's arguments and result.
const goldenCases = `
const L = __L
const rm = __RM__
const strings = L.translatableStrings(rm)
const catalog = {}
strings.forEach(({ id, text }, i) => { if (i % 2 === 0) catalog[id] = { src: text, text: text.replace(/(^|<\/code>)([^<]*)/g, (_, a, b) => a + b.toUpperCase()) } })
const cases = {
  translatableStrings: { args: [rm], out: strings },
  applyTranslation: { args: [rm, catalog], out: L.applyTranslation(rm, catalog) },
  untranslated: { args: [rm, catalog], out: L.untranslated(rm, catalog) },
  normalizeMap: { args: [rm], out: L.normalizeMap(JSON.parse(JSON.stringify(rm))) },
  buildFileTree: { args: [Object.keys(rm.files)], out: L.buildFileTree(Object.keys(rm.files)) },
  acceptTranslation: { args: ['use <code>retry()</code> here', 'используй <code>retry()</code> тут'], out: L.acceptTranslation('use <code>retry()</code> here', 'используй <code>retry()</code> тут') },
}
if (rm.storyboard) cases.storyboardMermaid = { args: [rm.storyboard], out: L.storyboardMermaid(rm.storyboard) }
cases
`

func updateViewerLogicGolden(t *testing.T) {
	rm, err := os.ReadFile(filepath.Join("..", "..", "examples", "rate-limit", "review-map.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := Viewer()
	if err != nil {
		t.Fatal(err)
	}
	out, err := m.Run("golden-cases.js", strings.Replace(goldenCases, "__RM__", string(rm), 1))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := json.Indent(&b, out, "", " "); err != nil {
		t.Fatal(err)
	}
	golden.Write(t, filepath.Join("testdata", "golden.json"), append(b.Bytes(), '\n'))
}
