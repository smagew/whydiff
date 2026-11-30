package pdf

import (
	"testing"
)

// An engine that drops the print's links (WebKitGTK) still gives a PDF whose question links
// work: a link over the marked text, jumping to the target's page — and a PDF that already
// carries links is not given a second set.
func TestRestoreLinks(t *testing.T) {
	// Page 1 holds the link (start and end tokens), page 2 its target.
	pdfBytes := craftPDF([]struct {
		tok  string
		x, y float64
	}{{"WDLKASKLDW", 100, 700}, {"WDLTATLDW", 60, 500}})
	pos := map[string]Pos{
		"WDLKASKLDW": {PageIndex: 0, X: 100, Y: 700, H: 3},
		"WDLKAEKLDW": {PageIndex: 0, X: 130, Y: 700, H: 3},
		"WDLTATLDW":  {PageIndex: 1, X: 60, Y: 500, H: 3},
	}
	res := helperResult{Links: []LinkPlace{{Start: "WDLKASKLDW", End: "WDLKAEKLDW", Target: "WDLTATLDW", Scale: 13.0 / 4}}, Positions: pos}

	if ls, err := ReadLinks(pdfBytes); err != nil || len(ls) != 0 {
		t.Fatalf("the printed fixture carries no link: %v %v", ls, err)
	}
	once := restoreLinks(pdfBytes, res)
	ls, err := ReadLinks(once)
	if err != nil {
		t.Fatal(err)
	}
	if len(ls) != 1 || ls[0].PageIndex != 0 || ls[0].DestPage != 1 {
		t.Fatalf("one link on page 1 jumping to page 2: %+v", ls)
	}
	r := ls[0].Rect
	if r[0] > 100 || r[2] < 130 || r[1] > 691 || r[3] < 700 {
		t.Fatalf("the link covers its text, start to end, the line below the glyph: %v", r)
	}
	twice := restoreLinks(once, res)
	if ls, _ := ReadLinks(twice); len(ls) != 1 {
		t.Fatalf("a PDF that has links keeps exactly those: %+v", ls)
	}
	if ls, _ := ReadLinks(restoreLinks(pdfBytes, helperResult{Links: res.Links, Positions: map[string]Pos{}})); len(ls) != 0 {
		t.Fatalf("a link whose tokens did not print is not invented: %+v", ls)
	}
}
