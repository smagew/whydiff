// Package serve serves an assembled change map locally and answers questions asked from inside
// it by shelling out to the Claude Code CLI. It is the Go port of scripts/serve.mjs.
//
//	whydiff serve <review-map.json> --repo <path> [--port 7777]
//	              [--html <file.html>] [--claude-cmd claude] [--work] [--no-open]
//
// Why a server at all: the report is a self-contained HTML file, and a published artifact's
// CSP blocks every outgoing request — so the page cannot reach a model on its own. This mode
// trades self-containment for a live answer, and only works for the locally served copy. The
// assembled file and the published artifact stay exactly as they are: the ask UI is gated on
// a token this server injects, so it is absent (not broken) anywhere else.
//
// The page is served from this origin rather than opened from file://, which keeps every
// request same-origin — no CORS, and the token never rides a cross-origin preflight. The
// listener is bound to loopback and every /api route requires the token, so another local
// process cannot drive `claude` through this.
package serve

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smagew/whydiff/internal/assemble"
	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
	"github.com/smagew/whydiff/internal/review"
)

// Options configure a server; Parse builds them from the command line.
type Options struct {
	MapPath     string // review-map.json (made absolute)
	Repo        string // the repository the map describes (made absolute)
	Port        int
	HTMLPath    string // a prebuilt HTML; "" assembles <map>.served.html at startup
	ClaudeCmd   string
	Timeout     time.Duration // an ask / plan / propose
	GenTimeout  time.Duration // a lazy section or a translate batch
	WorkTimeout time.Duration // working a task
	// Work is opt-in: without it this server only reads. With it, an agreed task can be
	// worked by an agent — in a throwaway git worktree, never in the tree under review, and
	// the result reaches that tree only through an explicit apply.
	Work bool
	// NoOpen: do not open the report in the default browser on startup (CI, or a host like
	// the desktop app that loads the URL in its own window).
	NoOpen bool
	Out    io.Writer // the server log (os.Stdout when nil)
	Err    io.Writer // assemble's warnings (os.Stderr when nil)
}

const usageLine = "usage: whydiff serve <review-map.json> --repo <path> [--port 7777] [--html <file.html>] [--claude-cmd claude] [--work]"

// Parse reads serve.mjs's command line.
func Parse(args []string) (Options, error) {
	jsonPath := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "--") {
			jsonPath = a
			break
		}
	}
	if jsonPath == "" {
		return Options{}, errors.New(usageLine)
	}
	opt := func(name, dflt string) string {
		for i, a := range args {
			if a == name {
				if i+1 < len(args) {
					return args[i+1]
				}
				return ""
			}
		}
		return dflt
	}
	num := func(name, dflt string) (float64, error) {
		v := opt(name, dflt)
		n := core.ParseNumber(v)
		if n != n {
			return 0, fmt.Errorf("%s: not a number: %q", name, v)
		}
		return n, nil
	}
	o := Options{
		MapPath:   core.Resolve(jsonPath),
		Repo:      core.Resolve(core.OptOr(args, "--repo", ".")),
		HTMLPath:  opt("--html", ""),
		ClaudeCmd: opt("--claude-cmd", "claude"),
	}
	port, err := num("--port", "7777")
	if err != nil {
		return o, err
	}
	o.Port = int(port)
	ms := func(name, dflt string) (time.Duration, error) {
		n, err := num(name, dflt)
		return time.Duration(n * float64(time.Millisecond)), err
	}
	if o.Timeout, err = ms("--timeout", "180000"); err != nil {
		return o, err
	}
	// A lazy section (user stories, standards, tests) runs a FULL analysis pass, not a quick
	// Q&A — it reads the whole diff and repo, so it gets a much longer budget than an ask.
	// Raise it with --gen-timeout on a large diff.
	if o.GenTimeout, err = ms("--gen-timeout", "600000"); err != nil {
		return o, err
	}
	if o.WorkTimeout, err = ms("--work-timeout", "900000"); err != nil {
		return o, err
	}
	for _, a := range args {
		o.Work = o.Work || a == "--work"
		o.NoOpen = o.NoOpen || a == "--no-open"
	}
	return o, nil
}

