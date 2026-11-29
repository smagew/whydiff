package serve

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/golden"
	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
	"github.com/smagew/whydiff/internal/review"
)

// The golden suite replays the scenarios in internal/serve/testdata/<name> (scenario.json: the
// fixture, the stubbed `claude` replies, the HTTP steps) against the Go server. Every step's
// status, headers and body, every argv the CLI was spawned with, the server log, its stderr and
// the files it left must match expected.json, after the masks (temp paths, ids, timestamps,
// token, port; an assembled page body is compared by hash). expected.json was captured from
// scripts/serve.mjs before its removal and is now the regression baseline. Served pages embed
// the viewer and the prompts embed agents/*.md, so after changing either refresh with
// `WHYDIFF_UPDATE_GOLDEN=1 go test ./internal/serve` (see internal/golden).

// TestMain lets the test binary play the stubbed CLI and the file opener, so the suite needs
// no Node and no shell: the scenario symlinks <work>/fake-claude and <work>/opener to it.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "-p" {
		os.Exit(fakeClaude(os.Args[1:]))
	}
	if log := os.Getenv("WHYDIFF_OPEN_LOG"); log != "" && len(os.Args) == 2 && !strings.HasPrefix(os.Args[1], "-") {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			f.WriteString(os.Args[1] + "\n")
			f.Close()
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type stubRule struct {
	Match     string   `json:"match"`
	Lines     []string `json:"lines"`
	Translate bool     `json:"translate"`
	Stderr    string   `json:"stderr"`
	Exit      int      `json:"exit"`
	SleepMs   int      `json:"sleepMs"` // Go-only: the contract tests' slow CLI
	PidFile   string   `json:"pidFile"` // Go-only: where the stub writes its pid
	Write     []struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	} `json:"write"`
}

var stringsBlock = regexp.MustCompile("STRINGS:\\n```json\\n((?s:.)*?)\\n```\\n")

