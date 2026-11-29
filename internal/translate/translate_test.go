package translate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/golden"
	"github.com/smagew/whydiff/internal/ojson"
)

// golden.json was captured from scripts/translate.mjs before its removal and is now the Go
// port's regression baseline. The port must write byte-for-byte the same files: the plan and
// the strings sent (todo.json, in.json), and the catalog after merging a reply with taken and
// refused entries — from an empty catalog and again on top of it after a section was
// regenerated. The plan follows the example map and the prompt embeds agents/translator.md, so
// after changing either refresh with `WHYDIFF_UPDATE_GOLDEN=1 go test ./internal/translate`
// (see internal/golden): it rebuilds every case from the example map, replies included.
type goldenFile struct {
	Cases []struct {
		Lang     string          `json:"lang"`
		Map2     json.RawMessage `json:"map2"`
		Todo     string          `json:"todo"`
		InJSON   string          `json:"inJson"`
		Reply    *ojson.Object   `json:"reply"`
		Counts   struct{ Taken, Refused int }
		Catalog  string        `json:"catalog"`
		Todo2    string        `json:"todo2"`
		Reply2   *ojson.Object `json:"reply2"`
		Counts2  struct{ Taken, Refused int }
		Catalog2 string `json:"catalog2"`
		Prompt   string `json:"prompt"`
	} `json:"cases"`
	Parsed []struct {
		Reply string          `json:"reply"`
		Out   json.RawMessage `json:"out"`
	} `json:"parsed"`
}

func load(t *testing.T) goldenFile {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) != 2 || len(g.Parsed) < 8 {
		t.Fatalf("golden is incomplete: %d cases, %d replies", len(g.Cases), len(g.Parsed))
	}
	return g
}

func exampleMap(t *testing.T) json.RawMessage {
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "rate-limit", "review-map.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func diff(t *testing.T, what, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	lo := max(0, i-80)
	t.Errorf("%s differs from the golden at byte %d\n got: …%.200q\nwant: …%.200q", what, i, got[lo:], want[lo:])
}

func TestPlanAndCatalogGolden(t *testing.T) {
	if golden.Update(t) {
		updateGolden(t)
		return
	}
	g := load(t)
	m := exampleMap(t)
	for _, c := range g.Cases {
		dir := t.TempDir()
		p, err := MakePlan(m, ReadCatalog(dir, c.Lang))
		if err != nil {
			t.Fatal(err)
		}
		todo, _ := ojson.Stringify(p, 2)
		diff(t, c.Lang+" todo.json", todo, c.Todo)
		strs := ojson.New()
		for _, it := range p.Items {
			strs.Set(it.K, it.Text)
		}
		in, _ := ojson.Stringify(strs, 1)
		diff(t, c.Lang+" in.json", in, c.InJSON)

		cat := ReadCatalog(dir, c.Lang)
		taken, refused, err := MergeReply(cat, p, c.Reply)
		if err != nil {
			t.Fatal(err)
		}
		if taken != c.Counts.Taken || refused != c.Counts.Refused {
			t.Errorf("%s: taken/refused %d/%d, golden %d/%d", c.Lang, taken, refused, c.Counts.Taken, c.Counts.Refused)
		}
		if err := WriteCatalog(dir, cat); err != nil {
			t.Fatal(err)
		}
		written, _ := os.ReadFile(CatalogPath(dir, c.Lang))
		diff(t, c.Lang+" catalog", string(written), c.Catalog)

		cat2 := ReadCatalog(dir, c.Lang)
		p2, err := MakePlan(c.Map2, cat2)
		if err != nil {
			t.Fatal(err)
		}
		todo2, _ := ojson.Stringify(p2, 2)
		diff(t, c.Lang+" second todo.json", todo2, c.Todo2)
		taken, refused, _ = MergeReply(cat2, p2, c.Reply2)
		if taken != c.Counts2.Taken || refused != c.Counts2.Refused {
			t.Errorf("%s second: taken/refused %d/%d, golden %d/%d", c.Lang, taken, refused, c.Counts2.Taken, c.Counts2.Refused)
		}
		WriteCatalog(dir, cat2)
		written2, _ := os.ReadFile(CatalogPath(dir, c.Lang))
		diff(t, c.Lang+" second catalog", string(written2), c.Catalog2)

		diff(t, c.Lang+" prompt", PromptFor(c.Lang, Chunks(p.Items, Chunk)[0]), c.Prompt)
	}
}

func TestParseReplyGolden(t *testing.T) {
	for _, c := range load(t).Parsed {
		got := ParseReply(c.Reply)
		var gotJSON string
		if got == nil {
			gotJSON = "null"
		} else {
			gotJSON, _ = ojson.Stringify(got, 0)
		}
		want, _ := ojson.Marshal(json.RawMessage(c.Out))
		if gotJSON != string(want) {
			t.Errorf("parseReply(%q) = %s, golden %s", c.Reply, gotJSON, want)
		}
	}
}

