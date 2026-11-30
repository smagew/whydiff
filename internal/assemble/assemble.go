// Package assemble builds the self-contained HTML change map from review-map.json and the
// viewer template. It is the Go port of scripts/assemble.mjs and writes the same bytes for the
// same inputs. It is a library because three callers need it in-process: the `assemble`
// command, `serve` (at startup and after a Generate or a Translate), and the desktop app.
//
// --repo is required when the JSON marks files with embedFull: true — their full text is read
// from the repository and embedded into fullFiles.
//
// When the map has diagrams, the mermaid UMD bundle is inlined so diagrams render anywhere —
// local file://, artifact hosting, CI. The bundles are embedded in the binary (assets.go); a
// binary built without them warns and the page degrades, as the Node script did without
// node_modules.
package assemble

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsl"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
	"github.com/smagew/whydiff/internal/review"
)

// Options is one assemble run, the command line's flags as values.
type Options struct {
	// MapPath is the review-map.json path as given (it also derives the default Out).
	MapPath string
	// Repo is the repository full files are embedded from; "" means not given.
	Repo string
	// Out is the HTML path; "" means MapPath with .json replaced by .html.
	Out string
	// Journal bakes the review journal (notes, discussions, tasks) into the exported map so
	// it reads offline, read-only — the shareable artifact. Without it the map ships
	// note-less (a served map loads them live from /api/threads instead).
	Journal string
	// Stdout and Stderr receive the OK line and the warnings (os.Stdout/os.Stderr when nil).
	Stdout, Stderr io.Writer
}

// Result is what a successful run wrote.
type Result struct {
	Out  string // the HTML path, as Options resolved it (not made absolute)
	HTML string
}

// Error is a fatal assemble failure; its message is what the command prints before exiting 1.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

var jsonSuffix = regexp.MustCompile(`\.json$`)

// DefaultOut is `jsonPath.replace(/\.json$/, '.html')`. A path not ending in .json is returned
// unchanged — so the HTML would overwrite the map, as the Node script also did.
func DefaultOut(mapPath string) string { return jsonSuffix.ReplaceAllLiteralString(mapPath, ".html") }

// Run is the `assemble` command: argument parsing exactly as assemble.mjs did it, then Assemble.
func Run(args []string, stdout, stderr io.Writer) int {
	jsonPath := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "--") {
			jsonPath = a
			break
		}
	}
	if jsonPath == "" {
		fmt.Fprintln(stderr, "usage: whydiff assemble <review-map.json> [--repo <path>] [--out <file.html>]")
		return 1
	}
	opt := func(name string) string { v, _ := core.Opt(args, name); return v }
	_, err := Assemble(Options{MapPath: jsonPath, Repo: opt("--repo"), Out: opt("--out"), Journal: opt("--journal"), Stdout: stdout, Stderr: stderr})
	if err != nil {
		fmt.Fprintln(stderr, core.ToUTF8Output(err.Error()))
		return 1
	}
	return 0
}

func warn(w io.Writer, s string) { io.WriteString(w, core.ToUTF8Output(s)+"\n") }

// resolveJS is path.resolve(base, p): an absolute p wins, else p is joined onto base.
func resolveJS(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return core.Resolve(filepath.Join(base, p))
}

