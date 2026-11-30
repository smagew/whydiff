package pdf

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/assemble"
)

// END-TO-END PDF comments through the desktop app's own path (Export: the system WebView prints
// in the helper process, pdfjs in that WebView locates, pdfcpu annotates) — the assertions of
// tests/pdf-comments.mjs, on whichever engine this OS has (WKWebView, WebView2, WebKitGTK).
//
// A note's comment lands AT its anchor — a diagram region at the framed area, a text selection
// at its highlight — never dumped at the caption. Placement is asserted by the GOAL, not a
// pixel proxy: two regions far apart in one diagram must give comments at clearly different,
// order-preserving heights on the same page (a caption dump would put them at the same spot).

// TestMain doubles as the print helper: Export and Locate start this test binary again with
// helperEnv set, exactly as the app starts itself with HelperCmd. The package's init has locked
// the main goroutine to the main thread, which the system WebView needs.
func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(RunHelper(os.Args[1:]))
	}
	os.Exit(m.Run())
}

const helperEnv = "WHYDIFF_PDF_HELPER_TEST"

// needHelper is the print helper for a test: this binary, re-executed.
func needHelper(t *testing.T) Helper {
	t.Helper()
	if !HasPdfjs() {
		skipOrFail(t, "no pdfjs bundle embedded: run `make pdfjs` first")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Helper{Path: exe, Env: []string{helperEnv + "=1"}}
}

// skipOrFail skips a test that cannot run on this checkout — unless CI said the e2e must run
// (WHYDIFF_PDF_E2E_REQUIRED), where a skip would pass for a green engine that was never tried.
func skipOrFail(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("WHYDIFF_PDF_E2E_REQUIRED") != "" {
		t.Fatal(why)
	}
	t.Skip(why)
}

func repoRoot(t *testing.T) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

// buildFixture writes the e2e map and journal and assembles them into a self-contained page.
func buildFixture(t *testing.T) string {
	root := repoRoot(t)
	if whydiff.Bundle("mermaid.min.js") == nil {
		skipOrFail(t, "run `make bundles`: the fixture's diagrams need the embedded mermaid bundle")
	}
	work := t.TempDir()
	raw, err := os.ReadFile(filepath.Join(root, "examples", "rate-limit", "review-map.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rm map[string]any
	if err := json.Unmarshal(raw, &rm); err != nil {
		t.Fatal(err)
	}
	for _, f := range rm["files"].(map[string]any) {
		delete(f.(map[string]any), "embedFull")
	}
	// Diagram 0 is a tall flowchart, so regions can sit at known, far-apart heights; diagram 1
	// proves a comment lands on its own page too.
	var flow strings.Builder
	flow.WriteString("flowchart TD\n")
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&flow, "  N%d[\"stage %d of the pipeline\"] --> N%d[\"stage %d of the pipeline\"]\n", i, i, i+1, i+1)
	}
	rm["diagrams"] = []any{
		map[string]any{"kind": "flow-diff", "title": "Pipeline", "caption": "watch the offline backoff decision here", "mermaid": strings.TrimSuffix(flow.String(), "\n")},
		map[string]any{"kind": "flow-diff", "title": "Second diagram", "caption": "another flow", "mermaid": "flowchart TD\n  A[\"alpha\"] --> B[\"beta\"]"},
	}
	b, _ := json.Marshal(rm)
	_ = os.WriteFile(filepath.Join(work, "review-map.json"), b, 0o644)
	region := func(dg int, x, y, w, h float64) map[string]any {
		return map[string]any{"kind": "diagram-region", "key": fmt.Sprintf("diagram:%d:region:%.0f-%.0f-%.0f-%.0f", dg, x, y, w, h), "rect": map[string]any{"x": x, "y": y, "w": w, "h": h}, "nodes": []any{}}
	}
	ev := func(o map[string]any) string {
		o["at"], o["by"] = "2026-08-15T00:00:00Z", "ag"
		b, _ := json.Marshal(o)
		return string(b)
	}
	journal := []string{
		ev(map[string]any{"type": "note.added", "noteId": "r1", "kind": "note", "anchor": region(0, 30, 40, 200, 70), "text": "TOP-REGION note"}),
		ev(map[string]any{"type": "note.added", "noteId": "r2", "kind": "note", "anchor": region(0, 30, 760, 200, 70), "text": "BOTTOM-REGION note"}),
		ev(map[string]any{"type": "note.added", "noteId": "r3", "kind": "note", "anchor": region(1, 10, 10, 120, 50), "text": "SECOND-DIAGRAM note"}),
		ev(map[string]any{"type": "note.added", "noteId": "s1", "kind": "note", "anchor": map[string]any{"kind": "selection", "key": "sel:cap", "quote": "offline backoff decision"}, "text": "TEXT-SELECTION note"}),
		ev(map[string]any{"type": "note.added", "noteId": "q1", "kind": "question", "anchor": region(0, 30, 400, 180, 60), "text": "a question, stays a link"}),
		ev(map[string]any{"type": "note.added", "noteId": "a1", "kind": "answer", "replyTo": "q1", "anchor": region(0, 30, 400, 180, 60), "text": "answered"}),
	}
	_ = os.WriteFile(filepath.Join(work, "review.log.jsonl"), []byte(strings.Join(journal, "\n")+"\n"), 0o644)
	html := filepath.Join(work, "review-map.html")
	var out bytes.Buffer
	if code := assemble.Run([]string{filepath.Join(work, "review-map.json"), "--journal", work, "--out", html}, &out, &out); code != 0 {
		t.Fatalf("assemble: exit %d\n%s", code, out.String())
	}
	return html
}

func TestExportE2E(t *testing.T) {
	h := needHelper(t)
	checkExport(t, h, buildFixture(t))
}

// The failing variant on macOS: WebKit stops timers and animation frames in a window that is
// covered by other windows, and the print preparation then never finishes. The helper covers
// its own print window with an opaque window above ordinary ones (a test hook in
// engine_darwin.m); the export must still work.
func TestExportOccluded(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the occlusion hook is macOS-only")
	}
	h := needHelper(t)
	h.Env = append(h.Env, "WHYDIFF_PDF_TEST_OCCLUDE=1")
	checkExport(t, h, buildFixture(t))
}

