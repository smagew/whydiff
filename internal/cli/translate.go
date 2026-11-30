package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/smagew/whydiff/internal/ojson"
	"github.com/smagew/whydiff/internal/translate"
)

func init() {
	commands["translate"] = command{run: runTranslate, help: "extract|apply <review-map.json> --lang <code>: the translator agent's catalog steps"}
}

// runTranslate is the plugin path for `/whydiff translate:<lang>`: extract → translator agent →
// apply. extract writes the strings to translate (<lang>.in.json) and the plan (<lang>.todo.json);
// the agent writes <lang>.out.json; apply folds it into the catalog and removes the three.
func runTranslate(args []string) int {
	var cmd, mapArg string
	var rest []string
	if len(args) > 0 {
		cmd = args[0]
	}
	if len(args) > 1 {
		mapArg, rest = args[1], args[2:]
	}
	lang := ""
	if i := slices.Index(rest, "--lang"); i >= 0 && i+1 < len(rest) {
		lang = rest[i+1]
	}
	if (cmd != "extract" && cmd != "apply") || mapArg == "" || !translate.LangRE.MatchString(lang) {
		fmt.Fprintln(os.Stderr, "usage: whydiff translate extract|apply <review-map.json> --lang <code>")
		return 2
	}
	mapPath, _ := filepath.Abs(mapArg)
	reviewDir := filepath.Dir(mapPath)
	raw, err := os.ReadFile(mapPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !json.Valid(raw) {
		fmt.Fprintf(os.Stderr, "%s: not valid JSON\n", mapPath)
		return 1
	}
	cat := translate.ReadCatalog(reviewDir, lang)
	dir := filepath.Join(reviewDir, "translations")
	todoPath := filepath.Join(dir, lang+".todo.json")
	outPath := filepath.Join(dir, lang+".out.json")
	inPath := filepath.Join(dir, lang+".in.json")

	if cmd == "extract" {
		var m struct {
			Meta struct {
				Lang string `json:"lang"`
			} `json:"meta"`
		}
		json.Unmarshal(raw, &m)
		have := m.Meta.Lang
		if have == "" {
			have = "en"
		}
		if have == lang {
			fmt.Fprintf(os.Stderr, "the report is already in %s\n", lang)
			return 3
		}
		p, err := translate.MakePlan(raw, cat)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		os.MkdirAll(dir, 0o755)
		todo, _ := ojson.Stringify(p, 2)
		strs := ojson.New()
		for _, it := range p.Items {
			strs.Set(it.K, it.Text)
		}
		in, _ := ojson.Stringify(strs, 1)
		if err := os.WriteFile(todoPath, []byte(todo), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := os.WriteFile(inPath, []byte(in), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(p.Items) > 0 {
			fmt.Printf("translate %s: %d strings (%d interface labels) → IN %s  OUT %s\n", lang, len(p.Items), p.UI.Len(), inPath, outPath)
		} else {
			fmt.Printf("translate %s: already complete — nothing to translate\n", lang)
		}
		return 0
	}

	todoRaw, err := os.ReadFile(todoPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "run extract first: %s is missing\n", todoPath)
		return 1
	}
	var p translate.Plan
	if err := json.Unmarshal(todoRaw, &p); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if p.IDs == nil {
		p.IDs = ojson.New()
	}
	if p.UI == nil {
		p.UI = ojson.New()
	}
	var reply *ojson.Object
	if out, err := os.ReadFile(outPath); err == nil {
		reply = translate.ParseReply(string(out))
	}
	if reply == nil {
		fmt.Fprintf(os.Stderr, "no translated strings in %s\n", outPath)
		return 1
	}
	taken, refused, err := translate.MergeReply(cat, &p, reply)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := translate.WriteCatalog(reviewDir, cat); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, f := range []string{todoPath, outPath, inPath} {
		os.Remove(f)
	}
	fmt.Printf("translate %s: %d taken, %d kept in the original (missing code span or placeholder) → %s\n", lang, taken, refused, translate.CatalogPath(reviewDir, lang))
	return 0
}
