package pdf

import (
	"bytes"
	"context"
	"fmt"
	"math"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// LinkPlace is one in-document link of the print, as the viewer marked it (placeLinkLocators):
// the locator tokens painted at the start and the end of the link's text and at its target.
type LinkPlace struct {
	Start  string  `json:"start"`
	End    string  `json:"end"`
	Target string  `json:"target"`
	Scale  float64 `json:"scale"` // the link text's font size over the glyph's
}

// Link is an internal link annotation of a PDF: where it is, and the page it jumps to.
type Link struct {
	PageIndex int
	Rect      [4]float64
	DestPage  int // 0-based; -1 when it is not an internal link or does not resolve
}

func readContext(pdfBytes []byte) (*model.Context, error) {
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	return api.ReadValidateAndOptimize(context.Background(), bytes.NewReader(pdfBytes), conf, nil)
}

// ReadLinks lists the internal (same-document) link annotations of a PDF.
func ReadLinks(pdfBytes []byte) ([]Link, error) {
	ctx, err := readContext(pdfBytes)
	if err != nil {
		return nil, err
	}
	c := context.Background()
	destPage := func(o types.Object) int {
		o, _ = ctx.Dereference(o)
		var arr types.Array
		switch v := o.(type) {
		case types.Array:
			arr = v
		case types.Name:
			arr, _ = ctx.DereferenceDestArray(c, string(v))
		case types.StringLiteral:
			s, _ := types.StringLiteralToString(v)
			arr, _ = ctx.DereferenceDestArray(c, s)
		case types.HexLiteral:
			s, _ := types.HexLiteralToString(v)
			arr, _ = ctx.DereferenceDestArray(c, s)
		case types.Dict: // a named destination may be a dict with /D
			if d, ok := v.Find("D"); ok {
				d, _ = ctx.Dereference(d)
				arr, _ = d.(types.Array)
			}
		}
		if len(arr) == 0 {
			return -1
		}
		ir, ok := arr[0].(types.IndirectRef)
		if !ok {
			return -1
		}
		n, err := ctx.PageNumber(c, ir.ObjectNumber.Value())
		if err != nil {
			return -1
		}
		return n - 1
	}
	var out []Link
	for p := 1; p <= ctx.PageCount; p++ {
		pd, _, _, err := ctx.PageDict(c, p, false)
		if err != nil {
			return nil, err
		}
		ao, ok := pd.Find("Annots")
		if !ok {
			continue
		}
		ao, _ = ctx.Dereference(ao)
		arr, _ := ao.(types.Array)
		for _, a := range arr {
			a, _ = ctx.Dereference(a)
			d, ok := a.(types.Dict)
			if !ok || d.Subtype() == nil || *d.Subtype() != "Link" {
				continue
			}
			l := Link{PageIndex: p - 1, DestPage: -1}
			if r, ok := d.Find("Rect"); ok {
				r, _ = ctx.Dereference(r)
				if ra, ok := r.(types.Array); ok && len(ra) == 4 {
					for i := range 4 {
						l.Rect[i] = num(ra[i])
					}
				}
			}
			if dst, ok := d.Find("Dest"); ok {
				l.DestPage = destPage(dst)
			} else if ac, ok := d.Find("A"); ok {
				ac, _ = ctx.Dereference(ac)
				if ad, ok := ac.(types.Dict); ok && ad.NameEntry("S") != nil && *ad.NameEntry("S") == "GoTo" {
					if dd, ok := ad.Find("D"); ok {
						l.DestPage = destPage(dd)
					}
				}
			}
			if l.DestPage >= 0 {
				out = append(out, l)
			}
		}
	}
	return out, nil
}

// AddLinks adds a PDF link for each place whose start and target tokens printed: a clickable
// area over the link's text (start to end token, one line high) that jumps to the target. It is
// how the in-document links of the print survive an engine that drops them (WebKitGTK); the
// caller only uses it when the printed file carries no internal link at all.
func AddLinks(pdfBytes []byte, links []LinkPlace, pos map[string]Pos) ([]byte, int, error) {
	if len(links) == 0 {
		return pdfBytes, 0, nil
	}
	ctx, err := readContext(pdfBytes)
	if err != nil {
		return pdfBytes, 0, err
	}
	c := context.Background()
	added := 0
	for i, l := range links {
		s, okS := pos[l.Start]
		t, okT := pos[l.Target]
		if !okS || !okT || s.PageIndex < 0 || s.PageIndex >= ctx.PageCount || t.PageIndex < 0 || t.PageIndex >= ctx.PageCount {
			continue
		}
		// The glyph is small and sits at the top of the link's line (an absolutely positioned
		// box keeps its line's top, not its baseline), so the link's text hangs below it.
		h := s.H * l.Scale
		if h <= 0 {
			h = 10
		}
		x2 := s.X + 2*h // a wrapped or unmarked end: a small area at the start
		if e, ok := pos[l.End]; ok && e.PageIndex == s.PageIndex && math.Abs(e.Y-s.Y) < h/2 && e.X > s.X {
			x2 = e.X
		}
		ury := s.Y + s.H
		lly := ury - 1.4*h // one line of the link text, its descenders included
		pageDict, pageRef, _, err := ctx.PageDict(c, s.PageIndex+1, false)
		if err != nil {
			return pdfBytes, 0, err
		}
		_, targetRef, _, err := ctx.PageDict(c, t.PageIndex+1, false)
		if err != nil {
			return pdfBytes, 0, err
		}
		llx, urx := s.X, x2
		link := annot{typ: model.AnnLink, rect: *types.NewRectangle(llx, lly, urx, ury), id: fmt.Sprintf("whydiff-link-%d", i), dict: types.Dict{
			"Type":    types.Name("Annot"),
			"Subtype": types.Name("Link"),
			"Rect":    rectArray(llx, lly, urx, ury),
			"Border":  types.Array{types.Integer(0), types.Integer(0), types.Integer(0)},
			"F":       types.Integer(4),
			// Jump to the top of the target line, keeping the reader's zoom (null left/zoom).
			"Dest": types.Array{*targetRef, types.Name("XYZ"), nil, types.Float(t.Y + t.H + 4), nil},
		}}
		if _, _, err := pdfcpu.AddAnnotation(c, ctx, pageRef, pageDict, s.PageIndex+1, link, false); err != nil {
			return pdfBytes, 0, fmt.Errorf("add link on page %d: %w", s.PageIndex+1, err)
		}
		added++
	}
	if added == 0 {
		return pdfBytes, 0, nil
	}
	var out bytes.Buffer
	if err := api.WriteContext(c, ctx, &out); err != nil {
		return pdfBytes, 0, err
	}
	return out.Bytes(), added, nil
}
