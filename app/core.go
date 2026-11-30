package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	whydiff "github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/desktop"
	"github.com/smagew/whydiff/internal/desktop/pdf"
)

// core is the state both kinds of window process share: the main window and each map window
// open the same store and settings and drive the same CLI.
type core struct {
	ctx      context.Context // this process's window, set on startup
	data     string
	store    *desktop.Store
	settings *desktop.Settings
	cli      desktop.CLI
	plugin   *desktop.PluginCache
	path     *desktop.PathEnv

	printHelper pdf.Helper // the PDF print helper; zero means this executable (pdfHelper)
}

const repoURL = "https://github.com/smagew/whydiff/"

func newCore() (*core, error) {
	data := dataDir()
	store, err := desktop.OpenStore(filepath.Join(data, "projects.json"))
	if err != nil {
		return nil, err
	}
	c := &core{
		data:     data,
		store:    store,
		settings: desktop.OpenSettings(filepath.Join(data, "settings.json"), desktop.NewKeyring("whydiff-desktop", "github-token")),
		cli:      desktop.CLI{Exe: selfExe()},
		plugin:   &desktop.PluginCache{FS: whydiff.PluginFS, Root: filepath.Join(cacheDir(), "app-plugin")},
	}
	// Widen PATH so `claude` and `git` resolve when the app was launched from Finder. The window
	// opens on the quick PATH; the login shell's lands when it lands, and everything that
	// spawns a tool waits for it (waitPath). See .claude/rules/gotchas.md, "Desktop app".
	os.Setenv("PATH", desktop.QuickPath())
	c.path = desktop.StartPathResolve()
	go func() { os.Setenv("PATH", c.path.Wait()) }()
	return c, nil
}

// waitPath blocks until the login shell's PATH is known and returns it. Only for code that must
// not guess: running an analysis, cloning, the preflight.
func (c *core) waitPath() string {
	p := c.path.Wait()
	os.Setenv("PATH", p)
	return p
}

func (c *core) analysesDir() string       { return filepath.Join(c.data, "analyses") }
func (c *core) analysisDir(id int) string { return filepath.Join(c.analysesDir(), strconv.Itoa(id)) }
func (c *core) clonesDir() string         { return filepath.Join(c.data, "clones") }
func (c *core) lastRunLog() string        { return filepath.Join(c.data, "last-run.log") }
func exists(p string) bool                { _, err := os.Stat(p); return err == nil }

const isDarwin = runtime.GOOS == "darwin"

func fileExists(p string) bool                  { st, err := os.Stat(p); return err == nil && !st.IsDir() }
func (c *core) mapJSON(id int) string           { return filepath.Join(c.analysisDir(id), "review-map.json") }
func (c *core) mapHTML(id int) string           { return filepath.Join(c.analysisDir(id), "review-map.html") }
func (c *core) project(id int) *desktop.Project { return c.store.GetProject(id) }

var unsafeSlug = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

// clonePathFor is where a GitHub project's on-demand clone lives.
func (c *core) clonePathFor(p desktop.Project) string {
	url := ""
	if p.URL != nil {
		url = *p.URL
	}
	slug := url
	if r := desktop.ParseRepo(url); r != nil {
		slug = r.Owner + "__" + r.Repo
	}
	return filepath.Join(c.clonesDir(), unsafeSlug.ReplaceAllString(slug, "_"))
}

// repoForProject is where a project's git lives: a local folder is itself, a GitHub project is
// its clone.
func (c *core) repoForProject(p *desktop.Project) string {
	if p == nil {
		return ""
	}
	if p.Kind == "local" && p.Path != nil {
		return *p.Path
	}
	return c.clonePathFor(*p)
}

// liveRepo is the repo to serve an analysis against: the project's real repo when it is on
// disk, otherwise "" (the caller falls back to the analysis dir).
func (c *core) liveRepo(a *desktop.Analysis) string {
	if r := c.repoForProject(c.project(a.ProjectID)); r != "" && exists(r) {
		return r
	}
	return ""
}

var unsafeName = regexp.MustCompile(`[^\w.-]+`)

// exportBase is a file name stem for an export of a: its title, else its project's name.
func (c *core) exportBase(a *desktop.Analysis) string {
	base := a.Title
	if base == "" {
		if p := c.project(a.ProjectID); p != nil {
			base = p.Name
		}
	}
	if base == "" {
		base = "review"
	}
	base = strings.Trim(unsafeName.ReplaceAllString(base, "-"), "-")
	if base == "" {
		return "review"
	}
	return base
}

// freePort asks the OS for a loopback port nobody holds. Every map window is a process of its
// own, so a per-process counter (the Electron app's 7800+n) would collide across windows.
func freePort() int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// revealInFolder shows a file in the system file manager, selected where the platform can.
func revealInFolder(path string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", "-R", path)
	case "windows":
		cmd = exec.Command("explorer", "/select,", path)
	default:
		cmd = exec.Command("xdg-open", filepath.Dir(path))
	}
	_ = cmd.Start()
	go func() { _ = cmd.Wait() }()
}

