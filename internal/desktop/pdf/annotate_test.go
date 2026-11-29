package pdf

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
)

// craftPDF writes a minimal valid PDF: one A4 page per entry, each drawing its token in
// Helvetica 6pt at a known baseline point — the shape of the viewer's locator glyph.
func craftPDF(pages []struct {
	tok  string
	x, y float64
}) []byte {
	var objs []string
	n := len(pages)
	// 1 catalog, 2 pages, 3 font, then (page, content) pairs.
	kids := make([]string, n)
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	objs = append(objs,
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	)
	for i, p := range pages {
		stream := fmt.Sprintf("BT /F1 6 Tf %g %g Td (%s) Tj ET", p.x, p.y, p.tok)
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+2*i),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		)
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

// Letters only: in some print fonts digits lose their ToUnicode mapping (gotchas.md).
const tok0, tok1, missing = "WDXaaaWDX", "WDXabbWDX", "WDXzzzWDX"

var p0, p1 = Pos{0, 120, 650}, Pos{1, 90, 400}

func crafted() []byte {
	return craftPDF([]struct {
		tok  string
		x, y float64
	}{{tok0, p0.X, p0.Y}, {tok1, p1.X, p1.Y}})
}

var testManifest = []Place{
	{Token: tok0, AnchorKey: "diagram:0", Notes: []Note{{Contents: "the auth gate", Author: "ag", NM: "d0::n1"}}},
	{Token: tok1, AnchorKey: "sel:x", Notes: []Note{
		{Contents: "first on this spot", Author: "ag", NM: "s::n1"},
		{Contents: "second on this spot — ünïcode", Author: "ag", NM: "s::n2"},
	}},
	{Token: missing, AnchorKey: "gone", Notes: []Note{{Contents: "never printed", Author: "ag", NM: "g::n1"}}},
}

// Notes become real /Text comments (each with a /Popup) on the right page at the anchor point;
// notes on one anchor stack down the page; a token that never printed is warned, not faked.
func TestAnnotate(t *testing.T) {
	var warns []string
	now := time.Date(2026, 8, 19, 0, 0, 0, 0, time.UTC)
	out, res, err := Annotate(crafted(), testManifest, map[string]Pos{tok0: p0, tok1: p1}, now, func(w string) { warns = append(warns, w) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 3 || res.Total != 3 || res.Located != 2 {
		t.Fatalf("three comments (1 + 2), three tokens, two located: %+v", res)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], missing) {
		t.Fatalf("the missing token is warned exactly once, by name: %v", warns)
	}
	cs, err := ReadComments(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 3 {
		t.Fatalf("three /Text comments in the produced PDF, got %d", len(cs))
	}
	by := map[string]Comment{}
	for _, c := range cs {
		by[c.Contents] = c
		if !c.HasPopup || c.Name != "Comment" || c.F != 4 || c.Author != "ag" || c.M != "D:20260819000000Z" {
			t.Fatalf("comment fields (popup, /Name Comment, F=4 print flag, /T author, /M date): %+v", c)
		}
	}
	gate, first, second := by["the auth gate"], by["first on this spot"], by["second on this spot — ünïcode"]
	if gate.NM != "d0::n1" || first.NM != "s::n1" {
		t.Fatalf("/NM carries the note id: %+v %+v", gate, first)
	}
	if _, ok := by["never printed"]; ok {
		t.Fatal("a note whose place did not print produces no comment")
	}
	if gate.PageIndex != 0 || math.Abs(gate.X-p0.X) > 3 || math.Abs(gate.Y-p0.Y) > 3 {
		t.Fatalf("the comment sits at the anchor point: %+v", gate)
	}
	if first.PageIndex != 1 || second.PageIndex != 1 || second.Y >= first.Y {
		t.Fatalf("stacked notes stay on the page and step down it: %+v %+v", first, second)
	}
}

// A token near the top edge is clamped so the marker stays on the page.
func TestAnnotateClampsToPage(t *testing.T) {
	out, _, err := Annotate(crafted(), testManifest[:1], map[string]Pos{tok0: {0, 120, 841}}, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := ReadComments(out)
	if len(cs) != 1 || cs[0].Y+icon > 842 {
		t.Fatalf("clamped below the top edge: %+v", cs)
	}
}

func TestPdfDate(t *testing.T) {
	if !regexp.MustCompile(`^D:\d{14}Z$`).MatchString(pdfDate(time.Now())) {
		t.Fatal(pdfDate(time.Now()))
	}
}

// The coordinate invariant the whole approach rests on: pdfjs' text-item transform is the
// glyph's point in PDF user space, origin bottom-left, no flip. Runs pdfjs in the real browser.
func TestLocateCoordinateInvariant(t *testing.T) {
	browser := needBrowser(t)
	bctx, cancel := NewBrowser(context.Background(), browser)
	defer cancel()
	pos, err := Locate(bctx, crafted(), []string{tok0, tok1, missing})
	if err != nil {
		t.Fatal(err)
	}
	if len(pos) != 2 {
		t.Fatalf("both drawn tokens located, the missing one not: %+v", pos)
	}
	for tok, want := range map[string]Pos{tok0: p0, tok1: p1} {
		got := pos[tok]
		if got.PageIndex != want.PageIndex || math.Abs(got.X-want.X) > 2 || math.Abs(got.Y-want.Y) > 2 {
			t.Fatalf("readback of %s %+v should match the drawn point %+v", tok, got, want)
		}
	}
}

func needBrowser(t *testing.T) string {
	t.Helper()
	b := FindBrowser()
	if b == "" {
		t.Skip("no Chrome, Chromium or Edge installed: the PDF path cannot be exercised here")
	}
	if !HasPdfjs() {
		t.Skip("no pdfjs bundle embedded: run `make pdfjs` first")
	}
	return b
}
