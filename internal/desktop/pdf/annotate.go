// Package pdf turns a printed whydiff review into a PDF whose review NOTES are real PDF comment
// annotations — the kind a reader lists in its Comments panel — each placed where its anchor
// actually rendered. docs/pdf-export.md is the contract; read it before changing anything here.
//
// A WebView's print-to-PDF preserves at most link annotations, so comments are added afterwards:
// the viewer paints an invisible-but-real locator token at each note's place, the page is
// printed by the system WebView (helper.go), pdfjs (run in that same WebView) reads each token's
// position back out of the produced PDF, and pdfcpu adds a /Text (+ /Popup) annotation there. Reading the position from
// the finished PDF survives forced page breaks and diagram fit-scaling with no px→point math.
package pdf

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// Note is one review note that becomes a comment.
type Note struct {
	Contents string `json:"contents"`
	Author   string `json:"author"`
	NM       string `json:"nm"`
}

// Place is one annotated place of the viewer's manifest (placeLocators): the locator token
// painted there and the notes anchored to it.
type Place struct {
	Token     string `json:"token"`
	AnchorKey string `json:"anchorKey"`
	Notes     []Note `json:"notes"`
}

// Pos is where a token rendered: its 0-based page and its baseline point in PDF user space
// (points, origin bottom-left) — pdfjs' text-item transform[4], transform[5], unflipped.
type Pos struct {
	PageIndex int     `json:"page"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	H         float64 `json:"h,omitempty"` // the glyph's font height, in points (transform[3])
}

const icon = 18.0 // the comment marker's side, in points

// pdfDate is a PDF date string, D:YYYYMMDDHHmmSSZ (readers sort the Comments panel by /M).
func pdfDate(t time.Time) string { return t.UTC().Format("D:20060102150405Z") }

// annot is a pre-built annotation dict handed to pdfcpu, which registers it and links it into
// the page's /Annots. It renders exactly the keys the Electron app's pdf-lib path wrote.
type annot struct {
	typ  model.AnnotationType
	rect types.Rectangle
	id   string
	dict types.Dict
}

func (a annot) RenderDict(_ context.Context, _ *model.XRefTable, pageIndRef *types.IndirectRef) (types.Dict, error) {
	if pageIndRef != nil && a.typ == model.AnnText {
		a.dict["P"] = *pageIndRef
	}
	return a.dict, nil
}
func (a annot) Type() model.AnnotationType { return a.typ }
func (a annot) Rectangle() types.Rectangle { return a.rect }
func (a annot) RectString() string         { return a.rect.String() }
func (a annot) APObjNrInt() int            { return 0 }
func (a annot) ID() string                 { return a.id }
func (a annot) Content() string            { return "" }
func (a annot) ContentString() string      { return "" }
func (a annot) CustomTypeString() string   { return "" }

func textString(s string) types.StringLiteral {
	esc, err := types.EscapedUTF16String(s)
	if err != nil {
		return types.StringLiteral("")
	}
	return types.StringLiteral(*esc)
}

func rectArray(llx, lly, urx, ury float64) types.Array {
	return types.Array{types.Float(llx), types.Float(lly), types.Float(urx), types.Float(ury)}
}

// Result is the outcome of annotating: how many comments were added, how many locator tokens
// were found of how many expected.
type Result struct {
	Added   int
	Located int
	Total   int
}

// Annotate injects a /Text comment (with a /Popup) for every note in manifest at the position
// its token rendered (pos, from Locate). Notes sharing an anchor are stacked down the page so
// they do not overlap. A token that did not render — its place was on a tab that did not print —
// is skipped and warned, never fabricated.
func Annotate(pdfBytes []byte, manifest []Place, pos map[string]Pos, now time.Time, warn func(string)) ([]byte, Result, error) {
	if warn == nil {
		warn = func(string) {}
	}
	res := Result{Total: len(manifest)}
	for _, m := range manifest {
		if _, ok := pos[m.Token]; ok {
			res.Located++
		}
	}
	c := context.Background()
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	ctx, err := api.ReadValidateAndOptimize(c, bytes.NewReader(pdfBytes), conf, nil)
	if err != nil {
		return nil, res, fmt.Errorf("read the printed PDF: %w", err)
	}
	dims, err := ctx.PageDims(c)
	if err != nil {
		return nil, res, fmt.Errorf("read page sizes: %w", err)
	}
	usedNM := map[string]bool{}
	date := types.StringLiteral(pdfDate(now))
	for _, m := range manifest {
		at, ok := pos[m.Token]
		if !ok {
			warn(fmt.Sprintf("whydiff: locator %s (%s) did not render — skipping %d comment(s)", m.Token, m.AnchorKey, len(m.Notes)))
			continue
		}
		pageNr := at.PageIndex + 1
		if at.PageIndex < 0 || pageNr > ctx.PageCount {
			warn(fmt.Sprintf("whydiff: locator %s points at missing page %d", m.Token, at.PageIndex))
			continue
		}
		height := dims[at.PageIndex].Height
		y0 := math.Max(2, math.Min(at.Y, height-icon-2))
		for i, n := range m.Notes {
			pageDict, pageRef, _, err := ctx.PageDict(c, pageNr, false)
			if err != nil {
				return nil, res, fmt.Errorf("page %d: %w", pageNr, err)
			}
			oy := math.Max(2, y0-float64(i)*(icon+4)) // stack notes on one anchor down the page
			nm := n.NM
			if nm == "" {
				nm = fmt.Sprintf("%s-%d", m.Token, i)
			}
			for k := 2; usedNM[nm]; k++ { // pdfcpu refuses two annotations with one /NM
				nm = fmt.Sprintf("%s~%d", n.NM, k)
			}
			usedNM[nm] = true
			author := n.Author
			if author == "" {
				author = "whydiff"
			}
			text := annot{typ: model.AnnText, rect: *types.NewRectangle(at.X, oy, at.X+icon, oy+icon), id: nm, dict: types.Dict{
				"Type":     types.Name("Annot"),
				"Subtype":  types.Name("Text"),
				"Rect":     rectArray(at.X, oy, at.X+icon, oy+icon),
				"Contents": textString(n.Contents),
				"T":        textString(author),
				"Subj":     textString("Note"),
				"Name":     types.Name("Comment"),
				"NM":       textString(nm),
				"M":        date,
				"F":        types.Integer(4), // Print: the marker is kept when the PDF is printed
				"CA":       types.Float(1),
				"Open":     types.Boolean(false),
			}}
			textRef, textDict, err := pdfcpu.AddAnnotation(c, ctx, pageRef, pageDict, pageNr, text, false)
			if err != nil {
				return nil, res, fmt.Errorf("add comment on page %d: %w", pageNr, err)
			}
			pr := rectArray(at.X+icon, math.Max(2, oy-90), at.X+icon+200, oy+icon)
			popup := annot{typ: model.AnnPopup, rect: *types.NewRectangle(at.X+icon, math.Max(2, oy-90), at.X+icon+200, oy+icon), id: nm + "#popup", dict: types.Dict{
				"Type":    types.Name("Annot"),
				"Subtype": types.Name("Popup"),
				"Rect":    pr,
				"Open":    types.Boolean(false),
				"Parent":  *textRef,
			}}
			popupRef, _, err := pdfcpu.AddAnnotation(c, ctx, pageRef, pageDict, pageNr, popup, false)
			if err != nil {
				return nil, res, fmt.Errorf("add comment popup on page %d: %w", pageNr, err)
			}
			textDict["Popup"] = *popupRef
			res.Added++
		}
	}
	var out bytes.Buffer
	if err := api.WriteContext(c, ctx, &out); err != nil {
		return nil, res, fmt.Errorf("write the annotated PDF: %w", err)
	}
	return out.Bytes(), res, nil
}

// Comment is a /Text annotation read back out of a PDF — for tests and round-trip checks,
// asserting against the produced bytes rather than anything internal.
type Comment struct {
	PageIndex int
	Contents  string
	Author    string
	Name      string
	NM        string
	M         string
	F         int
	HasPopup  bool
	X, Y      float64
}

// ReadComments lists every /Text annotation in a PDF.
func ReadComments(pdfBytes []byte) ([]Comment, error) {
	c := context.Background()
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	ctx, err := api.ReadValidateAndOptimize(c, bytes.NewReader(pdfBytes), conf, nil)
	if err != nil {
		return nil, err
	}
	str := func(d types.Dict, k string) string {
		o, ok := d.Find(k)
		if !ok {
			return ""
		}
		o, _ = ctx.Dereference(o)
		switch v := o.(type) {
		case types.StringLiteral:
			s, _ := types.StringLiteralToString(v)
			return s
		case types.HexLiteral:
			s, _ := types.HexLiteralToString(v)
			return s
		case types.Name:
			return v.Value()
		}
		return ""
	}
	var out []Comment
	for p := 1; p <= ctx.PageCount; p++ {
		pd, _, _, err := ctx.PageDict(c, p, false)
		if err != nil {
			return nil, err
		}
		o, ok := pd.Find("Annots")
		if !ok {
			continue
		}
		arr, err := ctx.DereferenceArray(o)
		if err != nil {
			return nil, err
		}
		for _, ao := range arr {
			d, err := ctx.DereferenceDict(ao)
			if err != nil || d == nil || str(d, "Subtype") != "Text" {
				continue
			}
			cm := Comment{PageIndex: p - 1, Contents: str(d, "Contents"), Author: str(d, "T"), Name: str(d, "Name"), NM: str(d, "NM"), M: str(d, "M")}
			if f, ok := d.Find("F"); ok {
				if n, ok := f.(types.Integer); ok {
					cm.F = n.Value()
				}
			}
			_, cm.HasPopup = d.Find("Popup")
			if ro, ok := d.Find("Rect"); ok {
				if ra, err := ctx.DereferenceArray(ro); err == nil && len(ra) == 4 {
					cm.X, cm.Y = num(ra[0]), num(ra[1])
				}
			}
			out = append(out, cm)
		}
	}
	return out, nil
}

func num(o types.Object) float64 {
	switch v := o.(type) {
	case types.Float:
		return v.Value()
	case types.Integer:
		return float64(v.Value())
	}
	return math.NaN()
}
