package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/smagew/whydiff/internal/golden"
	"github.com/smagew/whydiff/internal/ojson"
	"golang.org/x/text/language"
)

// The goldens in testdata/ were captured from scripts/lib.mjs and scripts/schema-check.mjs
// (lib.json) and from Node's own ICU collation and sort (collation.json) before the Node
// scripts were removed. lib.json is now the Go port's regression baseline:
// `WHYDIFF_UPDATE_GOLDEN=1 go test ./internal/core` rewrites its outputs from Go (see
// internal/golden). collation.json is a reference for what Node's ICU did, not an output of
// this repo, so update mode leaves it alone.

func readGolden(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func canonJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(x)
	return string(out)
}

func exampleMap(t *testing.T) any {
	t.Helper()
	b, err := os.ReadFile("../../examples/rate-limit/review-map.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := ParseJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type libGolden struct {
	SchemaExample    []string `json:"schemaExample"`
	ValidateExample  []string `json:"validateExample"`
	ValidateNoSchema []string `json:"validateNoSchema"`
	Fragments        struct {
		Patch   string            `json:"patch"`
		NewFile string            `json:"newFile"`
		Paths   []string          `json:"paths"`
		Anchors map[string]string `json:"anchors"`
		Skip    []string          `json:"skip"`
		Out     json.RawMessage   `json:"out"`
	} `json:"fragments"`
}

func strs(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// libUpdate collects the outputs lib.json records, and in update mode writes those that differ
// back into the file (keeping its key order and format).
type libUpdate struct {
	on  bool
	set map[string]any // dotted path → value
}

func newLibUpdate(t *testing.T) *libUpdate {
	return &libUpdate{on: golden.Update(t), set: map[string]any{}}
}

// check compares got with want; in update mode a difference is recorded instead of failed.
func (u *libUpdate) check(t *testing.T, path string, same bool, got any, failf func()) {
	t.Helper()
	if same {
		return
	}
	if u.on {
		u.set[path] = got
		return
	}
	failf()
}

func (u *libUpdate) flush(t *testing.T) {
	t.Helper()
	if !u.on || len(u.set) == 0 {
		return
	}
	p := filepath.Join("testdata", "lib.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	v, err := ParseJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	for path, val := range u.set {
		setPath(Obj(v), strings.Split(path, "."), val)
	}
	golden.Write(t, p, []byte(Stringify(v, 1)+"\n"))
}

// setPath is o.a.b = val. A nested object read with Prop is a copy (members are stored as
// JSON), so each level is set back into its parent.
func setPath(o *ojson.Object, path []string, val any) {
	if len(path) == 1 {
		SetProp(o, path[0], val)
		return
	}
	child := Obj(Prop(o, path[0]))
	setPath(child, path[1:], val)
	SetProp(o, path[0], child)
}

func anyStrs(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

func TestLibGoldens(t *testing.T) {
	var g libGolden
	readGolden(t, "lib.json", &g)
	u := newLibUpdate(t)
	defer u.flush(t)
	ex := exampleMap(t)
	got := strs(CheckSchema(ex, nil))
	u.check(t, "schemaExample", reflect.DeepEqual(got, strs(g.SchemaExample)), anyStrs(got), func() {
		t.Errorf("checkSchema(example) = %q, golden %q", got, g.SchemaExample)
	})
	got2 := strs(ValidateStructure(ex, true))
	u.check(t, "validateExample", reflect.DeepEqual(got2, strs(g.ValidateExample)), anyStrs(got2), func() {
		t.Errorf("validateStructure(example) = %q, golden %q", got2, g.ValidateExample)
	})
	noSchema := Spread(ex)
	SetProp(noSchema, "groups", []any{Meta("id", "g", "files", []any{})})
	SetProp(noSchema, "manifest", []any{[]any{"ghost", 1.0, 0.0, "g", false}})
	got3 := strs(ValidateStructure(noSchema, false))
	u.check(t, "validateNoSchema", reflect.DeepEqual(got3, strs(g.ValidateNoSchema)), anyStrs(got3), func() {
		t.Errorf("validateStructure(schema: false) = %q,\ngolden %q", got3, g.ValidateNoSchema)
	})
}

func TestExtractFragmentsGolden(t *testing.T) {
	var g libGolden
	readGolden(t, "lib.json", &g)
	u := newLibUpdate(t)
	defer u.flush(t)
	f := g.Fragments
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "p.patch"), []byte(f.Patch), 0o666)
	os.WriteFile(filepath.Join(dir, "new.ts"), []byte(f.NewFile), 0o666)
	os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{1, 2, 0, 3}, 0o666)
	got := ExtractFragments(dir, filepath.Join(dir, "p.patch"), f.Paths, f.Anchors, f.Skip)
	asJS := map[string]any{}
	for p, fr := range got {
		asJS[p] = map[string]any{"frag": LinesJS(fr.Frag), "preview": LinesJS(fr.Preview)}
	}
	var want any
	json.Unmarshal(f.Out, &want)
	a, b := canonJSON(t, asJS), canonJSON(t, want)
	gotV, _ := ParseJSON([]byte(a))
	u.check(t, "fragments.out", a == b, gotV, func() {
		t.Errorf("extractFragments differs from the golden\n got: %s\nwant: %s", a, b)
	})
}

