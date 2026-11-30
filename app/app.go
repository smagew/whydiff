package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/smagew/whydiff/internal/desktop"
	"github.com/smagew/whydiff/internal/desktop/pdf"
)

// App is the main window's bridge: every exported method is a binding the renderer calls as
// window.go.main.App.<Method> (wrapped as window.api.* by src/renderer/bridge.js — the same
// surface the Electron preload exposed). Errors reach the renderer as rejected promises.
type App struct {
	*core
	winState *desktop.WindowState
	run      desktop.RunHandle
	runMu    sync.Mutex // one analysis at a time

	normalMu sync.Mutex
	normal   desktop.Rect // the last un-maximised bounds, saved on close
	maxed    bool
}

func runMainWindow() int {
	c, err := newCore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "whydiff:", err)
		return 1
	}
	a := &App{core: c, winState: desktop.OpenWindowState(filepath.Join(c.data, "window.json"))}
	theme := c.settings.GetTheme()
	place := a.winState.Place(nil) // the size; the position is checked against the screen on startup
	r, g, b := paper(resolvedDarkAtLaunch(theme))
	err = wails.Run(&options.App{
		Title:            "whydiff",
		Width:            place.Width,
		Height:           place.Height,
		MinWidth:         desktop.MinWidth,
		MinHeight:        desktop.MinHeight,
		StartHidden:      true, // shown once placed and painted: no jump, no white flash
		BackgroundColour: &options.RGBA{R: r, G: g, B: b, A: 255},
		AssetServer:      &assetserver.Options{Assets: renderer()},
		Menu:             a.menu(),
		OnStartup:        a.startup,
		OnDomReady:       a.domReady,
		OnBeforeClose:    a.beforeClose,
		Bind:             append([]any{a}, selftestBinds...),
		Mac: &mac.Options{
			Appearance: macAppearance(theme),
			About:      &mac.AboutInfo{Title: "whydiff", Message: "Version " + version, Icon: appIcon},
		},
		Windows: windowsOptions(theme),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "whydiff:", err)
		return 1
	}
	return 0
}

// resolvedDarkAtLaunch guesses the backdrop before any window exists: exact for Light/Dark;
// for System the window is repainted on startup once the real answer is known.
func resolvedDarkAtLaunch(pref string) bool { return pref != "light" }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	startSelftest(ctx, "main")
	a.applyTheme(a.settings.GetTheme())
	// Reopen where the user left off — unless that spot is off-screen now (the display it was
	// on is gone). Wails positions a window relative to the screen it is on, so the check is
	// against that screen's size.
	var areas []desktop.Rect
	if screens, err := wruntime.ScreenGetAll(ctx); err == nil {
		for _, s := range screens {
			if s.IsCurrent || (len(areas) == 0 && s.IsPrimary) {
				areas = []desktop.Rect{{X: 0, Y: 0, Width: s.Size.Width, Height: s.Size.Height}}
			}
		}
	}
	place := a.winState.Place(areas)
	// options.Width/Height size the content, but WindowGetSize (what is saved) reports the
	// frame, title bar included: restore the frame size, or the window grows a title bar's
	// height on every launch.
	wruntime.WindowSetSize(ctx, place.Width, place.Height)
	if place.HasPos {
		wruntime.WindowSetPosition(ctx, place.X, place.Y)
	} else {
		wruntime.WindowCenter(ctx)
	}
	a.normal = desktop.Rect{X: place.X, Y: place.Y, Width: place.Width, Height: place.Height}
	if place.Maximized {
		wruntime.WindowMaximise(ctx)
	}
	go a.trackBounds()
}

func (a *App) domReady(ctx context.Context) { wruntime.WindowShow(ctx) }

// trackBounds remembers the window's un-maximised bounds as they change, so the size saved on
// close is the normal one even when the window closes maximised. Wails v2 has no move/resize
// events; a light poll does the job.
func (a *App) trackBounds() {
	for range time.Tick(time.Second) {
		maxed := wruntime.WindowIsMaximised(a.ctx)
		a.normalMu.Lock()
		a.maxed = maxed
		if !maxed && !wruntime.WindowIsMinimised(a.ctx) {
			x, y := wruntime.WindowGetPosition(a.ctx)
			w, h := wruntime.WindowGetSize(a.ctx)
			a.normal = desktop.Rect{X: x, Y: y, Width: w, Height: h}
		}
		a.normalMu.Unlock()
	}
}

