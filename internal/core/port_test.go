package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smagew/whydiff/internal/ojson"
)

// Ported from tests/schema-check.mjs: the checker accepts the reference map, rejects the drift
// seen in real runs, and understands every keyword the schema uses, so a new keyword cannot be
// silently ignored.
func TestSchemaCheckCatchesDrift(t *testing.T) {
	if e := CheckSchema(exampleMap(t), nil); len(e) > 0 {
		t.Fatalf("the reference map must match the schema, got %q", e)
	}
	obj := func(v any) *ojson.Object { return v.(*ojson.Object) }
	// at returns the object at path inside m and a function that writes it back.
	firstFile := func(m *ojson.Object) (*ojson.Object, func()) {
		files := obj(Prop(m, "files"))
		k := files.Keys()[0]
		f := obj(Prop(files, k))
		return f, func() { SetProp(files, k, f); SetProp(m, "files", files) }
	}
	inArray := func(m *ojson.Object, key string, i int, edit func(o *ojson.Object)) {
		arr := Prop(m, key).([]any)
		o := obj(arr[i])
		edit(o)
		arr[i] = o
		SetProp(m, key, arr)
	}
	cases := []struct {
		label  string
		mutate func(m *ojson.Object)
		want   string
	}{
		{"nameless group", func(m *ojson.Object) { inArray(m, "groups", 0, func(g *ojson.Object) { g.Delete("name") }) }, `^\$\.groups\[0\]: missing required "name"$`},
		{"group without role", func(m *ojson.Object) { inArray(m, "groups", 0, func(g *ojson.Object) { g.Delete("role") }) }, `groups\[0\]: missing required "role"`},
		{"object migration", func(m *ojson.Object) { SetProp(m, "ops", Meta("migrations", []any{Meta("name", "a", "note", "b")})) }, `^\$\.ops\.migrations\[0\]: expected string, got object`},
		{"file without counts", func(m *ojson.Object) { f, save := firstFile(m); f.Delete("add"); save() }, `\$\.files\..*missing required "add"`},
		{"non-integer count", func(m *ojson.Object) { f, save := firstFile(m); SetProp(f, "del", 1.5); save() }, `expected integer`},
		{"edge too short", func(m *ojson.Object) { e := Prop(m, "edges").([]any); e[0] = []any{"a", "b"}; SetProp(m, "edges", e) }, `edges\[0\]: needs at least 3`},
		{"edge title not a string", func(m *ojson.Object) {
			e := Prop(m, "edges").([]any)
			first := e[0].([]any)
			e[0] = []any{first[0], first[1], 7.0}
			SetProp(m, "edges", e)
		}, `edges\[0\]\[2\]: expected string`},
		{"bad diagram kind", func(m *ojson.Object) { inArray(m, "diagrams", 0, func(d *ojson.Object) { SetProp(d, "kind", "pie") }) }, `diagrams\[0\]\.kind: "pie" is not one of`},
		{"story item of neither shape", func(m *ojson.Object) { SetProp(m, "story", []any{Meta("text", "no label")}) }, `story\[0\]`},
		{"generated id unknown", func(m *ojson.Object) { SetProp(m, "generated", []any{"nope"}) }, `generated\[0\]`},
	}
	for _, c := range cases {
		m := obj(exampleMap(t))
		c.mutate(m)
		errs := CheckSchema(m, nil)
		re := regexp.MustCompile(c.want)
		hit := false
		for _, e := range errs {
			hit = hit || re.MatchString(e)
		}
		if !hit {
			t.Errorf("%s: expected an error matching %s, got %q", c.label, c.want, errs)
		}
	}

	// Every keyword used anywhere in the schema is one the checker handles or one that only
	// annotates.
	handled := map[string]bool{"type": true, "required": true, "properties": true, "additionalProperties": true, "items": true, "prefixItems": true, "minItems": true, "maxItems": true, "enum": true, "oneOf": true}
	annotation := map[string]bool{"$schema": true, "$id": true, "title": true, "description": true, "default": true, "examples": true}
	var walk func(s any)
	unknown := map[string]bool{}
	walk = func(s any) {
		switch x := s.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case *ojson.Object:
			for _, e := range Entries(x) {
				if !handled[e.K] && !annotation[e.K] {
					unknown[e.K] = true
				}
				switch e.K {
				case "properties":
					for _, p := range Entries(e.V) {
						walk(p.V)
					}
				case "items", "additionalProperties", "prefixItems", "oneOf":
					walk(e.V)
				}
			}
		}
	}
	walk(ReviewMapSchema())
	if len(unknown) > 0 {
		t.Errorf("schema uses keyword(s) the checker does not implement: %v", unknown)
	}
}