// errorBox shows a plain error dialog.
func (c *core) errorBox(title, msg string) {
	_, _ = ui.Message(c.ctx, wruntime.MessageDialogOptions{Type: wruntime.ErrorDialog, Title: title, Message: msg})
}

// exportHTML saves analysis id as one self-contained HTML file with its notes baked in. It
// asks where to save; "" when the user cancelled.
func (c *core) exportHTML(id int) (string, error) {
	a := c.store.GetAnalysis(id)
	if a == nil {
		return "", errors.New("that analysis is gone")
	}
	if !fileExists(c.mapJSON(id)) {
		return "", errors.New("the saved map is missing")
	}
	out, err := ui.SaveFile(c.ctx, wruntime.SaveDialogOptions{
		Title: "Export review as HTML", DefaultFilename: c.exportBase(a) + ".html",
		Filters: []wruntime.FileFilter{{DisplayName: "HTML", Pattern: "*.html"}},
	})
	if err != nil || out == "" {
		return "", err
	}
	if err := c.cli.ExportHTML(c.mapJSON(id), c.analysisDir(id), out, c.liveRepo(a)); err != nil {
		return "", err
	}
	revealInFolder(out)
	return out, nil
}

// pdfHelper is how this app starts its print helper: itself, with pdf.HelperCmd (main.go hands
// that to pdf.RunHelper). The helper prints in the system WebView, so no browser is needed.
func (c *core) pdfHelper() pdf.Helper {
	if c.printHelper.Path != "" {
		return c.printHelper
	}
	return pdf.Helper{Path: selfExe(), Args: []string{pdf.HelperCmd}}
}

// exportPDF saves analysis id as a PDF whose notes are real PDF comments and whose questions
// are in-document links (docs/pdf-export.md): serve the map, print it in the system WebView,
// read each note's real position back out of the produced PDF, add a /Text comment there.
func (c *core) exportPDF(id int, scope pdf.Scope) (string, error) {
	a := c.store.GetAnalysis(id)
	if a == nil {
		return "", errors.New("that analysis is gone")
	}
	if !fileExists(c.mapJSON(id)) {
		return "", errors.New("the saved map is missing")
	}
	out, err := ui.SaveFile(c.ctx, wruntime.SaveDialogOptions{
		Title: "Export review as PDF", DefaultFilename: c.exportBase(a) + ".pdf",
		Filters: []wruntime.FileFilter{{DisplayName: "PDF", Pattern: "*.pdf"}},
	})
	if err != nil || out == "" {
		return "", err
	}
	repo := c.liveRepo(a)
	if repo == "" {
		repo = c.analysisDir(id)
	}
	url, stop, err := c.cli.ServeMap(repo, c.mapJSON(id), desktop.ServeOptions{Port: freePort()})
	if err != nil {
		return "", err
	}
	defer stop()
	if err := c.printPDF(url, scope, out); err != nil {
		return "", err
	}
	revealInFolder(out)
	return out, nil
}

// printPDF prints the map served at url into the file out. A print that fails writes nothing
// and returns an error that says why; a PDF whose notes did not all become comments is saved,
// and the user is told which and why instead of quietly getting a comment-less PDF.
func (c *core) printPDF(url string, scope pdf.Scope, out string) error {
	bytes, rep, err := pdf.Export(context.Background(), c.pdfHelper(), url, scope, time.Now())
	if err != nil {
		return fmt.Errorf("could not export the PDF: %w", err)
	}
	if err := os.WriteFile(out, bytes, 0o644); err != nil {
		return err
	}
	if rep.Incomplete() {
		detail := fmt.Sprintf("Placed %d of %d note comment(s) (found %d/%d anchors in the PDF).\n%s", rep.Added, rep.Expected, rep.Located, rep.Total, strings.Join(rep.Warns, "\n"))
		if rep.Err != "" {
			detail = "Could not add comments:\n" + rep.Err
		}
		_, _ = ui.Message(c.ctx, wruntime.MessageDialogOptions{Type: wruntime.WarningDialog, Title: "PDF saved without all comments",
			Message: "The PDF was saved, but some notes did not become PDF comments.\n\n" + detail})
	}
	return nil
}

// themeState is what the renderer learns about the appearance: the stored choice and what it
// resolves to now.
type themeState struct {
	Preference string `json:"preference"`
	Dark       bool   `json:"dark"`
}

// paper is the window colour behind the page for an appearance, so a window never flashes
// white on a dark desktop (or the reverse) before its stylesheet lands.
func paper(dark bool) (r, g, b uint8) {
	if dark {
		return 0x14, 0x16, 0x1a
	}
	return 0xf6, 0xf7, 0xf9
}

// applyTheme makes pref ("system" | "light" | "dark") the appearance of this process's
// windows — and with it the renderer's prefers-color-scheme — and repaints the backdrop.
func (c *core) applyTheme(pref string) themeState {
	setAppearance(c.ctx, pref)
	dark := resolvedDark(pref)
	r, g, b := paper(dark)
	if c.ctx != nil {
		wruntime.WindowSetBackgroundColour(c.ctx, r, g, b, 255)
	}
	return themeState{Preference: pref, Dark: dark}
}