func (a *App) beforeClose(ctx context.Context) bool {
	maxed := wruntime.WindowIsMaximised(ctx)
	a.normalMu.Lock()
	n := a.normal
	if !maxed {
		x, y := wruntime.WindowGetPosition(ctx)
		w, h := wruntime.WindowGetSize(ctx)
		n = desktop.Rect{X: x, Y: y, Width: w, Height: h}
	}
	a.normalMu.Unlock()
	a.winState.Remember(n, maxed)
	return false
}

// menu is the application menu: the platform's conventions (editing — without it copy and
// paste do not work in a macOS web view — window management, quit), plus what is ours: the
// update check (in the app menu on macOS, under Help elsewhere) and the repository.
func (a *App) menu() *menu.Menu {
	m := menu.NewMenu()
	check := func(*menu.CallbackData) { go a.checkUpdateFromMenu() }
	repo := func(*menu.CallbackData) { wruntime.BrowserOpenURL(a.ctx, repoURL) }
	if runtime.GOOS == "darwin" {
		// Wails v2 offers the app menu only as a whole (menu.AppMenu), so ours is built by hand
		// to carry the update check where macOS users look for it.
		app := m.AddSubmenu("whydiff")
		app.AddText("About whydiff", nil, func(*menu.CallbackData) { go a.about() })
		app.AddSeparator()
		app.AddText("Check for Updates…", nil, check)
		app.AddSeparator()
		app.AddText("Hide whydiff", keys.CmdOrCtrl("h"), func(*menu.CallbackData) { wruntime.Hide(a.ctx) })
		app.AddSeparator()
		app.AddText("Quit whydiff", keys.CmdOrCtrl("q"), func(*menu.CallbackData) { wruntime.Quit(a.ctx) })
	}
	m.Append(menu.EditMenu())
	m.Append(menu.WindowMenu())
	help := m.AddSubmenu("Help")
	if runtime.GOOS != "darwin" {
		help.AddText("Check for Updates…", nil, check)
		help.AddSeparator()
	}
	help.AddText("whydiff on GitHub", nil, repo)
	return m
}

// about shows the version, with the app's icon.
func (a *App) about() {
	_, _ = ui.Message(a.ctx, wruntime.MessageDialogOptions{Type: wruntime.InfoDialog, Title: "whydiff",
		Message: "Version " + version + "\n\nReview a change by its meaning.", Icon: appIcon})
}

// checkUpdateFromMenu answers in a dialog: a menu item can be used from any screen, including
// one with no banner to show.
func (a *App) checkUpdateFromMenu() {
	info := func(msg string) {
		_, _ = ui.Message(a.ctx, wruntime.MessageDialogOptions{Type: wruntime.InfoDialog, Title: "whydiff", Message: msg})
	}
	if !isPackaged() {
		info("Update checks run in the installed app.\n\nThis is a development build.")
		return
	}
	u := desktop.CheckForUpdate(version, runtime.GOOS, runtime.GOARCH, nil)
	switch {
	case u == nil:
		_, _ = ui.Message(a.ctx, wruntime.MessageDialogOptions{Type: wruntime.WarningDialog, Title: "whydiff", Message: "Couldn't check for updates.\n\nCheck your connection and try again."})
	case !u.Available:
		info("You're on the latest version.\n\nwhydiff " + u.Current)
	default:
		choice, _ := ui.Message(a.ctx, wruntime.MessageDialogOptions{Type: wruntime.QuestionDialog, Title: "whydiff",
			Message: fmt.Sprintf("whydiff %s is available.\n\nYou have %s.", u.Latest, u.Current), Buttons: []string{"Download", "Later"}, DefaultButton: "Download", CancelButton: "Later"})
		if choice == "Download" || choice == "Yes" {
			target := u.AssetURL
			if target == "" {
				target = u.URL
			}
			wruntime.BrowserOpenURL(a.ctx, target)
		}
	}
}

// ── projects ──────────────────────────────────────────────────────────────────

func (a *App) ListProjects() []desktop.Project { return a.store.ListProjects() }

func (a *App) RemoveProject(id int) (bool, error) { return a.store.RemoveProject(id) }

