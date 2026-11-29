package pdf

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// END-TO-END PDF comments through the desktop app's own path (Export: system Chrome prints,
// pdfjs in that Chrome locates, pdfcpu annotates) — the assertions of tests/pdf-comments.mjs.
//
// A note's comment lands AT its anchor — a diagram region at the framed area, a text selection
// at its highlight — never dumped at the caption. Placement is asserted by the GOAL, not a
// pixel proxy: two regions far apart in one diagram must give comments at clearly different,
// order-preserving heights on the same page (a caption dump would put them at the same spot).

func repoRoot(t *testing.T) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

// buildFixture writes the e2e map and journal and assembles them into a self-contained page.
func buildFixture(t *testing.T) string {
	root := repoRoot(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is needed to assemble the fixture (scripts/assemble.mjs) until assemble is ported")
	}
	if _, err := os.Stat(filepath.Join(root, "node_modules", "mermaid")); err != nil {
		t.Skip("run npm ci at the repo root: the fixture's diagrams need mermaid")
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
	cmd := exec.Command(node, filepath.Join(root, "scripts", "assemble.mjs"), filepath.Join(work, "review-map.json"), "--journal", work, "--out", html)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("assemble: %v\n%s", err, out)
	}
	return html
}

func TestExportE2E(t *testing.T) {
	browser := needBrowser(t)
	html := buildFixture(t)
	out, rep, err := Export(context.Background(), browser, "file://"+html, Scope{Tab: "diagrams"}, time.Now())
	if err != nil {
		t.Fatal(err)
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
	for _, c := range cs {
		if strings.Contains(c.Contents, "stays a link") {
			t.Fatal("a question must not become a comment")
		}
		if !c.HasPopup || c.Name != "Comment" || c.F != 4 || c.Author != "ag" {
			t.Fatalf("a real comment: popup, /Name Comment, print flag, author: %+v", c)
		}
	}
	if os.Getenv("WHYDIFF_KEEP_PDF") != "" {
		_ = os.WriteFile(os.Getenv("WHYDIFF_KEEP_PDF"), out, 0o644)
	}
}