// fakeClaude is the stubbed CLI the goldens were captured with, line for line.
func fakeClaude(args []string) int {
	prompt := ""
	for i, a := range args {
		if a == "-p" && i+1 < len(args) {
			prompt = args[i+1]
			break
		}
	}
	entry := ojson.New()
	entry.Set("argv", args)
	entry.Set("cwd", review.Cwd())
	line, _ := ojson.Marshal(entry)
	if f, err := os.OpenFile(os.Getenv("WHYDIFF_STUB_LOG"), os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	}
	raw, _ := os.ReadFile(os.Getenv("WHYDIFF_STUB_RULES"))
	var rules []stubRule
	json.Unmarshal(raw, &rules)
	var r stubRule
	for _, x := range rules {
		if strings.Contains(prompt, x.Match) {
			r = x
			break
		}
	}
	if r.PidFile != "" {
		os.WriteFile(r.PidFile, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	time.Sleep(time.Duration(r.SleepMs) * time.Millisecond)
	for _, w := range r.Write {
		os.WriteFile(w.Path, []byte(w.Content), 0o644)
	}
	lines := make([]string, len(r.Lines))
	for i, l := range r.Lines {
		lines[i] = strings.ReplaceAll(l, "@REPO@", os.Getenv("WHYDIFF_STUB_REPO"))
	}
	if r.Translate {
		m := stringsBlock.FindStringSubmatch(prompt)
		var o ojson.Object
		json.Unmarshal([]byte(m[1]), &o)
		for _, k := range o.Keys() {
			var v string
			o.Get(k, &v)
			o.Set(k, "«"+v+"»")
		}
		ob, _ := ojson.Marshal(&o)
		res := ojson.New()
		res.Set("type", "result")
		res.Set("result", "```json\n"+string(ob)+"\n```")
		rb, _ := ojson.Marshal(res)
		lines = []string{string(rb)}
	}
	for _, l := range lines {
		os.Stdout.WriteString(l + "\n")
	}
	os.Stderr.WriteString(r.Stderr)
	return r.Exit
}

type scenario struct {
	Name      string            `json:"name"`
	Git       bool              `json:"git"`
	RepoFiles map[string]string `json:"repoFiles"`
	Dirty     map[string]string `json:"dirty"`
	ServeArgs []string          `json:"serveArgs"`
	Rules     json.RawMessage   `json:"rules"`
	Files     []string          `json:"files"`
	Map       json.RawMessage   `json:"map"`
	Steps     []json.RawMessage `json:"steps"`
}

type step struct {
	Method, Path, Token, Raw, Write, Content string
	Body                                     any
	HasRaw                                   bool
}

func parseStep(t *testing.T, raw json.RawMessage) step {
	v, err := review.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*review.Obj)
	s := step{Method: o.Str("method"), Path: o.Str("path"), Token: o.Str("token"), Write: o.Str("write"), Content: o.Str("content"), Body: o.Get("body")}
	if r, ok := o.Get("raw").(string); ok {
		s.Raw, s.HasRaw = r, true
	}
	return s
}

type expectedStep struct {
	Write        string   `json:"write"`
	Status       int      `json:"status"`
	Type         *string  `json:"type"`
	CacheControl *string  `json:"cacheControl"`
	Accel        *string  `json:"accel"`
	Body         string   `json:"body"`
	Calls        []string `json:"calls"`
}

type expectedRun struct {
	Steps     []expectedStep     `json:"steps"`
	Log       string             `json:"log"`
	Stderr    string             `json:"stderr"`
	Files     map[string]*string `json:"files"`
	Worktrees *string            `json:"worktrees"`
}

// syncBuf is a goroutine-safe buffer for the server's log.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

var (
	worktreeMask = regexp.MustCompile(`[^` + jsstr.SpaceClass + `"'(]*whydiff-work-[a-z]+_[0-9a-f]{6}-[0-9a-f]{6}`)
	idMask       = regexp.MustCompile(`\b(n|t|ev)_[0-9a-f]{6}\b`)
	atMask       = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z`)
	shaMask      = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	headMask     = regexp.MustCompile(`detached HEAD [0-9a-f]+`)
	branchMask   = regexp.MustCompile(`branch refs/heads/[^` + jsstr.SpaceClass + `]+`)
	tokenMask    = regexp.MustCompile(`[0-9a-f]{32}`)
	portMask     = regexp.MustCompile(`127\.0\.0\.1:\d+`)
	kbMask       = regexp.MustCompile(`\(\d+ KB,`)
)

func realpath(p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return p
	}
	return r
}

func replacePaths(s string, paths []string, with string) string {
	uniq := map[string]bool{}
	var ps []string
	for _, p := range paths {
		if !uniq[p] {
			uniq[p] = true
			ps = append(ps, p)
		}
	}
	sort.SliceStable(ps, func(i, j int) bool { return len(ps[i]) > len(ps[j]) })
	for _, p := range ps {
		s = strings.ReplaceAll(s, p, with)
	}
	return s
}

// masker hides what changes from run to run.
func masker(work string) func(string) string {
	tmp := strings.TrimSuffix(os.TempDir(), string(filepath.Separator))
	return func(s string) string {
		s = replacePaths(s, []string{realpath(work), work}, "<WORK>")
		s = worktreeMask.ReplaceAllLiteralString(s, "<WORKTREE>")
		s = replacePaths(s, []string{realpath(tmp), tmp}, "<TMP>")
		s = idMask.ReplaceAllLiteralString(s, "<ID>")
		s = atMask.ReplaceAllLiteralString(s, "<AT>")
		s = shaMask.ReplaceAllLiteralString(s, "<SHA>")
		s = headMask.ReplaceAllLiteralString(s, "detached HEAD <SHA>")
		s = branchMask.ReplaceAllLiteralString(s, "branch <BRANCH>")
		s = tokenMask.ReplaceAllLiteralString(s, "<TOKEN>")
		s = portMask.ReplaceAllLiteralString(s, "127.0.0.1:<PORT>")
		return kbMask.ReplaceAllLiteralString(s, "(<N> KB,")
	}
}

func inlinedBundle(name string) string {
	b := whydiff.Bundle(name)
	if b == nil {
		return "\x00never"
	}
	return "<script>\n" + strings.ReplaceAll(string(b), "</script", `<\/script`) + "\n</script>"
}

// pageShape keeps a served page's wrapper verbatim and reduces the assembled body to a hash
// (bundles and version masked first).
func pageShape(html string) string {
	a := strings.Index(html, "<body>\n") + 7
	b := strings.LastIndex(html, "\n</body></html>")
	if a < 7 || b < a {
		return html
	}
	body := html[a:b]
	body = strings.ReplaceAll(body, inlinedBundle("mermaid.min.js"), "@@MERMAID@@")
	body = strings.ReplaceAll(body, inlinedBundle("highlight.min.js"), "@@HLJS@@")
	pj, _ := core.ParseJSON(whydiff.PluginJSON)
	v := core.ToString(core.Prop(pj, "version"))
	body = strings.Replace(body, `<span class="fs-ver">whydiff `+v+`</span>`, `<span class="fs-ver">whydiff @@VERSION@@</span>`, 1)
	sum := sha256.Sum256([]byte(body))
	return html[:a] + "<BODY sha256=" + base64.StdEncoding.EncodeToString(sum[:]) + ">" + html[b:]
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func TestServeGoldens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stubbed CLI is a symlink to the test binary")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	update := golden.Update(t)
	bundles := whydiff.Bundle("mermaid.min.js") != nil && whydiff.Bundle("highlight.min.js") != nil
	if update && !bundles {
		t.Fatal("updating the goldens needs both bundles embedded: run `make bundles` first")
	}
	dirs, _ := filepath.Glob(filepath.Join("testdata", "*", "scenario.json"))
	if len(dirs) == 0 {
		t.Fatal("no scenarios in testdata/*/scenario.json")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, sf := range dirs {
		dir := filepath.Dir(sf)
		t.Run(filepath.Base(dir), func(t *testing.T) { replay(t, dir, self, bundles, update) })
	}
}

// nullable is a header value as the golden records it: the string, or null when absent.
func nullable(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func replay(t *testing.T, dir, self string, bundles, update bool) {
	var sc scenario
	raw, _ := os.ReadFile(filepath.Join(dir, "scenario.json"))
	if err := json.Unmarshal(raw, &sc); err != nil {
		t.Fatal(err)
	}
	var exp expectedRun
	raw, _ = os.ReadFile(filepath.Join(dir, "expected.json"))
	if err := json.Unmarshal(raw, &exp); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	for p, c := range sc.RepoFiles {
		os.MkdirAll(filepath.Dir(filepath.Join(repo, p)), 0o755)
		os.WriteFile(filepath.Join(repo, p), []byte(c), 0o644)
	}
	if sc.Git {
		g := func(a ...string) {
			if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t"}, a...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", a, err, out)
			}
		}
		g("init", "-q")
		g("add", "-A")
		g("commit", "-qm", "init")
		for p, c := range sc.Dirty {
			os.WriteFile(filepath.Join(repo, p), []byte(c), 0o644)
		}
	}
	mapPath := filepath.Join(work, "review-map.json")
	mv, _ := review.Parse(sc.Map)
	os.WriteFile(mapPath, []byte(review.Stringify(mv, 0)), 0o644)
	stub := filepath.Join(work, "fake-claude")
	opener := filepath.Join(work, "opener")
	for _, l := range []string{stub, opener} {
		if err := os.Symlink(self, l); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(work, "rules.json"), sc.Rules, 0o644)
	stubLog := filepath.Join(work, "stub.log")
	os.WriteFile(stubLog, nil, 0o644)
	t.Setenv("WHYDIFF_STUB_LOG", stubLog)
	t.Setenv("WHYDIFF_STUB_RULES", filepath.Join(work, "rules.json"))
	t.Setenv("WHYDIFF_STUB_REPO", repo)
	t.Setenv("WHYDIFF_OPEN_CMD", opener)
	t.Setenv("WHYDIFF_OPEN_LOG", filepath.Join(work, "opened.txt"))

	var out, errw syncBuf
	o, err := Parse(append([]string{mapPath, "--repo", repo, "--port", "0", "--claude-cmd", stub, "--no-open"}, sc.ServeArgs...))
	if err != nil {
		t.Fatal(err)
	}
	o.Out, o.Err = &out, &errw
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go s.ServeListener(ln, true)
	base := "http://" + ln.Addr().String()
	for i := 0; i < 200 && !strings.Contains(out.String(), "whydiff review map:"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	mask := masker(work)

	var tasks []string
	subst := func(s string) string {
		return regexp.MustCompile(`@TASK(\d)@`).ReplaceAllStringFunc(s, func(m string) string {
			i := int(m[5] - '0')
			if i < len(tasks) {
				return tasks[i]
			}
			return m
		})
	}
	if !update && len(sc.Steps) != len(exp.Steps) {
		t.Fatalf("scenario has %d steps, golden %d", len(sc.Steps), len(exp.Steps))
	}
	var fresh []any // update mode: each step as the golden records it
	client := &http.Client{Timeout: 2 * time.Minute}
	for i, rawStep := range sc.Steps {
		st := parseStep(t, rawStep)
		var want expectedStep
		if i < len(exp.Steps) {
			want = exp.Steps[i]
		}
		if st.Write != "" {
			os.WriteFile(filepath.Join(repo, st.Write), []byte(st.Content), 0o644)
			w := ojson.New()
			w.Set("write", st.Write)
			fresh = append(fresh, w)
			continue
		}
		before, _ := os.ReadFile(stubLog)
		var body io.Reader
		if st.Method == "POST" {
			b := st.Raw
			if !st.HasRaw {
				b = subst(review.Stringify(st.Body, 0))
			}
			body = strings.NewReader(b)
		}
		req, _ := http.NewRequest(st.Method, base+st.Path, body)
		if st.Token != "none" {
			tok := s.Token()
			if st.Token == "bad" {
				tok = "deadbeef"
			}
			req.Header.Set("x-whydiff-token", tok)
		}
		if st.Method == "POST" {
			req.Header.Set("content-type", "application/json")
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("step %d %s %s: %v", i, st.Method, st.Path, err)
		}
		rb, _ := io.ReadAll(res.Body)
		res.Body.Close()
		text := string(rb)
		if strings.HasPrefix(res.Header.Get("content-type"), "text/html") {
			text = pageShape(text)
			if !bundles {
				// The body hash covers the inlined bundles; without them only the wrapper compares.
				text = regexp.MustCompile(`<BODY sha256=[^>]*>`).ReplaceAllLiteralString(text, "<BODY>")
				want.Body = regexp.MustCompile(`<BODY sha256=[^>]*>`).ReplaceAllLiteralString(want.Body, "<BODY>")
			}
		}
		after, _ := os.ReadFile(stubLog)
		var calls []string
		for _, l := range strings.Split(string(after[len(before):]), "\n") {
			if l == "" {
				continue
			}
			var j struct {
				Argv []string `json:"argv"`
				Cwd  string   `json:"cwd"`
			}
			json.Unmarshal([]byte(l), &j)
			e := ojson.New()
			e.Set("argv", j.Argv)
			e.Set("cwd", j.Cwd)
			b, _ := ojson.Marshal(e)
			calls = append(calls, mask(string(b)))
		}
		sort.Strings(calls)
		if v, err := review.Parse(rb); err == nil {
			if id, ok := get(get(v, "task"), "taskId").(string); ok {
				tasks = append(tasks, id)
			}
		}
		if update {
			if calls == nil {
				calls = []string{}
			}
			e := ojson.New()
			e.Set("status", res.StatusCode)
			e.Set("type", nullable(strp(res.Header.Get("content-type"))))
			e.Set("cacheControl", nullable(strp(res.Header.Get("cache-control"))))
			e.Set("accel", nullable(strp(res.Header.Get("x-accel-buffering"))))
			e.Set("body", mask(text))
			e.Set("calls", calls)
			fresh = append(fresh, e)
			continue
		}
		where := st.Method + " " + st.Path
		if res.StatusCode != want.Status {
			t.Errorf("step %d %s: status %d, golden %d", i, where, res.StatusCode, want.Status)
		}
		for _, h := range [][3]any{{"content-type", want.Type}, {"cache-control", want.CacheControl}, {"x-accel-buffering", want.Accel}} {
			got, w := strp(res.Header.Get(h[0].(string))), h[1].(*string)
			if (got == nil) != (w == nil) || got != nil && *got != *w {
				t.Errorf("step %d %s: header %s = %v, golden %v", i, where, h[0], deref(got), deref(w))
			}
		}
		if g := mask(text); g != want.Body {
			t.Errorf("step %d %s: body differs %s", i, where, diffAt(g, want.Body))
		}
		if strings.Join(calls, "\n") != strings.Join(want.Calls, "\n") {
			t.Errorf("step %d %s: CLI calls differ %s", i, where, diffAt(strings.Join(calls, "\n"), strings.Join(want.Calls, "\n")))
		}
	}
	time.Sleep(300 * time.Millisecond) // the detached opener
	if update {
		files := ojson.New()
		for _, f := range sc.Files {
			if b, err := os.ReadFile(filepath.Join(work, subst(f))); err == nil {
				files.Set(f, mask(string(b)))
			} else {
				files.Set(f, nil)
			}
		}
		var worktrees any
		if sc.Git {
			wl, _ := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
			worktrees = mask(string(wl))
		}
		e := ojson.New()
		e.Set("steps", fresh)
		e.Set("log", mask(out.String()))
		e.Set("stderr", mask(errw.String()))
		e.Set("files", files)
		e.Set("worktrees", worktrees)
		golden.WriteJSON(t, filepath.Join(dir, "expected.json"), e, 1)
		return
	}
	for _, f := range sc.Files {
		p := filepath.Join(work, subst(f))
		b, err := os.ReadFile(p)
		var got *string
		if err == nil {
			m := mask(string(b))
			got = &m
		}
		w := exp.Files[f]
		if (got == nil) != (w == nil) || got != nil && *got != *w {
			t.Errorf("file %s differs %s", f, diffAt(deref(got), deref(w)))
		}
	}
	if sc.Git {
		wl, _ := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
		if g := mask(string(wl)); exp.Worktrees == nil || g != *exp.Worktrees {
			t.Errorf("worktrees left behind differ %s", diffAt(g, deref(exp.Worktrees)))
		}
	}
	gotLog, wantLog := mask(out.String()), exp.Log
	gotErr, wantErr := mask(errw.String()), exp.Stderr
	if !bundles {
		mer := regexp.MustCompile(`mermaid: \w+\)`)
		gotLog, wantLog = mer.ReplaceAllLiteralString(gotLog, "mermaid: -)"), mer.ReplaceAllLiteralString(wantLog, "mermaid: -)")
		gotErr = regexp.MustCompile(`(?m)^warning: .* bundle not found.*\n`).ReplaceAllLiteralString(gotErr, "")
	}
	if gotLog != wantLog {
		t.Errorf("server log differs %s", diffAt(gotLog, wantLog))
	}
	if gotErr != wantErr {
		t.Errorf("server stderr differs %s", diffAt(gotErr, wantErr))
	}
}

func deref(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func diffAt(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	lo := max(0, i-150)
	q := func(s string) string { j, _ := json.Marshal(s); return string(j) }
	return "at byte " + core.NumberToString(float64(i)) + "\n  go:     " + q(a[lo:min(len(a), i+150)]) + "\n  golden: " + q(b[lo:min(len(b), i+150)])
}
