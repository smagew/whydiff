package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/smagew/whydiff/internal/desktop"
	"github.com/smagew/whydiff/internal/desktop/pdf"
)

// A saved analysis in a window of its own, LIVE: the map is served by `whydiff serve` against
// the project's repo, so the ask / instruct / options panel works, and the window's asset
// server proxies to it — the page keeps the app's origin, and with it the Wails bindings the
// viewer's in-app PDF button needs. If the server cannot start (repo gone, …) the saved
// self-contained HTML is shown instead: it always renders, with an inert ask panel.
//
// Wails v2 has one window per process, so each map window is a process of its own
// (`whydiff __map-window --analysis <id> [--work] [--print …]`), started by the main window.
// It stops its server when it closes.

// MapApp is a map window's bridge: window.go.main.MapApp.
type MapApp struct {
	*core
	id    int
	print *pdf.Scope // print through the system dialog once the page is ready (no-browser fallback)
}

func runMapWindow(args []string) int {
	fs := flag.NewFlagSet(mapWindowCmd, flag.ContinueOnError)
	id := fs.Int("analysis", 0, "the analysis to show")
	work := fs.Bool("work", false, "let the map work a task in a throwaway worktree")
	printIt := fs.Bool("print", false, "open the system print dialog once loaded")
	printAll := fs.Bool("print-all", false, "print every tab")
	printTab := fs.String("print-tab", "", "the tab to print")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	c, err := newCore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "whydiff:", err)
		return 1
	}
	m := &MapApp{core: c, id: *id}
	if *printIt {
		m.print = &pdf.Scope{Tab: *printTab, All: *printAll}
	}
	handler, title, stop, openErr := m.handler(*work)
	if stop != nil {
		defer stop()
	}
	theme := c.settings.GetTheme()
	r, g, b := paper(resolvedDarkAtLaunch(theme))
	err = wails.Run(&options.App{
		Title:            title,
		Width:            1400,
		Height:           900,
		MinWidth:         desktop.MinWidth,
		MinHeight:        desktop.MinHeight,
		BackgroundColour: &options.RGBA{R: r, G: g, B: b, A: 255},
		AssetServer:      &assetserver.Options{Handler: handler},
		Menu:             mapMenu(),
		Bind:             append([]any{m}, selftestBinds...),
		OnStartup: func(ctx context.Context) {
			m.ctx = ctx
			startSelftest(ctx, "map")
			m.applyTheme(theme)
			activateApp()
			if openErr != nil {
				go func() {
					m.errorBox("Could not open the review", openErr.Error())
					wruntime.Quit(ctx)
				}()
			}
		},
		OnDomReady: func(ctx context.Context) {
			if m.print != nil {
				m.printWithDialog(*m.print)
				m.print = nil
			}
		},
		Mac:     &mac.Options{Appearance: macAppearance(theme), About: &mac.AboutInfo{Title: "whydiff", Message: "Version " + version, Icon: appIcon}},
		Windows: windowsOptions(theme),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "whydiff:", err)
		return 1
	}
	return 0
}

// handler serves the analysis: a proxy to its live server, or its saved HTML. openErr is set
// when there is nothing at all to show.
func (m *MapApp) handler(work bool) (h http.Handler, title string, stop func(), openErr error) {
	title = "whydiff"
	a := m.store.GetAnalysis(m.id)
	if a == nil {
		return http.NotFoundHandler(), title, nil, errors.New("that analysis is gone")
	}
	if a.Title != "" {
		title = a.Title
	} else if p := m.project(a.ProjectID); p != nil {
		title = p.Name
	}
	// Serve against the project's real repo (local folder or GitHub clone) when it is on disk;
	// the analysis dir otherwise. The journal (review.log.jsonl) lands next to the map, i.e. in
	// the analysis dir, so notes persist per analysis.
	repo := m.liveRepo(a)
	if repo == "" {
		repo = m.analysisDir(m.id)
	}
	// --work needs a real git repo for its throwaway worktree; only honour the opt-in then.
	canWork := work && desktop.IsRepo(repo)
	staticHTML := func() (http.Handler, bool) {
		b, err := os.ReadFile(m.mapHTML(m.id))
		if err != nil {
			return nil, false
		}
		return staticPage(b), true
	}
	if fileExists(m.mapJSON(m.id)) {
		u, stopServe, err := m.cli.ServeMap(repo, m.mapJSON(m.id), desktop.ServeOptions{Port: freePort(), Work: canWork})
		if err == nil {
			target, perr := url.Parse(u)
			if perr == nil {
				return liveProxy(target), title, stopServe, nil
			}
			stopServe()
			err = perr
		}
		if h, ok := staticHTML(); ok {
			return h, title, nil, nil // live failed — show the static map rather than nothing
		}
		return http.NotFoundHandler(), title, nil, err
	}
	if h, ok := staticHTML(); ok {
		return h, title, nil, nil
	}
	return http.NotFoundHandler(), title, nil, errors.New("the saved map is missing")
}

