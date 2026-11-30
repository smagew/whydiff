package pdf

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// The helper side of HelperCmd: one process, one hidden system WebView, driven from a goroutine
// while the main thread runs the platform's event loop (the WebView must live there).

func init() {
	// The system WebView must be created and run on the process's main thread (AppKit insists;
	// GTK and Win32 want the thread that created it). Locking in init keeps main — and with it
	// RunHelper — on the main thread.
	runtime.LockOSThread()
}

// engine is one platform's hidden WebView. newEngine and run are called on the main thread;
// load, eval and print may be called from any goroutine (each implementation hops to its UI
// thread). Every outcome comes back as an event (see emit).
type engine interface {
	load(url string)
	eval(js string)
	print(path string)
	// postJS is a JS expression for a function that hands one string to the native side,
	// which emits it as a "message" event.
	postJS() string
	run() // never returns
}

// Viewport of the hidden WebView, as the Chrome path used (the print layout follows the page
// width of A4 anyway).
const viewW, viewH = 1400, 1000

// Event kinds an engine emits.
const (
	evLoaded      = "loaded"
	evLoadFailed  = "loadfailed"
	evMessage     = "message"
	evPrinted     = "printed"
	evPrintFailed = "printfailed"
	evCrashed     = "crashed"
)

type event struct{ kind, data string }

var events = make(chan event, 256)

// emit is how an engine reports back; safe from any thread. Nothing blocks the UI thread: an
// event nobody can take is dropped (the driver only waits for what it asked for).
func emit(kind, data string) {
	select {
	case events <- event{kind, data}:
	default:
	}
}

// Limits that keep a misbehaving engine from filling the disk or hanging forever (a runaway
// AppKit print once grew a PDF past 1 GB). The caller has its own, longer, deadline.
var (
	maxPDFBytes  int64 = 256 << 20
	helperBudget       = 150 * time.Second
)

// RunHelper is the print helper's main: it never returns (the process exits with the outcome).
// It must be called on the main thread, before anything else touches the UI toolkit.
//
//	__pdf-print --url <page> --dir <out> [--tab <tab>] [--all]
//	    print the viewer at <page> to <out>/print.pdf, locate its notes, write <out>/result.json
//	__pdf-print --locate <file.pdf> --tokens <json> --dir <out>
//	    only locate the tokens in an existing PDF
func RunHelper(args []string) int {
	fl := flag.NewFlagSet(HelperCmd, flag.ContinueOnError)
	pageURL := fl.String("url", "", "the page to print")
	dir := fl.String("dir", "", "where to write print.pdf and result.json")
	tab := fl.String("tab", "", "the tab to print")
	all := fl.Bool("all", false, "print every tab")
	locate := fl.String("locate", "", "only locate tokens in this PDF")
	tokens := fl.String("tokens", "[]", "the tokens to locate (JSON array)")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || (*pageURL == "") == (*locate == "") {
		fmt.Fprintln(os.Stderr, helperPrefix+"usage: "+HelperCmd+" (--url <page> | --locate <pdf> --tokens <json>) --dir <out>")
		return 2
	}
	d := &driver{dir: *dir, out: filepath.Join(*dir, printedName)}
	go d.watchdog()
	eng, err := newEngine(viewW, viewH)
	if err != nil {
		d.fail(err)
	}
	d.eng = eng
	go func() {
		var err error
		if *locate != "" {
			err = d.locateOnly(*locate, *tokens)
		} else {
			err = d.printPage(*pageURL, Scope{Tab: *tab, All: *all})
		}
		if err != nil {
			d.fail(err)
		}
		os.Exit(0)
	}()
	eng.run()
	return 0
}

type driver struct {
	eng      engine
	dir, out string
	mu       sync.Mutex
	stage    string
}

func (d *driver) setStage(s string) { d.mu.Lock(); d.stage = s; d.mu.Unlock() }
func (d *driver) getStage() string  { d.mu.Lock(); defer d.mu.Unlock(); return d.stage }