// Server is one live map: the page, the token, and the journal projection it answers from.
type Server struct {
	mapPath, repo, reviewDir, patchDir, htmlPath, claudeCmd string
	timeout, genTimeout, workTimeout                        time.Duration
	work                                                    bool
	token                                                   string
	out, errw                                               io.Writer
	logMu                                                   sync.Mutex

	inFlight atomic.Int64

	mu       sync.Mutex // guards everything below
	body     string     // the assembled HTML
	page     string     // body wrapped in the document that carries the token
	state    *review.State
	logStamp int64
	working  string // the task being worked; one at a time
	// rmForCoverage is the map the coverage manifest is computed from: read once at startup,
	// as serve.mjs did (see the report: a Generate does not refresh it).
	rmForCoverage any
	migrated      int
}

func (s *Server) logf(format string, a ...any) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	io.WriteString(s.out, core.ToUTF8Output(fmt.Sprintf(format, a...)))
}

// New prepares a server: assembles the page unless one was given, migrates a pre-journal
// threads.json and reads the journal. It does not listen.
func New(o Options) (*Server, error) {
	if o.Out == nil {
		o.Out = os.Stdout
	}
	if o.Err == nil {
		o.Err = os.Stderr
	}
	if o.ClaudeCmd == "" {
		o.ClaudeCmd = "claude"
	}
	s := &Server{
		mapPath: o.MapPath, repo: o.Repo, reviewDir: filepath.Dir(o.MapPath), htmlPath: o.HTMLPath,
		claudeCmd: o.ClaudeCmd, timeout: o.Timeout, genTimeout: o.GenTimeout, workTimeout: o.WorkTimeout,
		work: o.Work, out: o.Out, errw: o.Err,
	}
	s.patchDir = filepath.Join(s.reviewDir, "tasks")
	// Assemble on demand so `serve` is usable straight after a merge.
	if s.htmlPath == "" {
		s.htmlPath = jsonSuffix.ReplaceAllLiteralString(s.mapPath, ".served.html")
		if err := s.assemble(); err != nil {
			return nil, err
		}
	}
	b, err := os.ReadFile(s.htmlPath)
	if err != nil {
		return nil, errors.New(core.NodeFSError(err, s.htmlPath))
	}
	s.body = string(b)
	var tok [16]byte
	if _, err := rand.Read(tok[:]); err != nil {
		return nil, err
	}
	s.token = hex.EncodeToString(tok[:])

	// Answers outlive the tab: a live answer that vanishes when the window closes would make
	// the same question get asked (and paid for) again. They go into the review journal — the
	// same append-only log the Tasks work reads — so a question asked here and a task opened
	// in the terminal share one history instead of two files that drift.
	if s.migrated, err = review.MigrateThreads(s.reviewDir); err != nil {
		return nil, err
	}
	if _, _, s.state, err = review.ReadReview(s.reviewDir); err != nil {
		return nil, err
	}
	s.page = s.renderPage()
	// The projection as the page reads it: journal state plus how much of what the map
	// reported has actually been decided.
	if s.rmForCoverage, _, err = s.readMapValue(); err != nil {
		return nil, err
	}
	return s, nil
}

var jsonSuffix = regexp.MustCompile(`\.json$`)

func (s *Server) assemble() error {
	_, err := assemble.Assemble(assemble.Options{MapPath: s.mapPath, Repo: s.repo, Out: s.htmlPath, Stdout: s.out, Stderr: s.errw})
	return err
}

// Token is the secret every /api request must carry (x-whydiff-token).
func (s *Server) Token() string { return s.token }

// renderPage: the viewer template is body content (the artifact host supplies the document
// shell), so serving it needs a real document around it — and that is also where the token
// goes. Nothing else in the pipeline learns about the token.
func (s *Server) renderPage() string {
	g := ojson.New()
	g.Set("token", s.token)
	g.Set("repo", s.repo)
	g.Set("journal", filepath.Join(s.reviewDir, review.ReviewLog))
	g.Set("work", s.work)
	global, _ := ojson.Marshal(g)
	return `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<script>window.__WHYDIFF_SERVE__=` + string(global) + `</script>
</head><body>
` + s.body + `
</body></html>`
}

