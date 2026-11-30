package pdf

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"sort"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// Compact folds byte-identical embedded font programs into one object — the standard
// duplicate-resource optimisation. WebKitGTK prints through Skia's PDF backend, which embeds the
// WHOLE font file (no subsetting) once per font use: four review pages came out at 3.3 MB, the
// same 757 KB DejaVu Sans six times over. Folding keeps one copy per distinct font, whatever the
// page count. It returns pdfBytes untouched when there is nothing to fold, and the number of
// font programs it dropped.
func Compact(pdfBytes []byte) ([]byte, int, error) {
	c := context.Background()
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	ctx, err := api.ReadValidateAndOptimize(c, bytes.NewReader(pdfBytes), conf, nil)
	if err != nil {
		return pdfBytes, 0, err
	}
	nrs := make([]int, 0, len(ctx.Table))
	for nr := range ctx.Table {
		nrs = append(nrs, nr)
	}
	sort.Ints(nrs) // the lowest object number of a group is kept, deterministically
	canonical := map[[32]byte]types.IndirectRef{}
	var dropped []int
	for _, nr := range nrs {
		e := ctx.Table[nr]
		if e == nil || e.Free {
			continue
		}
		d, ok := e.Object.(types.Dict)
		if !ok || d.Type() == nil || *d.Type() != "FontDescriptor" {
			continue
		}
		for _, key := range []string{"FontFile", "FontFile2", "FontFile3"} {
			ir, ok := d[key].(types.IndirectRef)
			if !ok {
				continue
			}
			sd, _, err := ctx.DereferenceStreamDict(ir)
			if err != nil || sd == nil || len(sd.Raw) == 0 {
				continue
			}
			h := sha256.New()
			fmt.Fprintf(h, "%s|%v|%v|%v|%v|", key, sd.Dict["Filter"], sd.Dict["Subtype"], sd.Dict["Length1"], sd.Dict["Length2"])
			h.Write(sd.Raw)
			var sum [32]byte
			copy(sum[:], h.Sum(nil))
			if first, seen := canonical[sum]; !seen {
				canonical[sum] = ir
			} else if first.ObjectNumber != ir.ObjectNumber {
				d[key] = first
				dropped = append(dropped, ir.ObjectNumber.Value())
			}
		}
	}
	if len(dropped) == 0 {
		return pdfBytes, 0, nil
	}
	for _, nr := range dropped {
		if err := ctx.FreeObject(nr); err != nil {
			return pdfBytes, 0, err
		}
	}
	var out bytes.Buffer
	if err := api.WriteContext(c, ctx, &out); err != nil {
		return pdfBytes, 0, err
	}
	return out.Bytes(), len(dropped), nil
}
