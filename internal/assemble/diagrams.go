package assemble

import (
	"regexp"
	"strings"

	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
)

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// esc is the viewer's text escape: & < > (not quotes).
func esc(s string) string { return escaper.Replace(s) }

var inlineTag = regexp.MustCompile(`&lt;(/?)(code|b|i|em|strong)&gt;`)

// prose is the same single escape path the viewer uses: escape everything, then restore the
// inline set the generator is allowed to emit. A caption written with <code> must not reach
// the page as a literal string.
func prose(v any) string {
	s := ""
	if !core.Nullish(v) {
		s = core.ToString(v)
	}
	return inlineTag.ReplaceAllString(esc(s), "<$1$2>")
}

// JS `.` stops at line terminators; \s and \S are the JS whitespace class.
var (
	classDefLine  = regexp.MustCompile(`^[` + jsstr.SpaceClass + `]*classDef[` + jsstr.SpaceClass + `]`)
	styleColorLn  = regexp.MustCompile(`^[` + jsstr.SpaceClass + `]*style[` + jsstr.SpaceClass + `]+[^` + jsstr.SpaceClass + `]+[` + jsstr.SpaceClass + `]+[^\n\r\x{2028}\x{2029}]*(?:fill|stroke|color)[` + jsstr.SpaceClass + `]*:`)
	threeNewlines = regexp.MustCompile(`\n{3,}`)
)

// stripDiagramColour: colour is a role, not data. mermaid compiles a `classDef` into an inline
// style AND an injected `!important` rule, both of which outrank the page's own stylesheet — so
// a hex written by the generator would pin the diagram to one palette for good. Stripping the
// colour directives here (rather than only in the agent prompt) means maps generated before
// this rule also obey the palette: the viewer paints `.added` / `.removed` / `.changed` from
// tokens instead.
func stripDiagramColour(src any) string {
	var kept []string
	for _, l := range strings.Split(core.ToString(src), "\n") {
		if classDefLine.MatchString(l) || styleColorLn.MatchString(l) {
			continue
		}
		kept = append(kept, l)
	}
	return jsstr.TrimEnd(threeNewlines.ReplaceAllLiteralString(strings.Join(kept, "\n"), "\n\n"))
}

// Feather-style icons (stroke = currentColor), so the diagram controls read as one clean set
// instead of OS-dependent glyphs. Kept here (not the viewer) because they live in the diagram
// card markup the assembler emits.
const (
	iconFit   = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 12h18"/><path d="M7 8l-4 4 4 4"/><path d="M17 8l4 4-4 4"/></svg>`
	iconPop   = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M15 3h6v6"/><path d="M21 3l-9 9"/><path d="M10 5H6a2 2 0 0 0-2 2v11a2 2 0 0 0 2 2h11a2 2 0 0 0 2-2v-4"/></svg>`
	iconZin   = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="M11 8v6M8 11h6"/><path d="M20.5 20.5l-4-4"/></svg>`
	iconZout  = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="M8 11h6"/><path d="M20.5 20.5l-4-4"/></svg>`
	iconReset = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 3H5a2 2 0 0 0-2 2v3"/><path d="M16 3h3a2 2 0 0 1 2 2v3"/><path d="M21 16v3a2 2 0 0 1-2 2h-3"/><path d="M3 16v3a2 2 0 0 0 2 2h3"/></svg>`
)

type card struct {
	key, title, src, srcOrig, cls string
	caption                       any
	files                         []any
}