// rebuildPage: a generated section is folded into the map on disk; re-assembling the HTML and
// rebuilding the page is what makes a reload show it. Cheap: the same one-shot assemble the
// server already runs at startup.
func (s *Server) rebuildPage() error {
	if err := s.assemble(); err != nil {
		return err
	}
	b, err := os.ReadFile(s.htmlPath)
	if err != nil {
		return errors.New(core.NodeFSError(err, s.htmlPath))
	}
	s.mu.Lock()
	s.body = string(b)
	s.page = s.renderPage()
	s.mu.Unlock()
	return nil
}

// refreshLocked: the journal has another writer — a Claude Code session running /whydiff-work
// in the same repo. Holding the projection in memory would make the page quietly stale the
// moment that session records anything, so re-read whenever the log has moved.
func (s *Server) refreshLocked() {
	st, err := os.Stat(filepath.Join(s.reviewDir, review.ReviewLog))
	if err != nil {
		return
	}
	if m := st.ModTime().UnixNano(); m != s.logStamp {
		s.logStamp = m
		if _, _, state, err := review.ReadReview(s.reviewDir); err == nil {
			s.state = state
		}
	}
}

// append journals events and takes the new projection.
func (s *Server) append(events []*review.Obj, opt review.AppendOptions) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, state, err := review.AppendEvents(s.reviewDir, events, opt)
	if err != nil {
		return err
	}
	s.state = state
	return nil
}

func (s *Server) turnsLocked() []*review.Obj {
	t, err := review.Turns(s.state)
	if err != nil || t == nil {
		return []*review.Obj{}
	}
	return t
}

// reviewReadLocked is the whole projection plus the decision-coverage manifest. Coverage is
// a read model, not journal state: it needs the map, which the projection on disk
// deliberately knows nothing about.
func (s *Server) reviewReadLocked() any {
	s.refreshLocked()
	cov, err := review.CoverageOf(s.rmForCoverage, s.state)
	if err != nil {
		cov = nil
	}
	return review.WithCoverage{State: s.state, Coverage: cov}
}

// withReview appends `review: reviewRead(), threads: turns(review)` to o, in that order.
func (s *Server) withReview(o *review.Obj) *review.Obj {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.Set("review", s.reviewReadLocked())
	o.Set("threads", s.turnsLocked())
	return o
}

// threadsReview is `{ threads: turns(review), review: reviewRead() }`, in that order.
func (s *Server) threadsReview(o *review.Obj) *review.Obj {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.Set("threads", s.turnsLocked())
	o.Set("review", s.reviewReadLocked())
	return o
}

// readBody is the request's JSON body ({} when empty), refused past 1e6 characters.
func readBody(r *http.Request) (any, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1e6+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 1e6 {
		return nil, errors.New("body too large")
	}
	if len(b) == 0 {
		return review.NewObj(), nil
	}
	if _, err := core.ParseJSON(b); err != nil {
		return nil, err
	}
	return review.Parse(b)
}