// AddLocal adds a project by picking a folder; nil when the user cancelled.
func (a *App) AddLocal() (*desktop.Project, error) {
	dir, err := ui.OpenDir(a.ctx, wruntime.OpenDialogOptions{Title: "Pick a project folder"})
	if err != nil || dir == "" {
		return nil, err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, errors.New("not a folder")
	}
	p, err := a.store.AddProject("local", dir, "", filepath.Base(dir))
	return &p, err
}

// AddGithub remembers a project by GitHub URL; it is cloned on demand.
func (a *App) AddGithub(url string) (desktop.Project, error) {
	if !desktop.IsGithubURL(url) {
		return desktop.Project{}, errors.New("that does not look like a GitHub repo URL")
	}
	u := strings.TrimSpace(url)
	return a.store.AddProject("github", "", u, desktop.RepoNameFromURL(u))
}

// ── git ───────────────────────────────────────────────────────────────────────

type GitOpts struct {
	Limit int    `json:"limit"`
	Ref   string `json:"ref"`
}

func (a *App) GitState(repo string, opts GitOpts) desktop.GitState {
	a.waitPath()
	return desktop.ReadGitState(repo, opts.Limit, opts.Ref)
}

type MoreOpts struct {
	Repo  string `json:"repo"`
	Limit int    `json:"limit"`
	Skip  int    `json:"skip"`
	Ref   string `json:"ref"`
}

func (a *App) MoreCommits(o MoreOpts) (desktop.CommitPage, error) {
	a.waitPath()
	return desktop.MoreCommits(o.Repo, o.Limit, o.Skip, o.Ref)
}

func (a *App) Branches(repo string) (desktop.Branches, error) {
	a.waitPath()
	return desktop.ListBranches(repo)
}

type CompareArgs struct {
	Repo string `json:"repo"`
	Base string `json:"base"`
	Head string `json:"head"`
}

func (a *App) CompareRange(c CompareArgs) (string, error) {
	a.waitPath()
	return desktop.CompareRange(c.Repo, c.Base, c.Head)
}

type CommitArgs struct {
	Repo string `json:"repo"`
	Hash string `json:"hash"`
}

func (a *App) RangeForCommit(c CommitArgs) string { return desktop.RangeForCommit(c.Repo, c.Hash) }

// ── analyze ───────────────────────────────────────────────────────────────────

type AnalyzeArgs struct {
	Repo       string   `json:"repo"`
	Range      string   `json:"range"`
	ProjectID  int      `json:"projectId"`
	Kind       string   `json:"kind"`
	Ref        string   `json:"ref"`
	Title      string   `json:"title"`
	Full       bool     `json:"full"`
	Sections   []string `json:"sections"`
	AnalysisID *int     `json:"analysisId"`
}

type AnalyzeResult struct {
	Analysis  *desktop.Analysis `json:"analysis,omitempty"`
	Cancelled bool              `json:"cancelled,omitempty"`
}

// Analyze runs whydiff over a range ("" = the working tree), streaming progress lines to the
// window as "analyze:progress", then saves the map into the analyses index. With AnalysisID it
// regenerates that analysis in place (same id and directory).
func (a *App) Analyze(args AnalyzeArgs) (AnalyzeResult, error) {
	if !a.runMu.TryLock() {
		return AnalyzeResult{}, errors.New("an analysis is already running")
	}
	defer a.runMu.Unlock()
	path := a.waitPath() // a run must not look for `claude` on a guessed PATH
	if desktop.WhichBin("claude", path) == "" {
		return AnalyzeResult{}, errors.New("Claude Code (the `claude` command) was not found on your PATH. Install it from https://claude.com/claude-code, then reopen this app.")
	}
	if desktop.WhichBin("git", path) == "" {
		return AnalyzeResult{}, errors.New("`git` was not found on your PATH. Install git, then reopen this app.")
	}
	pluginDir, err := a.plugin.Dir()
	if err != nil {
		return AnalyzeResult{}, fmt.Errorf("could not prepare the whydiff plugin: %w", err)
	}
	mapPath, err := a.cli.RunAnalysis(args.Repo, args.Range, desktop.RunOptions{
		PluginDir: pluginDir, Full: args.Full, Sections: args.Sections, ProgressJSON: true,
		Lang: a.settings.GetReportLang(), LogPath: a.lastRunLog(), Handle: &a.run,
		OnProgress: func(line string) { wruntime.EventsEmit(a.ctx, "analyze:progress", line) },
	})
	if errors.Is(err, desktop.ErrCancelled) {
		return AnalyzeResult{Cancelled: true}, nil // a user Cancel, not a failure
	}
	if err != nil {
		return AnalyzeResult{}, err
	}
	var rec *desktop.Analysis
	if args.AnalysisID != nil {
		rec, err = a.store.TouchAnalysis(*args.AnalysisID)
		if err != nil {
			return AnalyzeResult{}, err
		}
	}
	if rec == nil {
		r, err := a.store.AddAnalysis(args.ProjectID, args.Kind, args.Ref, args.Title)
		if err != nil {
			return AnalyzeResult{}, err
		}
		rec = &r
	}
	dir := a.analysisDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return AnalyzeResult{}, err
	}
	if err := copyFile(mapPath, filepath.Join(dir, "review-map.json")); err != nil {
		return AnalyzeResult{}, err
	}
	html := mapPath[:len(mapPath)-len(".json")] + ".html"
	if fileExists(html) {
		_ = copyFile(html, filepath.Join(dir, "review-map.html"))
	}
	return AnalyzeResult{Analysis: rec}, nil
}