var (
	codeSpan      = regexp.MustCompile(`<code>[\s\S]*?</code>`)
	placeholderRe = regexp.MustCompile(`\{\d+\}`)
)

// goldenReply is the reply the golden merges for a plan: most strings translated, and some
// refused on purpose — a dropped <code> span, a dropped {0} placeholder, an empty string, a
// non-string — so both branches are pinned; plus a key that is in no plan.
func goldenReply(p *Plan) *ojson.Object {
	r := ojson.New()
	for i, it := range p.Items {
		switch {
		case i%7 == 3:
			r.Set(it.K, placeholderRe.ReplaceAllString(codeSpan.ReplaceAllString(it.Text, "X"), "")+" (lost)")
		case i%11 == 5:
			r.Set(it.K, "   ")
		case i%13 == 6:
			r.Set(it.K, 42)
		default:
			r.Set(it.K, "«"+it.Text+"»")
		}
	}
	r.Set("zzz", "a key that is in no plan")
	return r
}

// goldenMap2 is the example map after a regeneration: a longer intent and a new reason on the
// first group.
func goldenMap2(t *testing.T, example json.RawMessage) json.RawMessage {
	m, err := core.ParseJSON(example)
	if err != nil {
		t.Fatal(err)
	}
	o := core.Obj(m)
	core.SetProp(o, "intent", core.ToString(core.Prop(o, "intent"))+" Regenerated.")
	groups := core.ArrayCopy(core.Prop(o, "groups"))
	g0 := core.Obj(groups[0])
	core.SetProp(g0, "why", "A regenerated reason with <code>newCall()</code>.")
	groups[0] = g0
	core.SetProp(o, "groups", groups)
	return json.RawMessage(core.Stringify(o, 0))
}

func counts(taken, refused int) *ojson.Object {
	c := ojson.New()
	c.Set("taken", taken)
	c.Set("refused", refused)
	return c
}

// updateGolden rebuilds golden.json from the Go port: both language cases from the example map,
// and parseReply's verdict on each recorded reply.
func updateGolden(t *testing.T) {
	path := filepath.Join("testdata", "golden.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root ojson.Object
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	var cases []*ojson.Object
	root.Get("cases", &cases)
	m := exampleMap(t)
	for _, c := range cases {
		var lang string
		c.Get("lang", &lang)
		dir := t.TempDir()
		p, err := MakePlan(m, ReadCatalog(dir, lang))
		if err != nil {
			t.Fatal(err)
		}
		todo, _ := ojson.Stringify(p, 2)
		strs := ojson.New()
		for _, it := range p.Items {
			strs.Set(it.K, it.Text)
		}
		in, _ := ojson.Stringify(strs, 1)
		rep := goldenReply(p)
		cat := ReadCatalog(dir, lang)
		taken, refused, err := MergeReply(cat, p, rep)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteCatalog(dir, cat); err != nil {
			t.Fatal(err)
		}
		catalog, _ := os.ReadFile(CatalogPath(dir, lang))

		map2 := goldenMap2(t, m)
		cat2 := ReadCatalog(dir, lang)
		p2, err := MakePlan(map2, cat2)
		if err != nil {
			t.Fatal(err)
		}
		todo2, _ := ojson.Stringify(p2, 2)
		rep2 := ojson.New()
		for _, it := range p2.Items {
			rep2.Set(it.K, "2:"+it.Text)
		}
		taken2, refused2, err := MergeReply(cat2, p2, rep2)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteCatalog(dir, cat2); err != nil {
			t.Fatal(err)
		}
		catalog2, _ := os.ReadFile(CatalogPath(dir, lang))
		var first []Item
		if ch := Chunks(p.Items, Chunk); len(ch) > 0 {
			first = ch[0]
		}

		c.Set("map2", map2)
		c.Set("todo", todo)
		c.Set("inJson", in)
		c.Set("reply", rep)
		c.Set("counts", counts(taken, refused))
		c.Set("catalog", string(catalog))
		c.Set("todo2", todo2)
		c.Set("reply2", rep2)
		c.Set("counts2", counts(taken2, refused2))
		c.Set("catalog2", string(catalog2))
		c.Set("prompt", PromptFor(lang, first))
	}
	root.Set("cases", cases)

	var parsed []*ojson.Object
	root.Get("parsed", &parsed)
	for _, c := range parsed {
		var reply string
		c.Get("reply", &reply)
		if out := ParseReply(reply); out == nil {
			c.Set("out", nil)
		} else {
			c.Set("out", out)
		}
	}
	root.Set("parsed", parsed)
	golden.WriteJSON(t, path, &root, 1)
}
