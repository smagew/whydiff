package pdf

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// pdfjs-dist's browser build (pdf.min.mjs + pdf.worker.min.mjs, 4.10.38), copied in from
// app/node_modules by `make pdfjs` and not committed. Without it the app still builds and still
// prints; the notes then cannot become comments and the export says so.
//
//go:embed pdfjs
var pdfjsFS embed.FS

// HasPdfjs says whether this binary carries the pdfjs bundle Locate needs.
func HasPdfjs() bool {
	_, err := fs.Stat(pdfjsFS, "pdfjs/pdf.min.mjs")
	_, err2 := fs.Stat(pdfjsFS, "pdfjs/pdf.worker.min.mjs")
	return err == nil && err2 == nil
}

// locatePage runs the token search of the Electron app's locateTokens inside the browser: the
// text items of every page are concatenated, each character mapped back to its item, and a
// token's position is its item's transform[4], transform[5]. Minimal getDocument options on
// purpose (see .claude/rules/gotchas.md, "pdfjs: keep getDocument options minimal").
const locatePage = `<!doctype html><meta charset="utf-8"><title>locate</title>
<script type="module">
import * as pdfjs from './pdf.min.mjs'
pdfjs.GlobalWorkerOptions.workerSrc = './pdf.worker.min.mjs'
window.__locate = async (tokens) => {
  const data = new Uint8Array(await (await fetch('./doc.pdf')).arrayBuffer())
  const pdf = await pdfjs.getDocument({ data, verbosity: 0 }).promise
  const want = new Set(tokens), found = {}
  try {
    for (let p = 1; p <= pdf.numPages && Object.keys(found).length < want.size; p++) {
      const page = await pdf.getPage(p)
      const { items } = await page.getTextContent({ disableNormalization: true })
      let concat = ''
      const owner = []
      items.forEach((it, i) => { const s = it.str || ''; for (let k = 0; k < s.length; k++) owner.push(i); concat += s })
      for (const tok of want) {
        if (found[tok]) continue
        const at = concat.indexOf(tok)
        if (at < 0) continue
        const it = items[owner[at]]
        found[tok] = { page: p - 1, x: it.transform[4], y: it.transform[5] }
      }
    }
  } finally {
    await pdf.destroy()
  }
  return JSON.stringify(found)
}
window.__ready = true
</script>`

// Locate reads each token's rendered position back out of pdfBytes, using pdfjs in a new tab
// of the browser behind browserCtx (a chromedp context). Tokens that are not in the PDF are
// simply absent from the result.
func Locate(browserCtx context.Context, pdfBytes []byte, tokens []string) (map[string]Pos, error) {
	if !HasPdfjs() {
		return nil, errors.New("this build carries no pdfjs bundle (run `make pdfjs` before building)")
	}
	sub, _ := fs.Sub(pdfjsFS, "pdfjs")
	mux := http.NewServeMux()
	mux.HandleFunc("/locate.html", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(locatePage))
	})
	mux.HandleFunc("/doc.pdf", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdfBytes)
	})
	files := http.FileServer(http.FS(sub))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript") // module scripts need a JS MIME type
		files.ServeHTTP(w, r)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	if tokens == nil {
		tokens = []string{}
	}
	tj, _ := json.Marshal(tokens)
	tab, cancel := chromedp.NewContext(browserCtx)
	defer cancel()
	var raw string
	err = chromedp.Run(tab,
		chromedp.Navigate("http://"+ln.Addr().String()+"/locate.html"),
		chromedp.Poll(`window.__ready === true`, nil, chromedp.WithPollingTimeout(20*time.Second)),
		chromedp.Evaluate(`window.__locate(`+string(tj)+`)`, &raw, awaitPromise),
	)
	if err != nil {
		return nil, fmt.Errorf("locate tokens: %w", err)
	}
	found := map[string]Pos{}
	if err := json.Unmarshal([]byte(raw), &found); err != nil {
		return nil, fmt.Errorf("locate tokens: %w", err)
	}
	return found, nil
}

func awaitPromise(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
	return p.WithAwaitPromise(true)
}