// fail ends the helper with the reason on its last stderr line, which the caller shows.
func (d *driver) fail(err error) {
	fmt.Fprintln(os.Stderr, helperPrefix+err.Error())
	os.Exit(1)
}

// watchdog stops a print that runs away (the file keeps growing) or a step that never ends.
func (d *driver) watchdog() {
	start := time.Now()
	for range time.Tick(250 * time.Millisecond) {
		if st, err := os.Stat(d.out); err == nil && st.Size() > maxPDFBytes {
			_ = os.Remove(d.out)
			d.fail(fmt.Errorf("the printed PDF grew past %d MB while %s — stopped", maxPDFBytes>>20, d.getStage()))
		}
		if time.Since(start) > helperBudget {
			_ = os.Remove(d.out)
			d.fail(fmt.Errorf("the system WebView did not finish in %s (stuck while %s)", helperBudget, d.getStage()))
		}
	}
}

// wait returns the next event of kind want, failing on an engine failure or after timeout.
func wait(want string, timeout time.Duration) (string, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	for {
		select {
		case ev := <-events:
			switch ev.kind {
			case want:
				return ev.data, nil
			case evLoadFailed:
				return "", fmt.Errorf("the page did not load: %s", ev.data)
			case evPrintFailed:
				return "", fmt.Errorf("the system print failed: %s", ev.data)
			case evCrashed:
				return "", fmt.Errorf("the system WebView stopped: %s", ev.data)
			}
		case <-t.C:
			return "", fmt.Errorf("timed out after %s", timeout)
		}
	}
}

func (d *driver) load(url string) error {
	d.eng.load(url)
	_, err := wait(evLoaded, 30*time.Second)
	return err
}