// mapBridge is injected at the top of the map page. The viewer offers its in-app PDF export
// when its user agent says Electron (templates/viewer.html, IN_APP) and calls
// window.whydiff.exportPdf(); here that reaches MapApp.ExportPdf. Links to other sites open in
// the system browser rather than inside the review window.
//
// TODO(lead): make the viewer's IN_APP test `window.whydiff?.exportPdf` instead of the user
// agent, then drop the userAgent override below.
const mapBridge = `<script>(function () {
  try {
    var ua = navigator.userAgent
    if (!/Electron/i.test(ua)) Object.defineProperty(navigator, 'userAgent', { configurable: true, get: function () { return ua + ' whydiff-desktop (Electron-compatible)' } })
  } catch (e) {}
  window.whydiff = { exportPdf: function (opts) { return window.go.main.MapApp.ExportPdf(opts || {}) } }
  document.addEventListener('click', function (e) {
    var a = e.target && e.target.closest && e.target.closest('a[href]')
    if (!a) return
    var u
    try { u = new URL(a.getAttribute('href'), location.href) } catch (err) { return }
    if ((u.protocol === 'http:' || u.protocol === 'https:') && u.origin !== location.origin) {
      e.preventDefault()
      window.runtime.BrowserOpenURL(u.href)
    }
  }, true)
})()</script>`

// injectBridge puts mapBridge first in the document's head, ahead of the viewer's own script.
func injectBridge(html []byte) []byte {
	lower := bytes.ToLower(html)
	if i := bytes.Index(lower, []byte("<head")); i >= 0 {
		if j := bytes.IndexByte(html[i:], '>'); j >= 0 {
			at := i + j + 1
			return append(append(append([]byte{}, html[:at]...), mapBridge...), html[at:]...)
		}
	}
	return append([]byte(mapBridge), html...)
}

// liveProxy forwards everything to the map server, injecting the bridge into its page.
// Streaming answers (/api/ask and friends write NDJSON as they go) are flushed as they arrive.
func liveProxy(target *url.URL) http.Handler {
	p := httputil.NewSingleHostReverseProxy(target)
	p.FlushInterval = -1
	base := p.Director
	p.Director = func(r *http.Request) {
		base(r)
		r.Host = target.Host
		r.Header.Del("Accept-Encoding") // the page is rewritten; keep it uncompressed
	}
	p.ModifyResponse = func(res *http.Response) error {
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			return nil
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		body = injectBridge(body)
		res.Body = io.NopCloser(bytes.NewReader(body))
		res.ContentLength = int64(len(body))
		res.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}
	return p
}

// staticPage serves the saved self-contained HTML at every path.
func staticPage(html []byte) http.Handler {
	page := injectBridge(html)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
}

// mapMenu: editing (copy from the review), window management, quit.
func mapMenu() *menu.Menu {
	m := menu.NewMenu()
	if isDarwin {
		m.Append(menu.AppMenu())
	}
	m.Append(menu.EditMenu())
	m.Append(menu.WindowMenu())
	return m
}

// ExportPdf exports this analysis as a PDF with its notes as real PDF comments — the viewer's
// in-app PDF button. scope is the viewer's {tab, all}.
func (m *MapApp) ExportPdf(scope pdf.Scope) (*string, error) {
	return orNil(m.exportPDF(m.id, scope, func(s pdf.Scope) error {
		m.printWithDialog(s)
		return nil
	}))
}

// printWithDialog lays the page out for print the browser-fallback way (notes as footnotes at
// their place, questions as links) and opens the system print dialog.
func (m *MapApp) printWithDialog(s pdf.Scope) {
	var tab string
	if s.Tab != "" {
		tab = strconv.Quote(s.Tab)
	} else {
		tab = "null"
	}
	wruntime.WindowExecJS(m.ctx, fmt.Sprintf(`(function wait(n){
  if (typeof window.__whydiffPreparePrint !== 'function') { if (n > 0) setTimeout(function(){ wait(n-1) }, 100); return }
  window.__whydiffPreparePrint({ tab: %s, all: %t }).then(function () { window.go.main.MapApp.PrintNow() })
})(150)`, tab, s.All))
}

// PrintNow opens the system print dialog over the window.
func (m *MapApp) PrintNow() { wruntime.WindowPrint(m.ctx) }