// Ported from tests/manifest-status.mjs: every diff file's status comes from git, renames
// included, for a working-tree run AND a commit range. A rename used to reach the map as the
// literal path "src/{old => new}.ts" (git's --numstat display form).
func TestCollectManifestStatus(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+repo)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(repo, p)), 0o777)
		os.WriteFile(filepath.Join(repo, p), []byte(s), 0o666)
	}
	git("init", "-q")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "t")
	var body strings.Builder
	for i := 0; i < 30; i++ {
		body.WriteString("line " + string(rune('a'+i%26)) + "\n")
	}
	write("src/edit.ts", "a\nb\n")
	write("src/gone.ts", "x\ny\nz\n")
	write("src/old/name.ts", body.String())
	git("add", "-A")
	git("commit", "-qm", "base")
	write("src/edit.ts", "a\nb\nc\n")
	write("src/added.ts", "new\n")
	os.Remove(filepath.Join(repo, "src/gone.ts"))
	os.MkdirAll(filepath.Join(repo, "src/new"), 0o777)
	os.Rename(filepath.Join(repo, "src/old/name.ts"), filepath.Join(repo, "src/new/name.ts"))
	write("src/new/name.ts", body.String()+"one more\n")
	git("add", "src/edit.ts", "src/added.ts", "src/gone.ts", "src/old/name.ts", "src/new/name.ts")
	write("untracked.md", "u\n")
	write(".whydiff/diff.patch", "scratch\n")

	want := [][3]string{{"src/edit.ts", "modified"}, {"src/added.ts", "added"}, {"src/gone.ts", "deleted"}, {"src/new/name.ts", "renamed", "src/old/name.ts"}, {"untracked.md", "added"}}
	check := func(label string, m Manifest) {
		by := map[string]Row{}
		for _, r := range m.Rows {
			by[r.Path] = r
			if strings.ContainsAny(r.Path, "{}") || strings.Contains(r.Path, "=>") || strings.HasPrefix(r.Path, ".whydiff") {
				t.Errorf("%s: %q is not a real diff path", label, r.Path)
			}
		}
		for _, w := range want {
			r, ok := by[w[0]]
			if !ok {
				t.Errorf("%s: %s missing", label, w[0])
				continue
			}
			if r.Status != w[1] || r.IsNew != (w[1] == "added") || r.From != w[2] {
				t.Errorf("%s: %s = %+v, want status %s from %q", label, w[0], r, w[1], w[2])
			}
		}
		if len(m.Rows) != len(want) {
			t.Errorf("%s: %d rows, want %d", label, len(m.Rows), len(want))
		}
		if r := by["src/new/name.ts"]; r.Add != 1 || r.Del != 0 {
			t.Errorf("%s: a rename counts only its edit (+1/-0), got +%v/-%v", label, r.Add, r.Del)
		}
	}
	m, err := CollectManifest(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	check("working tree", m)
	if m.Totals.FilesNew != 2 || m.Totals.FilesChanged != 3 {
		t.Errorf("totals %+v", m.Totals)
	}
	os.RemoveAll(filepath.Join(repo, ".whydiff"))
	git("add", "-A")
	git("commit", "-qm", "change")
	m, err = CollectManifest(repo, "HEAD~1..HEAD")
	if err != nil {
		t.Fatal(err)
	}
	check("range HEAD~1..HEAD", m)
	if _, err := CollectManifest(repo, "no-such-ref"); err == nil || !strings.Contains(err.Error(), "Command failed: git") {
		t.Errorf("a bad ref must fail like execFileSync does, got %v", err)
	}
}