// Handler is the HTTP API.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	if path == "/" || path == "/index.html" {
		s.mu.Lock()
		page := s.page
		s.mu.Unlock()
		w.Header().Set("content-type", "text/html; charset=utf-8")
		w.WriteHeader(200)
		io.WriteString(w, page)
		return
	}
	if !strings.HasPrefix(path, "/api/") {
		writeJSON(w, 404, review.NewObj("error", "not found"))
		return
	}
	if r.Header.Get("x-whydiff-token") != s.token || len(r.Header.Values("x-whydiff-token")) != 1 {
		writeJSON(w, 403, review.NewObj("error", "bad token"))
		return
	}
	switch path {
	case "/api/ping":
		writeJSON(w, 200, review.NewObj("ok", true, "repo", s.repo, "map", s.mapPath, "work", s.work))
		return
	case "/api/threads":
		// Completed exchanges, in the shape the panel renders.
		s.mu.Lock()
		s.refreshLocked()
		o := review.NewObj("threads", s.turnsLocked())
		s.mu.Unlock()
		writeJSON(w, 200, o)
		return
	case "/api/review":
		s.mu.Lock()
		v := s.reviewReadLocked()
		s.mu.Unlock()
		writeJSON(w, 200, v)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 404, review.NewObj("error", "not found"))
		return
	}
	payload, err := readBody(r)
	if err != nil {
		writeJSON(w, 400, review.NewObj("error", err.Error()))
		return
	}
	switch path {
	case "/api/open":
		s.openFile(w, payload)
	case "/api/ask":
		s.exchange(w, payload, "ask")
	case "/api/instruct":
		s.exchange(w, payload, "instruct")
	case "/api/propose":
		s.exchange(w, payload, "propose")
	case "/api/generate":
		s.generateSection(w, payload)
	case "/api/translate":
		s.translateReport(w, payload)
	case "/api/work", "/api/apply":
		if !s.work {
			writeJSON(w, 403, review.NewObj("error", "this server was started without --work: it reads and plans, it does not change the repo"))
			return
		}
		taskID := str(or(get(payload, "taskId"), ""))
		if path == "/api/work" {
			s.workTask(w, taskID)
		} else {
			s.applyPatch(w, taskID)
		}
	case "/api/task":
		s.openTask(w, payload)
	case "/api/task-state":
		ev := review.NewObj("type", "task.state", "taskId", str(or(get(payload, "taskId"), "")),
			"state", str(or(get(payload, "state"), "")), "reason", get(payload, "reason"))
		if err := s.append([]*review.Obj{ev}, review.AppendOptions{}); err != nil {
			writeJSON(w, 400, review.NewObj("error", err.Error()))
			return
		}
		s.logf("  ✔ task %s → %s\n", str(get(payload, "taskId")), str(get(payload, "state")))
		writeJSON(w, 200, s.threadsReview(review.NewObj()))
	case "/api/note":
		// The reviewer's own notes — no model involved. A turned-down plan is recorded rather
		// than forgotten, so the page stops offering to open it. `note` is a bare reviewer
		// remark pinned to a place; `decision` is the reviewer's verdict on a plan (e.g. "not
		// now"). The client says which.
		kind := "decision"
		if strictEq(get(payload, "kind"), "note") {
			kind = "note"
		}
		replyTo := get(payload, "replyTo")
		if !truthy(replyTo) {
			replyTo = undef
		}
		ev := review.NewObj("type", "note.added", "by", "reviewer", "kind", kind,
			"anchor", normalizeAnchor(payload), "text", jsstr.Trim(str(or(get(payload, "text"), ""))), "replyTo", replyTo)
		if err := s.append([]*review.Obj{ev}, review.AppendOptions{}); err != nil {
			writeJSON(w, 400, review.NewObj("error", err.Error()))
			return
		}
		writeJSON(w, 200, s.threadsReview(review.NewObj()))
	default:
		writeJSON(w, 404, review.NewObj("error", "not found"))
	}
}

// openTask: a task opens only from an approved plan: the reviewer confirms, and the spec that
// gets stored is the agreed one, not the raw instruction.
func (s *Server) openTask(w http.ResponseWriter, payload any) {
	anchor := normalizeAnchor(payload)
	spec := jsstr.Trim(str(or(get(payload, "spec"), "")))
	origin := "reviewer"
	if strictEq(get(payload, "origin"), "proposal") {
		origin = "proposal"
	}
	finding := get(payload, "finding")
	if !truthy(finding) {
		finding = undef
	}
	ev := review.NewObj("type", "task.opened", "taskId", review.NewID("t", nil), "anchor", anchor, "threadKey", anchor.Get("key"),
		"origin", origin, "from", or(get(payload, "from"), nil), "finding", finding,
		"spec", spec, "acceptance", get(payload, "acceptance"), "state", "open")
	if err := s.append([]*review.Obj{ev}, review.AppendOptions{}); err != nil {
		writeJSON(w, 400, review.NewObj("error", err.Error()))
		return
	}
	s.mu.Lock()
	task := s.state.Tasks[len(s.state.Tasks)-1]
	s.mu.Unlock()
	s.logf("  ✔ task %s opened on %s: %s\n", task.Str("taskId"), str(anchor.Get("key")), jsSlice(spec, 0, 60))
	writeJSON(w, 200, s.threadsReview(review.NewObj("task", task)))
}