type collGolden struct {
	Input []string `json:"input"`
	Cases []struct {
		Env    map[string]string `json:"env"`
		Locale string            `json:"locale"`
		Order  []int             `json:"order"`
	} `json:"cases"`
	Units struct {
		Input  []string `json:"input"`
		Sorted []string `json:"sorted"`
	} `json:"units"`
}

// Locales whose ICU (CLDR 40, Node 17) collation x/text's older CLDR tables do not reproduce.
// Measured, not guessed: ru/ja/zh differ only on non-Latin scripts (ICU reorders scripts there),
// da/nb/lv also on plain ASCII paths (case-first and letter tailorings). See the port's notes.
var knownDivergent = map[string]bool{"ru-RU": true, "ja-JP": true, "zh-CN": true, "da-DK": true, "nb-NO": true, "lv-LV": true}

// rows.sort((a, b) => a[0].localeCompare(b[0])) is ICU collation in the process locale. The
// Go order must be Node's, string for string, for every locale x/text can reproduce.
func TestLocaleCompareMatchesNode(t *testing.T) {
	var g collGolden
	readGolden(t, "collation.json", &g)
	if len(g.Cases) < 10 {
		t.Fatalf("only %d collation cases", len(g.Cases))
	}
	for _, c := range g.Cases {
		env := c.Env
		tag := LocaleTag(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		want := make([]string, len(c.Order))
		for i, k := range c.Order {
			want[i] = g.Input[k]
		}
		got := append([]string(nil), g.Input...)
		cmp := NewLocaleCompare(tag)
		sort.SliceStable(got, func(i, j int) bool { return cmp(got[i], got[j]) < 0 })
		diff := 0
		first := -1
		for i := range got {
			if got[i] != want[i] {
				if first < 0 {
					first = i
				}
				diff++
			}
		}
		switch {
		case diff == 0 && knownDivergent[c.Locale]:
			t.Errorf("%v (%s): now matches Node — drop it from knownDivergent", env, c.Locale)
		case diff > 0 && knownDivergent[c.Locale]:
			t.Logf("%v (%s, tag %s): known divergence, %d of %d positions differ", env, c.Locale, tag, diff, len(got))
		case diff > 0:
			t.Errorf("%v (%s, tag %s): %d of %d positions differ, first at %d: go %q, node %q", env, c.Locale, tag, diff, len(got), first, got[first], want[first])
		}
	}
}

func TestLocaleTagFromEnv(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want language.Tag
	}{
		{map[string]string{}, language.AmericanEnglish},
		{map[string]string{"LANG": "C"}, language.AmericanEnglish},
		{map[string]string{"LANG": "POSIX"}, language.AmericanEnglish},
		{map[string]string{"LANG": "lt_LT.UTF-8"}, language.MustParse("lt-LT")},
		{map[string]string{"LANG": "de_DE.UTF-8", "LC_ALL": "fr_FR.UTF-8"}, language.MustParse("fr-FR")},
		{map[string]string{"LANG": "de_DE.UTF-8", "LC_MESSAGES": "sv_SE"}, language.MustParse("sv-SE")},
		{map[string]string{"LANG": "de_DE.UTF-8", "LC_COLLATE": "sv_SE"}, language.MustParse("de-DE")},
		{map[string]string{"LANG": "de_DE.UTF-8", "LC_ALL": ""}, language.Und}, // set-but-empty wins
		{map[string]string{"LANG": "sr_RS@latin"}, language.MustParse("sr-RS")},
	}
	for _, c := range cases {
		got := LocaleTag(func(k string) (string, bool) { v, ok := c.env[k]; return v, ok })
		if got != c.want {
			t.Errorf("LocaleTag(%v) = %s, want %s", c.env, got, c.want)
		}
	}
}

func TestSortUTF16MatchesNode(t *testing.T) {
	var g collGolden
	readGolden(t, "collation.json", &g)
	got := append([]string(nil), g.Units.Input...)
	SortUTF16(got)
	if !reflect.DeepEqual(got, g.Units.Sorted) {
		t.Errorf("sort() = %q, Node %q", got, g.Units.Sorted)
	}
	// The case that tells code-unit order from byte order.
	if !LessUTF16("😀", "￿") {
		t.Error("an astral character (surrogates D83D…) must sort before U+FFFF, as in JS")
	}
}

