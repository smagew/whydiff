package pdf

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// pdfWithFonts writes a one-page PDF whose page uses one TrueType font per entry of programs,
// each with its own embedded font program (FontFile2) — the way WebKitGTK's Skia backend
// embeds the same whole font again for every use. The font dicts differ (widths), as Skia's do,
// so pdfcpu's own optimisation does not merge them.
func pdfWithFonts(programs []string) []byte {
	var objs []string
	// 1 catalog, 2 pages, 3 page, 4 content, then per font: font, descriptor, program.
	var res, text strings.Builder
	for i := range programs {
		fmt.Fprintf(&res, "/F%d %d 0 R ", i, 5+3*i)
		fmt.Fprintf(&text, "BT /F%d 12 Tf 72 %d Td (Hi) Tj ET ", i, 700-20*i)
	}
	objs = append(objs,
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << "+res.String()+">> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", text.Len(), text.String()),
	)
	for i, prog := range programs {
		objs = append(objs,
			fmt.Sprintf("<< /Type /Font /Subtype /TrueType /BaseFont /AAAAAA+Fake /FirstChar 72 /LastChar 105 /Widths [%s] /FontDescriptor %d 0 R >>", strings.Repeat(fmt.Sprintf("%d ", 500+i), 34), 6+3*i),
			fmt.Sprintf("<< /Type /FontDescriptor /FontName /AAAAAA+Fake /Flags 32 /FontBBox [0 0 1000 1000] /ItalicAngle 0 /Ascent 900 /Descent -200 /CapHeight 700 /StemV 80 /FontFile2 %d 0 R >>", 7+3*i),
			fmt.Sprintf("<< /Length %d /Length1 %d >>\nstream\n%s\nendstream", len(prog), len(prog), prog),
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

// fontPrograms lists the object numbers of the font programs the page's fonts reference.
func fontPrograms(t *testing.T, pdfBytes []byte) []int {
	t.Helper()
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	ctx, err := api.ReadValidateAndOptimize(context.Background(), bytes.NewReader(pdfBytes), conf, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, e := range ctx.Table {
		if e == nil || e.Free {
			continue
		}
		if d, ok := e.Object.(types.Dict); ok && d.Type() != nil && *d.Type() == "FontDescriptor" {
			if ir, ok := d["FontFile2"].(types.IndirectRef); ok {
				out = append(out, ir.ObjectNumber.Value())
			}
		}
	}
	return out
}

// Identical font programs are stored once and every font points at that copy; a different
// program is left alone; a PDF with nothing to fold comes back byte for byte.
func TestCompact(t *testing.T) {
	big := strings.Repeat("the same whole font file ", 4000)
	in := pdfWithFonts([]string{big, big, big, "a different font program"})
	if p := fontPrograms(t, in); len(p) != 4 {
		t.Fatalf("the fixture: pdfcpu alone keeps all four programs, got %v", p)
	}
	out, dropped, err := Compact(in)
	if err != nil {
		t.Fatal(err)
	}
	if dropped != 2 {
		t.Fatalf("two of the three identical programs are folded away, dropped %d", dropped)
	}
	if len(out) >= len(in)-2*len(big)/2 {
		t.Fatalf("the folded PDF must shed the duplicate programs: %d -> %d bytes", len(in), len(out))
	}
	progs := fontPrograms(t, out)
	distinct := map[int]bool{}
	for _, p := range progs {
		distinct[p] = true
	}
	if len(progs) != 4 || len(distinct) != 2 {
		t.Fatalf("four fonts, pointing at two programs (one shared, one their own): %v", progs)
	}
	if _, err := ReadComments(out); err != nil {
		t.Fatalf("the folded PDF still reads: %v", err)
	}

	plain := pdfWithFonts([]string{"one program", "another program"})
	same, dropped, err := Compact(plain)
	if err != nil || dropped != 0 || !bytes.Equal(same, plain) {
		t.Fatalf("nothing to fold: the PDF comes back untouched (dropped %d, err %v)", dropped, err)
	}
}