// checkExport prints the fixture's diagrams tab through Export and asserts what the reader must
// get: every note a comment at its anchor, on the right page, and a sane document around them.
func checkExport(t *testing.T, h Helper, html string) {
	t.Helper()
	out, rep, err := Export(context.Background(), h, (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(html), "/")}).String(), Scope{Tab: "diagrams"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("WHYDIFF_KEEP_PDF") != "" {
		_ = os.WriteFile(os.Getenv("WHYDIFF_KEEP_PDF"), out, 0o644)
	}
	if rep.Err != "" {
		t.Fatalf("the comment step failed: %s", rep.Err)
	}
	if rep.Expected != 4 || rep.Total != 4 || rep.Located != 4 || rep.Added != 4 || rep.Incomplete() {
		t.Fatalf("4 note places (3 regions + 1 selection) must survive a real print, be found and become comments: %+v", rep)
	}
	cs, err := ReadComments(out)
	if err != nil {
		t.Fatal(err)
	}
	find := func(frag string) *Comment {
		for i := range cs {
			if strings.Contains(cs[i].Contents, frag) {
				return &cs[i]
			}
		}
		return nil
	}
	top, bottom, second, text := find("TOP-REGION"), find("BOTTOM-REGION"), find("SECOND-DIAGRAM"), find("TEXT-SELECTION")
	if top == nil || bottom == nil || second == nil || text == nil {
		t.Fatalf("all four notes became comments: %+v", cs)
	}
	if top.PageIndex != bottom.PageIndex {
		t.Fatal("both diagram-0 region comments are on diagram 0's page")
	}
	if top.Y-bottom.Y <= 80 {
		t.Fatalf("the top-region comment must sit well above the bottom-region one — placement tracks the anchor, not the caption (top y=%.0f, bottom y=%.0f)", top.Y, bottom.Y)
	}
	if second.PageIndex == top.PageIndex {
		t.Fatal("the second diagram's comment lands on its own page")
	}
	if text.PageIndex != top.PageIndex {
		t.Fatal("the caption's text-selection comment is on its diagram's page")
	}
	for _, c := range cs {
		if strings.Contains(c.Contents, "stays a link") {
			t.Fatal("a question must not become a comment")
		}
		if !c.HasPopup || c.Name != "Comment" || c.F != 4 || c.Author != "ag" {
			t.Fatalf("a real comment: popup, /Name Comment, print flag, author: %+v", c)
		}
	}
	checkPages(t, out)

	// docs/pdf-export.md item 5: the question is an in-document link from its place to the
	// Questions appendix (the last page), and the appendix entry links back. WebKitGTK drops
	// every link when it prints; they must be there anyway.
	links, err := ReadLinks(out)
	if err != nil {
		t.Fatal(err)
	}
	last := 3
	var toAppendix, back bool
	for _, l := range links {
		toAppendix = toAppendix || (l.PageIndex == top.PageIndex && l.DestPage == last)
		back = back || (l.PageIndex == last && l.DestPage == top.PageIndex)
	}
	if !toAppendix || !back {
		t.Fatalf("the question links to the Questions appendix (page %d → %d) and back: %+v", top.PageIndex+1, last+1, links)
	}
}

// checkPages holds the document itself to the contract: A4 pages, a sane size (a runaway print
// once grew past 1 GB), and no blank page — every page prints text. The fixture's diagrams tab
// is the storyboard, the two diagrams (each on its own page) and the Questions appendix.
func checkPages(t *testing.T, pdfBytes []byte) {
	t.Helper()
	// WebKitGTK embeds whole fonts once per use (3.3 MB for these pages before Compact).
	if len(pdfBytes) > 2<<20 {
		t.Fatalf("a 4-page review must not weigh %d KB", len(pdfBytes)>>10)
	}
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	ctx, err := api.ReadValidateAndOptimize(context.Background(), bytes.NewReader(pdfBytes), conf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ctx.PageCount != 4 {
		t.Fatalf("storyboard, two diagrams on pages of their own and the Questions appendix: want 4 pages, got %d", ctx.PageCount)
	}
	showText := regexp.MustCompile(`(?:\)|>)\s*Tj|\]\s*TJ`)
	for p := 1; p <= ctx.PageCount; p++ {
		d, _, inh, err := ctx.PageDict(context.Background(), p, false)
		if err != nil {
			t.Fatal(err)
		}
		if mb := inh.MediaBox; mb == nil || math.Abs(mb.Width()-595.28) > 2 || math.Abs(mb.Height()-841.89) > 2 {
			t.Fatalf("page %d is A4 portrait: %v", p, inh.MediaBox)
		}
		content, err := ctx.PageContent(d, p)
		if err != nil {
			t.Fatalf("page %d: %v", p, err)
		}
		if !showText.Match(content) {
			t.Fatalf("page %d prints no text — a blank page", p)
		}
	}
}