func TestParseJSONRoundTripsLikeNode(t *testing.T) {
	cases := map[string]string{
		`{"b":1,"a":[1.0,2.50,-0,1e21,1e-7,123456789012345678901],"b":2}`: `{"b":2,"a":[1,2.5,0,1e+21,1e-7,123456789012345680000]}`,
		`"<a&b> \/"`:               "\"<a&b> /\"",
		`{"x":"😀"}`:                `{"x":"😀"}`,
		`[true,false,null,{}, []]`: `[true,false,null,{},[]]`,
	}
	for in, want := range cases {
		v, err := ParseJSON([]byte(in))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := Stringify(v, 0); got != want {
			t.Errorf("JSON.stringify(JSON.parse(%s)) = %s, want %s", in, got, want)
		}
	}
	if got := Stringify(Meta("a", []any{}, "b", Meta(), "c", []any{1.0, Meta("d", "e")}), 1); got != "{\n \"a\": [],\n \"b\": {},\n \"c\": [\n  1,\n  {\n   \"d\": \"e\"\n  }\n ]\n}" {
		t.Errorf("indented form differs from JSON.stringify(v, null, 1):\n%s", got)
	}
}

func TestNumbersLikeJS(t *testing.T) {
	for x, want := range map[float64]string{0.25: "0.3", 0.35: "0.3", 1.25: "1.3", 22: "22.0", 0.05: "0.1", 2.45: "2.5", -0.25: "-0.3", 1e21: "1e+21"} {
		if got := ToFixed(x, 1); got != want {
			t.Errorf("(%v).toFixed(1) = %s, want %s", x, got, want)
		}
	}
	for x, want := range map[float64]string{100: "100", 1.5: "1.5", 1e21: "1e+21", 1.5e-7: "1.5e-7", 0.000001: "0.000001", -0.0: "0", 123456789012345680000: "123456789012345680000"} {
		if got := NumberToString(x); got != want {
			t.Errorf("String(%v) = %s, want %s", x, got, want)
		}
	}
	for x, want := range map[float64]float64{0.5: 1, 1.5: 2, 2.5: 3, -0.5: 0, -1.5: -1, 0.49999999999999994: 0} {
		if got := Round(x); got != want {
			t.Errorf("Math.round(%v) = %v, want %v", x, got, want)
		}
	}
	for s, want := range map[string]float64{"": 0, " 12 ": 12, "0x10": 16, "1e3": 1000, "+5": 5, ".5": 0.5, "5.": 5} {
		if got := ParseNumber(s); got != want {
			t.Errorf("Number(%q) = %v, want %v", s, got, want)
		}
	}
	for _, s := range []string{"abc", "1_000", "inf", "-0x10", "0x", "1e", "NaN"} {
		if got := ParseNumber(s); got == got {
			t.Errorf("Number(%q) = %v, want NaN", s, got)
		}
	}
}

func TestDecodeUTF8LikeWHATWG(t *testing.T) {
	// One U+FFFD per maximal invalid subsequence: E2 82 is one, a stray 80 is one, FF is one.
	in := []byte{'a', 0xe2, 0x82, 'b', 0x80, 0xff, 0xf0, 0x9f, 0x98}
	if got, want := DecodeUTF8(in), "a�b���"; got != want {
		t.Errorf("DecodeUTF8 = %q, want %q", got, want)
	}
	if got := DecodeUTF8([]byte{0xed, 0xa0, 0x80}); got != "���" { // a surrogate is never valid
		t.Errorf("encoded surrogate = %q", got)
	}
}

func TestBadJSONMessagesAreV8s(t *testing.T) {
	cases := map[string]string{
		``:              "Unexpected end of JSON input",
		`{"a" 1}`:       "Unexpected number in JSON at position 5",
		`[1,]`:          "Unexpected token ] in JSON at position 3",
		`{"a":"`:        "Unexpected end of JSON input",
		`{} {`:          "Unexpected token { in JSON at position 3",
		`{"a":1 "b":2}`: "Unexpected string in JSON at position 7",
	}
	for in, want := range cases {
		_, err := ParseJSON([]byte(in))
		if err == nil || err.Error() != want {
			t.Errorf("JSON.parse(%q): %v, want %q", in, err, want)
		}
	}
	if !bytes.Equal([]byte(ToUTF8Output("ok")), []byte("ok")) {
		t.Error("ToUTF8Output must leave valid text alone")
	}
}