// diagramCard is one diagram card: header (title + Fit/Pop-out), caption, the zoomable mermaid
// box, file chips. `key` is its stable data-dg ("0", "1", … — its diagrams index — or "story"):
// notes are anchored by it, so the storyboard going first never shifts them.
func diagramCard(c card) string {
	var b strings.Builder
	b.WriteString("\n  <div class=\"diagram")
	if c.cls != "" {
		b.WriteString(" " + c.cls)
	}
	b.WriteString(`" data-dg="` + c.key + "\">\n")
	b.WriteString("    <div class=\"dg-head\">\n")
	b.WriteString("      <h3>" + esc(c.title) + "</h3>\n")
	b.WriteString("      <span class=\"dg-actions\">\n")
	b.WriteString(`        <button class="dg-btn dg-fit" data-dg-fit="width" type="button" title="Fit to width">` + iconFit + "</button>\n")
	b.WriteString(`        <button class="dg-btn" data-pop type="button" title="Open in its own window">` + iconPop + "</button>\n")
	b.WriteString("      </span>\n")
	b.WriteString("    </div>\n")
	b.WriteString("    ")
	if core.Truthy(c.caption) {
		b.WriteString(`<p class="cap">` + prose(c.caption) + `</p>`)
	}
	b.WriteString("\n")
	b.WriteString(`    <div class="mermaid-wrap"><div class="mermaid-box"><pre class="mermaid"`)
	if c.key == "story" {
		b.WriteString(" data-story")
	}
	if c.srcOrig != "" {
		b.WriteString(` data-src-orig="` + strings.ReplaceAll(esc(c.srcOrig), `"`, "&quot;") + `"`)
	}
	b.WriteString(">" + esc(c.src) + "</pre></div>")
	b.WriteString(`<div class="dg-zoom"><button class="dg-btn" data-dg-zoom="in" type="button" title="Zoom in">` + iconZin + `</button><button class="dg-btn" data-dg-zoom="out" type="button" title="Zoom out">` + iconZout + `</button><button class="dg-btn" data-dg-fit="screen" type="button" title="Fit the whole diagram on screen">` + iconReset + "</button></div></div>\n")
	b.WriteString("    ")
	if len(c.files) > 0 {
		b.WriteString(`<div class="step-files">`)
		for _, f := range c.files {
			p := core.ToString(f)
			segs := strings.Split(p, "/")
			if len(segs) > 2 {
				segs = segs[len(segs)-2:]
			}
			b.WriteString(`<button class="fchip" data-goto="` + esc(p) + `">` + esc(strings.Join(segs, "/")) + `</button>`)
		}
		b.WriteString(`</div>`)
	}
	b.WriteString("\n  </div>")
	return b.String()
}

// bakeDiagrams renders the cards of one language's diagrams. The storyboard goes first: it is
// the picture a non-author reads. Its mermaid source is built in the viewer (storyboardMermaid,
// with the report-language tag words), so the <pre> starts empty; its title falls back to the
// viewer's own wording. A translated diagram also carries its original source (data-src-orig):
// when a translated label breaks the syntax, the viewer draws the original instead of the
// "invalid diagram" fallback. orig is the untranslated map, nil when m is it.
func bakeDiagrams(m any, orig any) string {
	var cards []string
	if sb := core.Prop(m, "storyboard"); core.Truthy(sb) {
		var storyFiles []any
		seen := map[string]bool{}
		for _, c := range core.Iter(core.Or(core.Prop(sb, "cards"), []any{})) {
			for _, f := range core.FlatMap1(nil, core.Or(core.Prop(c, "files"), []any{})) {
				if k := core.ValueKey(f); !seen[k] {
					seen[k] = true
					storyFiles = append(storyFiles, f)
				}
			}
		}
		cards = append(cards, diagramCard(card{key: "story", title: core.ToString(core.Or(core.Prop(sb, "title"), "")), caption: core.Prop(sb, "caption"), files: storyFiles, cls: "storyboard"}))
	}
	var origDiagrams any
	if orig != nil {
		origDiagrams = core.Prop(orig, "diagrams")
	}
	for i, d := range core.Iter(core.Or(core.Prop(m, "diagrams"), []any{})) {
		srcOrig := ""
		if orig != nil {
			om := core.Prop(core.Index(origDiagrams, i), "mermaid")
			if !core.StrictEq(core.Prop(d, "mermaid"), om) {
				srcOrig = stripDiagramColour(om)
			}
		}
		cards = append(cards, diagramCard(card{
			key: core.NumberToString(float64(i)), title: core.ToString(core.Prop(d, "title")), caption: core.Prop(d, "caption"),
			src: stripDiagramColour(core.Prop(d, "mermaid")), files: core.Iter(core.Or(core.Prop(d, "files"), []any{})), srcOrig: srcOrig,
		}))
	}
	return strings.Join(cards, "\n")
}