// runJS runs body (the body of an async JS function) in the page and returns what it returned,
// as JSON. The result comes back through the engine's message channel, so each engine only has
// to start a script — no engine-specific result plumbing.
func (d *driver) runJS(body string, timeout time.Duration, out any) error {
	js := `(async () => {
  const post = ` + d.eng.postJS() + `
  try {
    const value = await (async () => {` + body + `})()
    post(JSON.stringify({ ok: true, value: value === undefined ? null : value }))
  } catch (e) {
    post(JSON.stringify({ ok: false, error: String((e && e.message) || e) }))
  }
})(); void 0`
	d.eng.eval(js)
	raw, err := wait(evMessage, timeout)
	if err != nil {
		return err
	}
	var res struct {
		OK    bool            `json:"ok"`
		Value json.RawMessage `json:"value"`
		Error string          `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return fmt.Errorf("unreadable answer from the page: %w", err)
	}
	if !res.OK {
		return errors.New(res.Error)
	}
	if out != nil {
		return json.Unmarshal(res.Value, out)
	}
	return nil
}

// printPage is the export: load the viewer, lay the scope out for print with note locators,
// print to file, then find the locators in that file.
func (d *driver) printPage(pageURL string, scope Scope) error {
	d.setStage("loading the review")
	if err := d.load(pageURL); err != nil {
		return err
	}
	d.setStage("preparing the page for print")
	prep, _ := json.Marshal(map[string]any{"tab": nullable(scope.Tab), "all": scope.All, "forComments": true})
	var prepared struct {
		Manifest []Place     `json:"manifest"`
		Links    []LinkPlace `json:"links"`
	}
	err := d.runJS(`
    for (let i = 0; i < 300 && typeof window.__whydiffPreparePrint !== 'function'; i++) await new Promise((r) => setTimeout(r, 50))
    if (typeof window.__whydiffPreparePrint !== 'function') throw new Error('the page has no print API (window.__whydiffPreparePrint)')
    const manifest = (await window.__whydiffPreparePrint(`+string(prep)+`)) || []
    const links = (window.__whydiffPrintLinks && window.__whydiffPrintLinks()) || []
    if (document.fonts && document.fonts.ready) await document.fonts.ready
    return { manifest, links }`, 60*time.Second, &prepared)
	if err != nil {
		return fmt.Errorf("preparing the page for print: %w", err)
	}
	manifest := prepared.Manifest
	d.setStage("printing")
	d.eng.print(d.out)
	if _, err := wait(evPrinted, 90*time.Second); err != nil {
		_ = os.Remove(d.out)
		return fmt.Errorf("printing: %w", err)
	}
	if st, err := os.Stat(d.out); err != nil || st.Size() == 0 {
		return errors.New("the system print produced no file")
	}
	res := helperResult{Manifest: manifest, Links: prepared.Links}
	if len(manifest) > 0 || len(prepared.Links) > 0 {
		var tokens []string
		for _, m := range manifest {
			tokens = append(tokens, m.Token)
		}
		for _, l := range prepared.Links {
			tokens = append(tokens, l.Start, l.End, l.Target)
		}
		pdfBytes, err := os.ReadFile(d.out)
		if err != nil {
			return err
		}
		pos, err := d.locate(pdfBytes, tokens)
		if err != nil {
			// The PDF is good; only the comments are lost. Say why instead of failing it.
			res.LocateErr = err.Error()
		}
		res.Positions = pos
	}
	return d.writeResult(res)
}

func (d *driver) locateOnly(pdfPath, tokensJSON string) error {
	var tokens []string
	if err := json.Unmarshal([]byte(tokensJSON), &tokens); err != nil {
		return fmt.Errorf("--tokens: %w", err)
	}
	b, err := os.ReadFile(pdfPath)
	if err != nil {
		return err
	}
	pos, err := d.locate(b, tokens)
	res := helperResult{Positions: pos}
	if err != nil {
		res.LocateErr = err.Error()
	}
	return d.writeResult(res)
}

func (d *driver) writeResult(res helperResult) error {
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d.dir, resultName), b, 0o600)
}

// locatePage runs the token search of the Electron app's locateTokens: the text items of every
// page are concatenated, each character mapped back to its item, and a token's position is its
// item's transform[4], transform[5]. Minimal getDocument options on purpose.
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
        found[tok] = { page: p - 1, x: it.transform[4], y: it.transform[5], h: Math.abs(it.transform[3]) || it.height || 0 }
      }
    }
  } finally {
    await pdf.destroy()
  }
  return found
}
window.__ready = true
</script>`

// locate serves pdfjs and the PDF on a loopback port, loads the locate page into the same
// WebView and runs the search there. pdfjs runs in the WebView, not in Go: Go PDF text
// extractors cannot decode the subset CID fonts browsers embed (one found 0 of 4 locators).
func (d *driver) locate(pdfBytes []byte, tokens []string) (map[string]Pos, error) {
	if !HasPdfjs() {
		return nil, errNoPdfjs
	}
	d.setStage("locating the notes in the PDF")
	sub, _ := fs.Sub(pdfjsFS, "pdfjs")
	files := http.FileServer(http.FS(sub))
	mux := http.NewServeMux()
	mux.HandleFunc("/locate.html", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(locatePage))
	})
	mux.HandleFunc("/doc.pdf", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdfBytes)
	})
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

	if err := d.load("http://" + ln.Addr().String() + "/locate.html"); err != nil {
		return nil, fmt.Errorf("locate tokens: %w", err)
	}
	if tokens == nil {
		tokens = []string{}
	}
	tj, _ := json.Marshal(tokens)
	found := map[string]Pos{}
	err = d.runJS(`
    for (let i = 0; i < 400 && window.__ready !== true; i++) await new Promise((r) => setTimeout(r, 50))
    if (window.__ready !== true) throw new Error('pdfjs did not start in the WebView')
    return await window.__locate(`+string(tj)+`)`, 60*time.Second, &found)
	if err != nil {
		return nil, fmt.Errorf("locate tokens: %w", err)
	}
	return found, nil
}
