// Package golden is the one update switch shared by every golden test in the repo.
//
// The goldens under each package's testdata/ were first captured from the Node scripts the Go
// port replaced; those scripts are gone, so the Go implementation is now the source of truth
// and the committed goldens are its regression baseline. When a change is deliberate (an edit
// to templates/viewer.html, viewer-logic.mjs, storyboard-icons.json, an agent prompt, or Go
// behaviour), refresh them with
//
//	WHYDIFF_UPDATE_GOLDEN=1 go test ./...
//
// review the diff of testdata/, and run `go test ./...` again: it compares as usual. Each test
// rewrites only the entries that differ, in the file's own format and with its own masks, so an
// update over unchanged code leaves every golden byte for byte as it was.
//
// Update mode refuses to run under CI (CI set): a CI job that rewrote its goldens would pass
// whatever the code did.
package golden

import (
	"bytes"
	"os"
	"testing"

	"github.com/smagew/whydiff/internal/ojson"
)

// Env is the variable that turns update mode on.
const Env = "WHYDIFF_UPDATE_GOLDEN"

// Update reports whether this run rewrites goldens instead of comparing against them. It fails
// the test when update mode is asked for under CI.
func Update(t testing.TB) bool {
	t.Helper()
	if v := os.Getenv(Env); v == "" || v == "0" || v == "false" {
		return false
	}
	if ci := os.Getenv("CI"); ci != "" && ci != "0" && ci != "false" {
		t.Fatalf("%s is set under CI=%s: goldens are rewritten only on a developer machine, never in CI (a CI run that rewrote them would pass whatever the code did)", Env, ci)
	}
	return true
}

// Write replaces path with data when its content differs, and logs that it did.
func Write(t testing.TB, path string, data []byte) {
	t.Helper()
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("golden: %v", err)
	}
	t.Logf("golden updated: %s", path)
}

// WriteJSON writes v as JSON.stringify(v, null, indent) + "\n", the format the goldens were
// captured in (indent 0 = compact).
func WriteJSON(t testing.TB, path string, v any, indent int) {
	t.Helper()
	s, err := ojson.Stringify(v, indent)
	if err != nil {
		t.Fatalf("golden: %s: %v", path, err)
	}
	Write(t, path, []byte(s+"\n"))
}
