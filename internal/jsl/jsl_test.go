package jsl

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// The shared viewer logic run by goja returns exactly what Node returns (golden.json is captured
// by tools/golden/viewer-logic.mjs). Compared as canonical JSON: same values, same key order
// inside arrays, object keys in any order.
func TestViewerLogicMatchesNode(t *testing.T) {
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
			t.Errorf("%s: goja result differs from Node\n got: %.300s\nwant: %.300s", fn, canon(t, got), canon(t, c.Out))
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