// CancelAnalyze stops the running analysis; false when there is none.
func (a *App) CancelAnalyze() bool { return a.run.Cancel() }

type Preflight struct {
	Claude string `json:"claude"`
	Git    string `json:"git"`
}

// Preflight resolves the CLIs the app drives, so the UI warns before the main button is used.
func (a *App) Preflight() Preflight {
	path := a.waitPath() // answering from the quick PATH would report a false "not found"
	return Preflight{Claude: desktop.WhichBin("claude", path), Git: desktop.WhichBin("git", path)}
}

// LastRunLog is the whole output of the last run, for "Show log"; nil when there is none.
func (a *App) LastRunLog() *string {
	b, err := os.ReadFile(a.lastRunLog())
	if err != nil {
		return nil
	}
	s := string(b)
	return &s
}

func (a *App) OpenClaudeInstall() { wruntime.BrowserOpenURL(a.ctx, "https://claude.com/claude-code") }
func (a *App) OpenGithub()        { wruntime.BrowserOpenURL(a.ctx, repoURL) }

// ── analyses ──────────────────────────────────────────────────────────────────

// AnalysisRow is an analysis with its review counts (and, in the home list, its project).
type AnalysisRow struct {
	desktop.Analysis
	Counts      *desktop.ReviewCounts `json:"counts"`
	ProjectName string                `json:"projectName,omitempty"`
}

func (a *App) rows(list []desktop.Analysis, withProject bool) []AnalysisRow {
	out := make([]AnalysisRow, 0, len(list))
	for _, an := range list {
		r := AnalysisRow{Analysis: an, Counts: desktop.CountReview(a.analysisDir(an.ID))}
		if withProject {
			r.ProjectName = "?"
			if p := a.project(an.ProjectID); p != nil {
				r.ProjectName = p.Name
			}
		}
		out = append(out, r)
	}
	return out
}

func (a *App) AnalysesForProject(projectID int) []AnalysisRow {
	return a.rows(a.store.ListAnalyses(projectID, 0), false)
}

func (a *App) LatestAnalyses(limit int) []AnalysisRow {
	if limit <= 0 {
		limit = 8
	}
	return a.rows(a.store.ListAnalyses(0, limit), true)
}

type OpenOpts struct {
	Work bool `json:"work"`
}

// OpenAnalysis opens a saved analysis in a window of its own, served live so the ask panel
// works against the repo (see mapwindow.go).
func (a *App) OpenAnalysis(id int, opts OpenOpts) (bool, error) {
	if a.store.GetAnalysis(id) == nil {
		return false, errors.New("that analysis is gone")
	}
	if !fileExists(a.mapJSON(id)) && !fileExists(a.mapHTML(id)) {
		return false, errors.New("the saved map is missing")
	}
	args := []string{mapWindowCmd, "--analysis", strconv.Itoa(id)}
	if opts.Work {
		args = append(args, "--work")
	}
	return true, startMapWindow(args)
}

