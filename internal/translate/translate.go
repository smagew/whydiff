// Package translate is the deterministic half of translating a finished change map into another
// language. The model only ever sees a flat list of reader-facing strings (translatableStrings in
// templates/viewer-logic.mjs) and returns the same list translated; this package plans that
// list, checks what comes back, and keeps the result as a catalog beside the map:
//
//	.whydiff/translations/<lang>.json  { lang, strings: { <id>: { src, text } }, ui }
//
// The map itself is never rewritten. assemble embeds every catalog, and the viewer lays the
// chosen one over the map at load. A string whose source changed since (a section regenerated)
// is simply untranslated again, so an update pays only for it.
//
// Used by serve (/api/translate) and, for the plugin's `/whydiff translate:<lang>`, by the
// `whydiff translate extract|apply` command around the translator agent.
package translate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/jsl"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

// LangRE is a BCP-47 tag (the same rule run applies to --lang).
var LangRE = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// BuiltinUI are the languages the viewer has its own label table for; any other gets its labels
// translated.
var BuiltinUI = map[string]bool{"en": true, "ru": true}

// Chunk is the number of strings per model call: small enough that one reply never runs long,
// large enough that a typical map (~100–300 strings) is a few calls.
const Chunk = 80

// Entry is one translated string of a catalog. Kept marks a translation that was refused (a code
// span or the diff marker lost) and recorded as the original, so an update does not pay to send
// it again.
type Entry struct {
	Src  string `json:"src"`
	Text string `json:"text"`
	Kept bool   `json:"kept,omitempty"`
}

// Catalog is translations/<lang>.json. Strings maps a string id to an Entry, in the order they
// were first translated; UI maps a viewer label id to its text (nil = none yet).
type Catalog struct {
	Lang    string        `json:"lang"`
	Strings *ojson.Object `json:"strings"`
	UI      *ojson.Object `json:"ui"`
}

// CatalogPath is where a language's catalog lives.
func CatalogPath(reviewDir, lang string) string {
	return filepath.Join(reviewDir, "translations", lang+".json")
}