// openFile opens a diff file in the editor the user's OS assigns to it (the Files context
// menu). Only a file inside the repo: a relative path that resolves under it and exists.
func (s *Server) openFile(w http.ResponseWriter, payload any) {
	rel, _ := get(payload, "path").(string)
	file := filepath.Join(s.repo, rel)
	if filepath.IsAbs(rel) {
		file = filepath.Clean(rel)
	}
	if rel == "" || filepath.IsAbs(rel) || !strings.HasPrefix(file, s.repo+string(filepath.Separator)) {
		writeJSON(w, 400, review.NewObj("error", "not a path in this repo"))
		return
	}
	// A file the diff deleted (or a map from another checkout) is not an error of the request.
	if _, err := os.Stat(file); err != nil {
		writeJSON(w, 200, review.NewObj("ok", false, "error", "no such file in the working tree"))
		return
	}
	// WHYDIFF_OPEN_CMD overrides the opener (tests use it so nothing launches on the machine).
	cmd, args := openerFor(file)
	if c := os.Getenv("WHYDIFF_OPEN_CMD"); c != "" {
		cmd, args = c, []string{file}
	}
	startDetached(cmd, args)
	writeJSON(w, 200, review.NewObj("ok", true))
}

func openerFor(target string) (string, []string) {
	switch runtime.GOOS {
	case "darwin":
		return "open", []string{target}
	case "windows":
		return "cmd", []string{"/c", "start", `""`, target}
	}
	return "xdg-open", []string{target}
}

// startDetached launches a program that outlives this server, best-effort: a failure to start
// (no opener installed) is swallowed, as Node's async spawn 'error' was.
func startDetached(cmd string, args []string) {
	c := exec.Command(cmd, args...)
	detach(c)
	if err := c.Start(); err == nil {
		go c.Wait()
	}
}

// openInBrowser opens a URL in the OS default browser, best-effort (never let it break serving).
func openInBrowser(url string) {
	if runtime.GOOS == "windows" {
		startDetached("cmd", []string{"/c", "start", "", url})
		return
	}
	cmd, args := openerFor(url)
	startDetached(cmd, args)
}

// Serve listens on 127.0.0.1:port and serves until SIGINT. It prints the startup log, the URL
// last (it is the one line the reviewer needs, so it is the line left on screen).
func (s *Server) Serve(port int, noOpen bool) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	return s.ServeListener(ln, noOpen)
}

// ServeListener is Serve on a listener the caller opened (a test, on port 0).
func (s *Server) ServeListener(ln net.Listener, noOpen bool) error {
	if s.work {
		s.sweepWorktrees()
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/", ln.Addr().(*net.TCPAddr).Port)
	s.logf("  map    %s\n", s.mapPath)
	s.logf("  repo   %s\n", s.repo)
	journal := "  journal " + filepath.Join(s.reviewDir, review.ReviewLog)
	if q := s.state.Counts.Questions; q > 0 {
		journal += fmt.Sprintf(" (%d question(s) already asked)", q)
	}
	s.logf("%s\n", journal)
	s.logf("  asking and planning via `%s -p` (%s; %s refused) — Ctrl-C to stop\n", s.claudeCmd, readOnlyTools, denyWrites)
	if s.work {
		s.logf("  --work is ON: an agreed task can be worked in a throwaway git worktree; its patch reaches %s only when you apply it\n", s.repo)
	} else {
		s.logf("  --work is off: nothing here edits the repo\n")
	}
	if s.migrated > 0 {
		s.logf("  migrated %d thread(s) from threads.json (kept as threads.migrated.json)\n", s.migrated)
	}
	if !noOpen {
		openInBrowser(url)
	}
	opened := "  (opened in your browser)"
	if noOpen {
		opened = ""
	}
	s.logf("\nwhydiff review map: %s%s\n", url, opened)
	return (&http.Server{Handler: s.Handler()}).Serve(ln)
}

// Run is the `serve` command.
func Run(args []string, stdout, stderr io.Writer) int {
	o, err := Parse(args)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	o.Out, o.Err = stdout, stderr
	s, err := New(o)
	if err != nil {
		fmt.Fprintln(stderr, core.ToUTF8Output(err.Error()))
		return 1
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- s.Serve(o.Port, o.NoOpen) }()
	select {
	case <-sig:
		n := s.inFlight.Load()
		msg := "\nstopped"
		if n > 0 {
			msg += fmt.Sprintf(" (%d answer(s) abandoned)", n)
		}
		s.logf("%s\n", msg)
		return 0
	case err := <-done:
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
}