// startMapWindow starts a map window process.
func startMapWindow(args []string) error {
	cmd := exec.Command(selfExe(), args...)
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not open the map window: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (a *App) ExportAnalysis(id int) (*string, error) { return orNil(a.exportHTML(id)) }

func (a *App) ExportAnalysisPdf(id int, scope pdf.Scope) (*string, error) {
	return orNil(a.exportPDF(id, scope, func(s pdf.Scope) error {
		// No browser to print with: open the map in its window and print it there.
		args := []string{mapWindowCmd, "--analysis", strconv.Itoa(id), "--print"}
		if s.All {
			args = append(args, "--print-all")
		} else if s.Tab != "" {
			args = append(args, "--print-tab", s.Tab)
		}
		return startMapWindow(args)
	}))
}

func (a *App) RemoveAnalysis(id int) (bool, error) {
	ok, err := a.store.RemoveAnalysis(id)
	if ok {
		_ = os.RemoveAll(a.analysisDir(id))
	}
	return ok, err
}

// ── settings ──────────────────────────────────────────────────────────────────

func (a *App) TokenStatus() desktop.TokenStatus                   { return a.settings.TokenStatus() }
func (a *App) SetToken(token string) (desktop.TokenStatus, error) { return a.settings.SetToken(token) }
func (a *App) ClearToken() (desktop.TokenStatus, error)           { return a.settings.ClearToken() }

func (a *App) GetTheme() themeState {
	pref := a.settings.GetTheme()
	return themeState{Preference: pref, Dark: resolvedDark(pref)}
}

func (a *App) SetTheme(pref string) (themeState, error) {
	saved, err := a.settings.SetTheme(pref)
	if err != nil {
		return themeState{}, err
	}
	return a.applyTheme(saved), nil
}

func (a *App) GetReportLang() string                     { return a.settings.GetReportLang() }
func (a *App) SetReportLang(lang string) (string, error) { return a.settings.SetReportLang(lang) }

// ── about / updates ───────────────────────────────────────────────────────────

func (a *App) AppVersion() string { return version }

// CheckUpdate looks for a newer app build; nil in a development build (every release would
// look newer) and on any failure.
func (a *App) CheckUpdate() *desktop.Update {
	if !isPackaged() {
		return nil
	}
	return desktop.CheckForUpdate(version, runtime.GOOS, runtime.GOARCH, nil)
}

// OpenRelease opens one of this repository's release pages — never an arbitrary URL.
func (a *App) OpenRelease(url string) {
	if desktop.IsReleaseURL(url) {
		wruntime.BrowserOpenURL(a.ctx, url)
	}
}

// ── GitHub ────────────────────────────────────────────────────────────────────

type Resolved struct {
	Repo   string `json:"repo"`
	Cloned bool   `json:"cloned"`
}

// ResolveProject says where a project's git lives and whether it is there yet.
func (a *App) ResolveProject(p desktop.Project) Resolved {
	repo := a.repoForProject(&p)
	return Resolved{Repo: repo, Cloned: desktop.IsRepo(repo)}
}

type CloneResult struct {
	Repo  string           `json:"repo"`
	State desktop.GitState `json:"state"`
}

// CloneProject clones a GitHub project on demand, streaming git's progress as
// "clone:progress".
func (a *App) CloneProject(p desktop.Project) (CloneResult, error) {
	a.waitPath()
	dest := a.clonePathFor(p)
	if !desktop.IsRepo(dest) {
		if err := os.MkdirAll(a.clonesDir(), 0o755); err != nil {
			return CloneResult{}, err
		}
		url := ""
		if p.URL != nil {
			url = *p.URL
		}
		if err := desktop.Clone(url, dest, func(l string) { wruntime.EventsEmit(a.ctx, "clone:progress", l) }); err != nil {
			return CloneResult{}, err
		}
	}
	return CloneResult{Repo: dest, State: desktop.ReadGitState(dest, 30, "")}, nil
}

// ListPRs lists a GitHub project's open pull requests, with the stored token (else
// GITHUB_TOKEN) when there is one.
func (a *App) ListPRs(p desktop.Project) ([]desktop.PR, error) {
	token := a.settings.GetToken()
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	url := ""
	if p.URL != nil {
		url = *p.URL
	}
	return desktop.FetchPRs(url, token)
}

type PRArgs struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	BaseRef string `json:"baseRef"`
}

func (a *App) RangeForPr(p PRArgs) (string, error) {
	a.waitPath()
	return desktop.FetchPRRange(p.Repo, p.Number, p.BaseRef)
}

// ── helpers ───────────────────────────────────────────────────────────────────

// orNil maps "" (a cancelled save dialog) to null for the renderer.
func orNil(s string, err error) (*string, error) {
	if err != nil || s == "" {
		return nil, err
	}
	return &s, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
