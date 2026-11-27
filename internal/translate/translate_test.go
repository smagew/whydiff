package translate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/smagew/whydiff/internal/ojson"
)

// golden.json is captured from scripts/translate.mjs by tools/golden/translate.mjs. The Go port
// must write byte-for-byte the same files: the plan and the strings sent (todo.json, in.json),
// and the catalog after merging a reply with taken and refused entries — from an empty catalog
// and again on top of it after a section was regenerated.
type golden struct {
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

func load(t *testing.T) golden {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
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
	t.Errorf("%s differs from Node at byte %d\n got: …%.200q\nwant: …%.200q", what, i, got[lo:], want[lo:])
}

func TestPlanAndCatalogMatchNode(t *testing.T) {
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
			t.Errorf("%s: taken/refused %d/%d, Node %d/%d", c.Lang, taken, refused, c.Counts.Taken, c.Counts.Refused)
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
			t.Errorf("%s second: taken/refused %d/%d, Node %d/%d", c.Lang, taken, refused, c.Counts2.Taken, c.Counts2.Refused)
		}
		WriteCatalog(dir, cat2)
		written2, _ := os.ReadFile(CatalogPath(dir, c.Lang))
		diff(t, c.Lang+" second catalog", string(written2), c.Catalog2)

		diff(t, c.Lang+" prompt", PromptFor(c.Lang, Chunks(p.Items, Chunk)[0]), c.Prompt)
	}
}

func TestParseReplyMatchesNode(t *testing.T) {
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
			t.Errorf("parseReply(%q) = %s, Node %s", c.Reply, gotJSON, want)
		}
	}
}