// ReadCatalog reads a catalog; a missing or unreadable one is empty.
func ReadCatalog(reviewDir, lang string) *Catalog {
	cat := &Catalog{Lang: lang, Strings: ojson.New()}
	raw, err := os.ReadFile(CatalogPath(reviewDir, lang))
	if err != nil {
		return cat
	}
	var c struct {
		Strings json.RawMessage `json:"strings"`
		UI      json.RawMessage `json:"ui"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return cat
	}
	var s, u ojson.Object
	if json.Unmarshal(c.Strings, &s) == nil {
		cat.Strings = &s
	}
	if json.Unmarshal(c.UI, &u) == nil {
		cat.UI = &u
	}
	return cat
}

// WriteCatalog writes a catalog, as JSON.stringify(cat, null, 2) did.
func WriteCatalog(reviewDir string, cat *Catalog) error {
	if err := os.MkdirAll(filepath.Join(reviewDir, "translations"), 0o755); err != nil {
		return err
	}
	s, err := ojson.Stringify(cat, 2)
	if err != nil {
		return err
	}
	return os.WriteFile(CatalogPath(reviewDir, cat.Lang), []byte(s), 0o644)
}

var (
	uiOnce sync.Once
	uiTpl  *ojson.Object
	uiErr  error
)

// ViewerUITemplates is the viewer's English label table as templates (label id → text with {0}
// placeholders), read out of the embedded viewer.html. The table is code — some labels are
// functions of a count — so it is evaluated by goja; only `ruN` is referenced from outside it.
func ViewerUITemplates() (*ojson.Object, error) {
	uiOnce.Do(func() {
		html := string(whydiff.File("templates/viewer.html"))
		start := strings.Index(html, "const I18N = {")
		end := -1
		if start >= 0 {
			if i := strings.Index(html[start:], "\n}\n"); i >= 0 {
				end = start + i
			}
		}
		if start < 0 || end < 0 {
			uiErr = fmt.Errorf("viewer.html: the I18N table was not found")
			return
		}
		m, err := jsl.Viewer()
		if err != nil {
			uiErr = err
			return
		}
		raw, err := m.Run("viewer-i18n", "(() => { function ruN(n, a, b, c) { return c } "+html[start:end+2]+"; return __L.uiTemplates(I18N.en) })()")
		if err != nil {
			uiErr = err
			return
		}
		var o ojson.Object
		if uiErr = json.Unmarshal(raw, &o); uiErr == nil {
			uiTpl = &o
		}
	})
	return uiTpl, uiErr
}

// Item is one string sent to the translator, under a short key.
type Item struct {
	K    string `json:"k"`
	Text string `json:"text"`
}

// Plan is what a run must translate: the items, which string ids each "s<n>" key stands for,
// and which viewer label each "u<n>" key stands for. Written as translations/<lang>.todo.json.
type Plan struct {
	Lang  string        `json:"lang"`
	Items []Item        `json:"items"`
	IDs   *ojson.Object `json:"ids"`
	UI    *ojson.Object `json:"ui"`
}

func (p *Plan) src(k string) (string, bool) {
	for _, it := range p.Items {
		if it.K == k {
			return it.Text, true
		}
	}
	return "", false
}

// MakePlan is what a run must translate: the map's strings the catalog lacks, deduplicated (the
// same text is sent once), plus the viewer's labels when the language has no table of its own and
// the catalog has not covered them yet. Short keys keep the prompt small.
func MakePlan(mapJSON json.RawMessage, cat *Catalog) (*Plan, error) {
	m, err := jsl.Viewer()
	if err != nil {
		return nil, err
	}
	var todo []struct{ ID, Text string }
	if err := m.CallInto(&todo, "untranslated", mapJSON, cat.Strings); err != nil {
		return nil, err
	}
	var order []string
	byText := map[string][]string{}
	for _, t := range todo {
		if _, ok := byText[t.Text]; !ok {
			order = append(order, t.Text)
		}
		byText[t.Text] = append(byText[t.Text], t.ID)
	}
	p := &Plan{Lang: cat.Lang, Items: []Item{}, IDs: ojson.New(), UI: ojson.New()}
	for _, text := range order {
		k := fmt.Sprintf("s%d", len(p.Items))
		p.Items = append(p.Items, Item{k, text})
		p.IDs.Set(k, byText[text])
	}
	if !BuiltinUI[cat.Lang] {
		tpl, err := ViewerUITemplates()
		if err != nil {
			return nil, err
		}
		n := 0
		for _, id := range tpl.Keys() {
			var text string
			tpl.Get(id, &text)
			var done string
			if cat.UI != nil {
				if ok, _ := cat.UI.Get(id, &done); ok && jsstr.Trim(done) != "" {
					continue
				}
			}
			k := fmt.Sprintf("u%d", n)
			n++
			p.Items = append(p.Items, Item{k, text})
			p.UI.Set(k, id)
		}
	}
	return p, nil
}

// Chunks splits items into batches of size.
func Chunks(items []Item, size int) [][]Item {
	var out [][]Item
	for i := 0; i < len(items); i += size {
		out = append(out, items[i:min(i+size, len(items))])
	}
	return out
}

var frontMatter = regexp.MustCompile(`^---(?s:.)*?\n---\n`)

// PromptFor is the instructions for one batch: the translator agent's own text, the target
// language, and the batch as a JSON object. The reply must be one JSON object with the same keys.
func PromptFor(lang string, batch []Item) string {
	md := jsstr.Trim(frontMatter.ReplaceAllString(string(whydiff.File("agents/translator.md")), ""))
	obj := ojson.New()
	for _, it := range batch {
		obj.Set(it.K, it.Text)
	}
	js, _ := ojson.Stringify(obj, 1)
	return md + "\n\nTARGET_LANGUAGE: " + lang + "\n\nSTRINGS:\n```json\n" + js + "\n```\n\nReply with NOTHING but one fenced json block holding the same keys, each value translated."
}

var fence = regexp.MustCompile("```(?:json)?[" + jsstr.SpaceClass + "]*\\n((?s:.)*?)```")

// ParseReply is the JSON object in a reply: the last fenced json block, or the reply itself.
func ParseReply(reply string) *ojson.Object {
	var cands []string
	ms := fence.FindAllStringSubmatch(reply, -1)
	for i := len(ms) - 1; i >= 0; i-- {
		cands = append(cands, ms[i][1])
	}
	cands = append(cands, reply)
	for _, c := range cands {
		var o ojson.Object
		if json.Unmarshal([]byte(jsstr.Trim(c)), &o) == nil {
			return &o
		}
	}
	return nil
}

var placeholder = regexp.MustCompile(`\{\d+\}`)

func tokens(s string) []string {
	t := placeholder.FindAllString(s, -1)
	slices.Sort(t)
	return t
}

// MergeReply folds a batch's reply into the catalog. A string comes in only if acceptTranslation
// takes it (non-empty, every <code> span carried over); a label only if it keeps its {0}-style
// placeholders. A refused one is recorded as kept in the original (`kept`), so an update does not
// pay to send it again. Returns how many were taken and refused.
func MergeReply(cat *Catalog, p *Plan, reply *ojson.Object) (taken, refused int, err error) {
	m, err := jsl.Viewer()
	if err != nil {
		return 0, 0, err
	}
	for _, k := range reply.Keys() {
		raw := reply.Raw(k)
		if p.IDs.Has(k) {
			src, _ := p.src(k)
			var t *string
			if err := m.CallInto(&t, "acceptTranslation", src, raw); err != nil {
				return taken, refused, err
			}
			var ids []string
			p.IDs.Get(k, &ids)
			for _, id := range ids {
				if t == nil {
					cat.Strings.Set(id, Entry{Src: src, Text: src, Kept: true})
				} else {
					cat.Strings.Set(id, Entry{Src: src, Text: *t})
				}
			}
			if t == nil {
				refused++
			} else {
				taken++
			}
		} else if p.UI.Has(k) {
			src, _ := p.src(k)
			var text string
			isStr := json.Unmarshal(raw, &text) == nil
			good := isStr && jsstr.Trim(text) != "" && slices.Equal(tokens(src), tokens(text))
			if cat.UI == nil {
				cat.UI = ojson.New()
			}
			var id string
			p.UI.Get(k, &id)
			if good {
				cat.UI.Set(id, text)
				taken++
			} else {
				cat.UI.Set(id, src)
				refused++
			}
		}
	}
	return taken, refused, nil
}