// Scope is what to print: one tab (the viewer's PDF button sends its tab), or every tab.
type Scope struct {
	Tab string `json:"tab"`
	All bool   `json:"all"`
}

// Report is what happened to the notes: how many were expected to become comments, how many
// did, how many anchors were found of how many, and why not, when not.
type Report struct {
	Expected int
	Added    int
	Located  int
	Total    int
	Warns    []string
	Err      string
}

// Incomplete says whether notes were expected but not all of them became comments — the case
// the user must be told about instead of quietly getting a comment-less PDF.
func (r Report) Incomplete() bool { return r.Expected > 0 && (r.Err != "" || r.Added < r.Expected) }

// NewBrowser starts a headless browser at browserPath and returns its chromedp context. Cancel
// it to close the browser.
func NewBrowser(parent context.Context, browserPath string) (context.Context, context.CancelFunc) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(browserPath), chromedp.WindowSize(1400, 1000),
		// A cold first start of a current Chrome can take well over chromedp's 20 s default.
		chromedp.WSURLReadTimeout(90*time.Second))
	actx, acancel := chromedp.NewExecAllocator(parent, opts...)
	bctx, bcancel := chromedp.NewContext(actx)
	return bctx, func() { bcancel(); acancel() }
}

// Export prints the map served at pageURL to PDF and turns its notes into comments. The print
// options are fixed for stable geometry (docs/pdf-export.md): A4 portrait, backgrounds on,
// 0.4in margins, CSS page size ignored, no header or footer.
//
// It fails only when there is no PDF at all. When the comment step fails it returns the printed
// PDF anyway — the clean layout with questions as links — and puts the reason in the report:
// a note that cannot become a comment is otherwise dropped silently (the comment path prints no
// footnotes).
func Export(parent context.Context, browserPath, pageURL string, scope Scope, now time.Time) ([]byte, Report, error) {
	var rep Report
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	bctx, closeBrowser := NewBrowser(ctx, browserPath)
	defer closeBrowser()

	var raw string
	var printed []byte
	prep, _ := json.Marshal(map[string]any{"tab": nullable(scope.Tab), "all": scope.All, "forComments": true})
	err := chromedp.Run(bctx,
		chromedp.EmulateViewport(1400, 1000),
		chromedp.Navigate(pageURL),
		// Wait for the viewer's print API, then lay the chosen scope out for a clean print and
		// get back the note manifest (one locator token per annotated place).
		chromedp.Poll(`typeof window.__whydiffPreparePrint === 'function'`, nil, chromedp.WithPollingTimeout(15*time.Second)),
		chromedp.Evaluate(`(async () => JSON.stringify((await window.__whydiffPreparePrint(`+string(prep)+`)) || []))()`, &raw, awaitPromise),
		chromedp.ActionFunc(func(ctx context.Context) error {
			var e error
			printed, _, e = page.PrintToPDF().
				WithPaperWidth(8.27).WithPaperHeight(11.69).WithLandscape(false).
				WithPrintBackground(true).WithScale(1).
				WithMarginTop(0.4).WithMarginBottom(0.4).WithMarginLeft(0.4).WithMarginRight(0.4).
				WithPreferCSSPageSize(false).WithDisplayHeaderFooter(false).
				Do(ctx)
			return e
		}),
	)
	if err != nil {
		return nil, rep, fmt.Errorf("print to PDF: %w", err)
	}
	var manifest []Place
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		manifest = nil
	}
	for _, m := range manifest {
		rep.Expected += len(m.Notes)
	}
	if len(manifest) == 0 {
		return printed, rep, nil
	}
	tokens := make([]string, len(manifest))
	for i, m := range manifest {
		tokens[i] = m.Token
	}
	pos, err := Locate(bctx, printed, tokens)
	if err != nil {
		rep.Err = err.Error()
		return printed, rep, nil
	}
	out, res, err := Annotate(printed, manifest, pos, now, func(w string) { rep.Warns = append(rep.Warns, w) })
	rep.Added, rep.Located, rep.Total = res.Added, res.Located, res.Total
	if err != nil {
		rep.Err = err.Error()
		return printed, rep, nil
	}
	return out, rep, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