// Assemble writes the HTML map for o and returns it. Warnings go to o.Stderr; a fatal problem
// (unreadable map, broken cross-references, embedFull without a repo) is an *Error.
func Assemble(o Options) (*Result, error) {
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	out := o.Out
	if out == "" {
		out = DefaultOut(o.MapPath)
	}
	rmV, err := core.ReadJSONFile(o.MapPath)
	if err != nil {
		return nil, &Error{err.Error()}
	}
	rm := core.Obj(rmV)
	if rm == nil {
		return nil, &Error{"the map is not a JSON object"}
	}

	// ── integrity validation (principle 5: completeness is checked by script) ────
	// Cross-references are fatal; shape drift is a warning here, so a map saved by an
	// older run still opens (the viewer degrades on a missing field). merge and
	// validate enforce the shape on every new map.
	errs := core.ValidateStructure(rm, false)
	if drift := core.CheckSchema(rm, nil); len(drift) > 0 {
		shown := drift
		if len(shown) > 10 {
			shown = shown[:10]
		}
		warn(o.Stderr, fmt.Sprintf("warning: the map does not match the schema (%d):\n  - %s", len(drift), strings.Join(shown, "\n  - ")))
	}
	if len(errs) > 0 {
		return nil, &Error{"Integrity check failed:\n  - " + strings.Join(errs, "\n  - ")}
	}

	// ── embed full file texts ─────────────────────────────────────────────────────
	fullV := core.Prop(rm, "fullFiles")
	if !core.Truthy(fullV) {
		fullV = ojson.New()
	}
	// nil for a truthy non-object: JS keeps such a value, silently drops properties set on an
	// array, and throws on a primitive (the module is strict).
	full := core.Obj(fullV)
	files := core.Obj(core.Prop(rm, "files"))
	for _, path := range core.Keys(files) {
		f := core.Prop(files, path)
		if !core.Truthy(core.Prop(f, "embedFull")) {
			continue
		}
		if o.Repo == "" {
			return nil, &Error{fmt.Sprintf("embedFull is set for %s, but --repo was not given", path)}
		}
		b, rerr := os.ReadFile(resolveJS(o.Repo, path))
		// On a primitive fullFiles the assignment throws inside the Node script's try, so the
		// embed takes the "could not read" path below like an unreadable file.
		if rerr == nil && (full != nil || core.IsArray(fullV)) {
			if full != nil {
				core.SetProp(full, path, core.DecodeUTF8(b))
			}
			continue
		}
		// The file the map wants to embed isn't readable at that path in this repo — a
		// commit range where it was renamed/deleted, or a relocated repo. Degrade to a
		// drill-down without the full text rather than failing the whole assemble (which
		// would also take down `serve` re-assembling a saved map for the desktop app).
		if full != nil {
			full.Delete(path)
		}
		if fo := core.Obj(f); fo != nil {
			core.SetProp(fo, "embedFull", false)
			core.SetProp(files, path, fo)
		}
		warn(o.Stderr, fmt.Sprintf("warning: could not read %s to embed — its drill-down will omit the full file", path))
	}
	// SetProp stores a copy, so the object goes back into the map once it is complete.
	if full != nil {
		core.SetProp(rm, "fullFiles", full)
	}
	if files != nil {
		core.SetProp(rm, "files", files)
	}

	diagrams := core.Prop(rm, "diagrams")
	if !core.Truthy(diagrams) {
		diagrams = []any{}
	}
	nDiagrams := int(toNum(core.Prop(diagrams, "length")))

	// Translations of this report (.whydiff/translations/<lang>.json, written by a translate
	// run). Each is a catalog laid over the map; the diagrams are baked per language into a
	// <template> the viewer swaps in, so the mermaid source it draws is already translated.
	translations := ojson.New()
	var trLangs []string
	trStrings := map[string]any{}
	trDir := filepath.Join(filepath.Dir(core.Resolve(o.MapPath)), "translations")
	if st, serr := os.Stat(trDir); serr == nil && st.IsDir() {
		entries, _ := os.ReadDir(trDir)
		var names []string
		for _, e := range entries {
			if langFile.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
		core.SortUTF16(names)
		for _, f := range names {
			c, perr := core.ReadJSONFile(filepath.Join(trDir, f))
			if perr != nil {
				warn(o.Stderr, fmt.Sprintf("warning: skipped translation %s (%s)", f, perr.Error()))
				continue
			}
			strs := core.Prop(c, "strings")
			// JS `typeof c.strings === 'object'`: null and arrays pass too.
			if t := core.TypeOf(strs); core.Truthy(c) && (t == "object" || t == "null" || t == "array") {
				lang := strings.TrimSuffix(f, ".json")
				ui := core.Prop(c, "ui")
				if !core.Truthy(ui) {
					ui = nil
				}
				entry := ojson.New()
				core.SetProp(entry, "strings", strs)
				core.SetProp(entry, "ui", ui)
				if !translations.Has(lang) {
					trLangs = append(trLangs, lang)
				}
				core.SetProp(translations, lang, entry)
				trStrings[lang] = strs
			}
		}
	}
	parts := []string{bakeDiagrams(rm, nil)}
	if len(trLangs) > 0 {
		rmJSON := json.RawMessage(core.Stringify(rm, 0))
		vl, verr := jsl.Viewer()
		if verr != nil {
			return nil, &Error{verr.Error()}
		}
		for _, lang := range trLangs {
			raw, cerr := vl.Call("applyTranslation", rmJSON, json.RawMessage(core.Stringify(trStrings[lang], 0)))
			if cerr != nil {
				return nil, &Error{cerr.Error()}
			}
			tm, perr := core.ParseJSON(raw)
			if perr != nil {
				return nil, &Error{perr.Error()}
			}
			parts = append(parts, `<template data-dg-lang="`+esc(lang)+`">`+bakeDiagrams(tm, rm)+`</template>`)
		}
	}
	diagramsHTML := strings.Join(parts, "\n")

	// The storyboard's card icons: a small Lucide subset (ISC — templates/storyboard-icons.LICENSE.md).
	storyIcons := strings.ReplaceAll(string(whydiff.File("templates/storyboard-icons.json")), "</", `<\/`)

	// Inline highlight.js (the prebuilt browser bundle) so the viewer can syntax-highlight
	// code — the full-file drill-down, the diff fragments, the card previews — with no
	// network. Colours come from palette tokens in the template, not from hljs, so the
	// highlight follows the palette and stays within the design system.
	hljsBundle := ""
	if b := whydiff.Bundle("highlight.min.js"); b != nil {
		hljsBundle = "<script>\n" + strings.ReplaceAll(core.DecodeUTF8(b), "</script", `<\/script`) + "\n</script>"
	} else {
		warn(o.Stderr, "warning: highlight.js bundle not found (this binary was built without `make bundles`) — code will render unhighlighted")
	}
	mermaidBundle := ""
	if nDiagrams > 0 {
		if b := whydiff.Bundle("mermaid.min.js"); b != nil {
			// The minified bundle contains literal "</script>" inside strings, which would
			// terminate the inline tag early — escape the slash (a no-op for JS semantics).
			mermaidBundle = "<script>\n" + strings.ReplaceAll(core.DecodeUTF8(b), "</script", `<\/script`) + "\n</script>"
		} else {
			warn(o.Stderr, "warning: mermaid bundle not found (this binary was built without `make bundles`) — diagrams will show as source text")
		}
	}

	// ── assembly ─────────────────────────────────────────────────────────────────
	// A literal </script> inside JSON strings would close the tag — escape the slash.
	mapJSON := strings.ReplaceAll(core.Stringify(rm, 0), "</", `<\/`)
	// The viewer's pure logic module, inlined into its single classic <script> — the `export`
	// keywords stripped so the declarations run as plain script, any literal </script>
	// neutralised. Authored/tested as an ES module (templates/viewer-logic.mjs); shipped
	// inline so the map stays self-contained.
	viewerLogic := strings.ReplaceAll(StripExports(string(whydiff.File("templates/viewer-logic.mjs"))), "</script", `<\/script`)
	// The review journal, folded into the page for an offline read-only export. `null` when
	// no journal is given (a served or plain export). The shapes match what serve sends
	// live (Turns for the annotations, the projection + coverage for the Review tab).
	threadsJSON, reviewJSON := "null", "null"
	if o.Journal != "" {
		t, r, jerr := journalJSON(o.Journal, rm)
		if jerr != nil {
			warn(o.Stderr, fmt.Sprintf("warning: could not read the review journal at %s — exporting without notes (%s)", o.Journal, jerr.Error()))
		} else {
			threadsJSON, reviewJSON = t, r
		}
	}
	// The plugin version, stamped into the footer so a served or exported map says which
	// whydiff produced it. Read from the plugin manifest; empty if unavailable.
	version := ""
	if pj, perr := core.ParseJSON(whydiff.PluginJSON); perr == nil {
		if v := core.Prop(pj, "version"); core.Truthy(v) {
			version = core.ToString(v)
		}
	}
	meta := core.Prop(rm, "meta")
	title := core.ToString(core.Prop(meta, "project")) + ": " + core.ToString(core.Or(core.Prop(meta, "title"), core.Prop(meta, "ref"))) + " — change map"

	// Sequential first-occurrence replacements, as String.prototype.replace with a string
	// pattern does: each runs over the text the previous one produced. The values are
	// inserted literally (the Node script used replacer functions to avoid $-patterns).
	html := string(whydiff.File("templates/viewer.html"))
	for _, r := range [][2]string{
		{"__TITLE__", esc(title)},
		{"__WHYDIFF_VERSION__", esc(version)},
		{"__DIAGRAMS_HTML__", diagramsHTML},
		{"__MERMAID_BUNDLE__", mermaidBundle},
		{"__HLJS_BUNDLE__", hljsBundle},
		{"__VIEWER_LOGIC__", viewerLogic},
		{"__STORY_ICONS__", storyIcons},
		{"__THREADS__", threadsJSON},
		{"__REVIEW__", reviewJSON},
		{"__TRANSLATIONS__", strings.ReplaceAll(core.Stringify(translations, 0), "</", `<\/`)},
		{"__REVIEW_MAP_JSON__", mapJSON},
	} {
		html = strings.Replace(html, r[0], r[1], 1)
	}

	if err := os.MkdirAll(filepath.Dir(core.Resolve(out)), 0o777); err != nil {
		return nil, &Error{err.Error()}
	}
	if err := os.WriteFile(out, []byte(html), 0o666); err != nil {
		return nil, &Error{core.NodeFSError(err, out)}
	}
	n := jsstr.Len(html)
	nFiles := len(core.Keys(files))
	// Timing instrumentation: appends to an existing timing.jsonl only (see core.LogTiming).
	core.LogTiming(filepath.Dir(core.Resolve(o.MapPath)), "assembled",
		core.Meta("html_kb", core.Round(float64(n)/1024), "files", float64(nFiles), "diagrams", float64(nDiagrams)), false)
	mer := "no"
	if mermaidBundle != "" {
		mer = "inlined"
	}
	io.WriteString(o.Stdout, core.ToUTF8Output(fmt.Sprintf("OK: %s (%s KB, files: %d, diagrams: %d, mermaid: %s)\n", out, core.ToFixed(float64(n)/1024, 0), nFiles, nDiagrams, mer)))
	return &Result{Out: out, HTML: html}, nil
}

var langFile = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*\.json$`)

func toNum(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

// journalJSON is the --journal payload: Turns for the annotations and the projection plus
// coverage for the Review tab, both with </ neutralised.
func journalJSON(dir string, rm *ojson.Object) (string, string, error) {
	_, _, state, err := review.ReadReview(dir)
	if err != nil {
		return "", "", err
	}
	t, err := review.Turns(state)
	if err != nil {
		return "", "", err
	}
	// The coverage read model works on the journal's value vocabulary; hand it the map as
	// it stands after the embeds, as the Node script did.
	rmR, err := review.Parse([]byte(core.Stringify(rm, 0)))
	if err != nil {
		return "", "", err
	}
	cov, err := review.CoverageOf(rmR, state)
	if err != nil {
		return "", "", err
	}
	if t == nil {
		t = []*review.Obj{}
	}
	esc := func(s string) string { return strings.ReplaceAll(s, "</", `<\/`) }
	return esc(review.Stringify(t, 0)), esc(review.Stringify(review.WithCoverage{State: state, Coverage: cov}, 0)), nil
}

// StripExports is the /^export\s+/gm rewrite (each match removed): an `export` at the start of a line (after
// \n, \r, U+2028 or U+2029, as JS multiline ^ matches) and the whitespace after it — which may
// run across lines — are removed. RE2's (?m)^ only knows \n, so this is a scan.
func StripExports(src string) string {
	var b strings.Builder
	rs := []rune(src)
	lineStart := true
	for i := 0; i < len(rs); {
		if lineStart && strings.HasPrefix(string(rs[i:min(i+6, len(rs))]), "export") && i+6 < len(rs) && jsstr.IsSpace(rs[i+6]) {
			j := i + 6
			for j < len(rs) && jsstr.IsSpace(rs[j]) {
				j++
			}
			// The match consumed whitespace; the next character starts a "line" only if the
			// last consumed one was a line terminator — but /g resumes after the match, and
			// ^ then tests the character before, which is that last whitespace.
			lineStart = isLineTerm(rs[j-1])
			i = j
			continue
		}
		b.WriteRune(rs[i])
		lineStart = isLineTerm(rs[i])
		i++
	}
	return b.String()
}

func isLineTerm(r rune) bool { return r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029 }
