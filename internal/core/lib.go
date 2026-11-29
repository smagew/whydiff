// Package core is the deterministic layer the whydiff commands share: the diff manifest read
// from git, the review map's structural and schema checks, the code fragments taken from the
// patch, and the timing log. Ported from scripts/lib.mjs and scripts/schema-check.mjs with
// their behaviour kept, JS quirks included (see jsvalue.go).
package core

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/ojson"
)

// LogTiming appends a timing event to <dir>/timing.jsonl. By default it only logs when
// the file already exists (i.e. an instrumented run is in progress), so ad-hoc
// invocations — tests, examples — stay silent. `timing log` passes create to start the log.
func LogTiming(dir, event string, meta *ojson.Object, create bool) {
	file := filepath.Join(dir, "timing.jsonl")
	if !create {
		if _, err := os.Stat(file); err != nil {
			return
		}
	}
	if meta == nil {
		meta = ojson.New()
	}
	e := ojson.New()
	SetProp(e, "t", float64(time.Now().UnixMilli()))
	SetProp(e, "event", event)
	SetProp(e, "meta", meta)
	_ = os.MkdirAll(dir, 0o777)
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(Stringify(e, 0) + "\n")
}

// Meta builds a timing meta object from key/value pairs, in order.
func Meta(kv ...any) *ojson.Object {
	o := ojson.New()
	for i := 0; i+1 < len(kv); i += 2 {
		SetProp(o, kv[i].(string), kv[i+1])
	}
	return o
}

var clickTarget = regexp.MustCompile(`whydiffOpen\("([^"]*)"\)`)

// ValidateStructure runs the structural integrity checks for a review-map value (principle 5:
// completeness is enforced by script, not by the LLM). It returns error strings; none means
// valid. withSchema also holds the map to schema/review-map.schema.json.
func ValidateStructure(rm any, withSchema bool) []string {
	var errors []string
	add := func(f string, a ...any) { errors = append(errors, fmt.Sprintf(f, a...)) }
	sec := map[string]any{}
	for _, key := range []string{"meta", "intent", "story", "groups", "files", "edges", "manifest"} {
		sec[key] = Prop(rm, key)
		if !Truthy(sec[key]) {
			add("missing required section: %s", key)
		}
	}
	if len(errors) > 0 {
		return errors
	}
	// Shape, from schema/review-map.schema.json: every required field, type and enum.
	// The cross-reference checks below cannot see a group without a name or an ops
	// entry that is an object — and the viewer renders those as "undefined" /
	// "[object Object]".
	if withSchema {
		errors = append(errors, CheckSchema(rm, nil)...)
	}

	files := sec["files"]
	filePaths := map[string]bool{}
	for _, k := range Keys(files) {
		filePaths[k] = true
	}
	// has is filePaths.has(v): a Set of strings holds only strings.
	has := func(v any) bool { s, ok := v.(string); return ok && filePaths[s] }

	for _, row := range Iter(sec["manifest"]) {
		if p := Index(row, 0); !has(p) {
			add("manifest: %s is not described in files", ToString(p))
		}
	}
	groups := Iter(sec["groups"])
	grouped := map[string]bool{}
	for _, g := range groups {
		for _, p := range FlatMap1(nil, Prop(g, "files")) {
			if s, ok := p.(string); ok {
				grouped[s] = true
			}
		}
	}
	for _, p := range Keys(files) {
		if !grouped[p] {
			add("file has no group: %s", p)
		}
	}
	for _, g := range groups {
		id := ToString(Prop(g, "id"))
		for _, p := range Iter(Prop(g, "files")) {
			if !has(p) {
				add("group %s: unknown file %s", id, ToString(p))
			}
		}
	}
	for _, e := range Iter(sec["edges"]) {
		arr, ok := e.([]any)
		if !ok || len(arr) < 3 || len(arr) > 4 || TypeOf(arr[2]) != "string" {
			add("edge is not a [from, to, title, description?] tuple: %s", Stringify(e, 0))
			continue
		}
		if !has(arr[0]) {
			add("edge: unknown source %s", ToString(arr[0]))
		}
		if !has(arr[1]) {
			add("edge: unknown target %s", ToString(arr[1]))
		}
	}
	for _, item := range Iter(sec["story"]) {
		if Truthy(Prop(item, "link")) {
			continue
		}
		for _, p := range Iter(Or(Prop(item, "files"), []any{})) {
			if !has(p) {
				add("story: unknown file %s", ToString(p))
			}
		}
	}
	for _, d := range Iter(Or(Prop(rm, "diagrams"), []any{})) {
		title := ToString(Prop(d, "title"))
		merm := Prop(d, "mermaid")
		if s, ok := merm.(string); Nullish(merm) || (ok && jsstr.Trim(s) == "") {
			add(`diagram "%s": empty mermaid source`, title)
		}
		for _, p := range Iter(Or(Prop(d, "files"), []any{})) {
			if !has(p) {
				add(`diagram "%s": unknown file %s`, title, ToString(p))
			}
		}
		if s, ok := Or(merm, "").(string); ok {
			for _, m := range clickTarget.FindAllStringSubmatch(s, -1) {
				if !filePaths[m[1]] {
					add(`diagram "%s": click target is not a diff file: %s`, title, m[1])
				}
			}
		}
	}
	// The storyboard is a picture of the diff: every card it draws and every file it opens
	// must be real, and it must show at least one change (a picture of nothing changing is
	// the pass misreading its job).
	if sb := Prop(rm, "storyboard"); Truthy(sb) {
		ids := map[string]bool{}
		cards := Iter(Or(Prop(sb, "cards"), []any{}))
		for _, c := range cards {
			id := Prop(c, "id")
			k := ValueKey(id)
			if ids[k] {
				add("storyboard: duplicate card id %s", Stringify(id, 0))
			}
			ids[k] = true
			title := ToString(Prop(c, "title"))
			for _, p := range Iter(Or(Prop(c, "files"), []any{})) {
				if !has(p) {
					add(`storyboard card "%s": unknown file %s`, title, ToString(p))
				}
			}
		}
		for _, a := range Iter(Or(Prop(sb, "arrows"), []any{})) {
			label := ToString(Prop(a, "label"))
			for _, end := range []any{Prop(a, "from"), Prop(a, "to")} {
				if !ids[ValueKey(end)] {
					add(`storyboard: arrow "%s" points at no card %s`, label, Stringify(end, 0))
				}
			}
		}
		if len(cards) < 2 {
			add("storyboard: needs at least 2 cards")
		}
		changed := false
		for _, c := range cards {
			st := Prop(c, "status")
			if Truthy(st) && !StrictEq(st, "same") {
				changed = true
			}
		}
		if len(cards) > 0 && !changed {
			add("storyboard: no card is added, changed or removed — it must show what the diff changed")
		}
	}
	for _, s := range Iter(Or(Prop(rm, "standards"), []any{})) {
		if f := Prop(s, "file"); Truthy(f) && !has(f) {
			add("standards: unknown file %s (use blastRadius for files outside the diff)", ToString(f))
		}
	}
	for _, p := range Iter(Or(Prop(Prop(rm, "tests"), "files"), []any{})) {
		if !has(p) {
			add("tests: unknown file %s", ToString(p))
		}
	}
	// A story that cannot be tied to a diff file is a story the pass invented.
	for _, s := range Iter(Or(Prop(Prop(rm, "userStories"), "stories"), []any{})) {
		story := Prop(s, "story")
		if str, ok := story.(string); Nullish(story) || (ok && jsstr.Trim(str) == "") {
			add("userStories: story with empty text")
		}
		switch Prop(s, "status") {
		case "delivered", "partial", "broken", "regressed":
		default:
			text, _ := Or(story, "").(string)
			add(`userStories: bad status %s for "%s"`, Stringify(Prop(s, "status"), 0), jsstr.Slice(text, 0, 40))
		}
		for _, p := range Iter(Or(Prop(s, "files"), []any{})) {
			if !has(p) {
				add("userStories: unknown file %s", ToString(p))
			}
		}
	}
	return errors
}

// GitError is execFileSync's failure: the command and git's own complaint.
type GitError struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *GitError) Error() string {
	return fmt.Sprintf("Command failed: git %s\n%s", strings.Join(e.Args, " "), e.Stderr)
}

func gitRaw(repo string, args ...string) ([]byte, error) {
	full := append([]string{"-C", repo}, args...)
	cmd := exec.Command("git", full...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, &GitError{Args: full, Stderr: stderr.String(), Err: err}
	}
	return out, nil
}

func git(repo string, args ...string) (string, error) {
	b, err := gitRaw(repo, args...)
	return DecodeUTF8(b), err
}

// Workdir is the pipeline's own working directory. A run creates diff.patch, the agent
// outputs and review-map.json inside it; when the repo does not .gitignore it,
// git reports those as changes and the map ends up reviewing its own scratch.
// Excluded on BOTH sides (manifest and cross-check), so the two always agree.
const Workdir = ".whydiff"

func isOwnArtifact(path string) bool { return path == Workdir || strings.HasPrefix(path, Workdir+"/") }

// NothingToReview is the one-line reason a run stops when the diff is empty, with the way out.
// The common case is a branch whose work is all committed: the working tree is clean, and what
// the user means to review is the branch against its base, so name that range. Used by run
// (before any model run) and gather (the skill's step 1).
func NothingToReview(repo, ref string) string {
	if ref != "" {
		return fmt.Sprintf("Nothing to review: %s changes no files.", ref)
	}
	head := "Nothing to review: the working tree has no uncommitted changes."
	tryGit := func(args ...string) string {
		s, err := git(repo, args...)
		if err != nil {
			return ""
		}
		return jsstr.Trim(s)
	}
	branch := tryGit("rev-parse", "--abbrev-ref", "HEAD")
	remoteHead := tryGit("symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	base := ""
	for _, b := range []string{strings.TrimPrefix(remoteHead, "origin/"), "main", "master"} {
		if b != "" && b != branch && tryGit("rev-parse", "--verify", "--quiet", b) != "" {
			base = b
			break
		}
	}
	if branch == "" || branch == "HEAD" || base == "" {
		return head
	}
	ahead := ParseNumber(tryGit("rev-list", "--count", base+"..HEAD"))
	if !Truthy(ahead) {
		return head
	}
	plural := "s"
	if ahead == 1 {
		plural = ""
	}
	return fmt.Sprintf("%s Branch %s has %s commit%s not in %s: compare %s..%s to review them.", head, branch, NumberToString(ahead), plural, base, base, branch)
}

// Row is one manifest line: [path, add, del, isNew, status, from?]. Status is git's own
// verdict — added | modified | deleted | renamed — and From the old path of a rename.
type Row struct {
	Path     string
	Add, Del float64
	IsNew    bool
	Status   string
	From     string
}

// JS is the row as the JSON array the manifest files carry.
func (r Row) JS() []any {
	a := []any{r.Path, r.Add, r.Del, r.IsNew, r.Status}
	if r.From != "" {
		a = append(a, r.From)
	}
	return a
}

// Totals are the manifest's counts, in the order manifest.json writes them.
type Totals struct{ FilesChanged, FilesNew, Added, Deleted float64 }

// JS is the totals object.
func (t Totals) JS() *ojson.Object {
	return Meta("filesChanged", t.FilesChanged, "filesNew", t.FilesNew, "added", t.Added, "deleted", t.Deleted)
}

// Manifest is collectManifest's result.
type Manifest struct {
	Rows   []Row
	Totals Totals
}

// RowsJS is the rows as JSON arrays.
func (m Manifest) RowsJS() []any {
	out := make([]any, len(m.Rows))
	for i, r := range m.Rows {
		out[i] = r.JS()
	}
	return out
}

var statusName = map[byte]string{'A': "added", 'M': "modified", 'D': "deleted", 'R': "renamed", 'C': "added", 'T': "modified"}

// CollectManifest collects the real diff manifest from git.
// ref "" → working tree vs HEAD (staged + unstaged + untracked); otherwise any
// revision/range accepted by `git diff <ref>`.
func CollectManifest(repo, ref string) (Manifest, error) {
	// -z keeps paths verbatim: without it a rename prints as "src/{a => b}.ts" in
	// --numstat, and that string used to land in the map as if it were a path.
	rng := "HEAD"
	if ref != "" {
		rng = ref
	}
	type st struct{ status, from string }
	status := map[string]st{}
	out, err := git(repo, "diff", "--name-status", "-z", "-M", rng)
	if err != nil {
		return Manifest{}, err
	}
	ns := strings.Split(out, "\x00")
	next := func(i *int) string {
		if *i < len(ns) {
			s := ns[*i]
			*i++
			return s
		}
		*i++
		return "undefined" // what ns[i++] past the end reads as once used as a key
	}
	for i := 0; i < len(ns)-1; {
		code := ns[i]
		i++
		if code == "" {
			continue
		}
		kind, ok := statusName[code[0]]
		if !ok {
			kind = "modified"
		}
		if code[0] == 'R' || code[0] == 'C' {
			from, to := next(&i), next(&i)
			if code[0] == 'R' {
				status[to] = st{kind, from}
			} else {
				status[to] = st{kind, ""}
			}
		} else {
			status[next(&i)] = st{kind, ""}
		}
	}
	var rows []Row
	out, err = git(repo, "diff", "--numstat", "-z", "-M", rng)
	if err != nil {
		return Manifest{}, err
	}
	num := strings.Split(out, "\x00")
	for i := 0; i < len(num)-1; {
		rec := num[i]
		i++
		if rec == "" {
			continue
		}
		f := strings.Split(rec, "\t")
		field := func(k int) (string, bool) {
			if k < len(f) {
				return f[k], true
			}
			return "", false
		}
		add, _ := field(0)
		del, _ := field(1)
		inline, hasInline := field(2)
		path := inline
		// A rename's record has an empty path field followed by two NUL-separated paths.
		if hasInline && inline == "" {
			i++
			if i < len(num) {
				path = num[i]
			} else {
				path = "undefined"
			}
			i++
		} else if !hasInline {
			path = "undefined"
		}
		s, ok := status[path]
		if !ok {
			s = st{status: "modified"}
		}
		count := func(v string) float64 {
			if v == "-" {
				return 0
			}
			return ParseNumber(v)
		}
		rows = append(rows, Row{Path: path, Add: count(add), Del: count(del), IsNew: s.status == "added", Status: s.status, From: s.from})
	}
	if ref == "" {
		// Untracked files are part of the change but invisible to `git diff`.
		untracked, err := git(repo, "ls-files", "--others", "--exclude-standard")
		if err != nil {
			return Manifest{}, err
		}
		for _, path := range strings.Split(untracked, "\n") {
			if jsstr.Trim(path) == "" {
				continue
			}
			lines := 0
			// Untracked files are not in the index — count lines from disk. A '\n' byte is
			// a newline whatever invalid UTF-8 surrounds it, so the bytes can be counted.
			if b, err := os.ReadFile(filepath.Join(repo, path)); err == nil {
				lines = bytes.Count(b, []byte{'\n'})
			}
			rows = append(rows, Row{Path: path, Add: float64(lines), IsNew: true, Status: "added"})
		}
	}
	kept := rows[:0]
	for _, r := range rows {
		if !isOwnArtifact(r.Path) {
			kept = append(kept, r)
		}
	}
	rows = kept
	SortLocale(rows, func(r Row) string { return r.Path })
	var t Totals
	for _, r := range rows {
		if r.IsNew {
			t.FilesNew++
		} else {
			t.FilesChanged++
		}
		t.Added += r.Add
		t.Deleted += r.Del
	}
	if rows == nil {
		rows = []Row{}
	}
	return Manifest{Rows: rows, Totals: t}, nil
}

const (
	fragLines        = 12        // upper bound on a fragment
	fragMinKeep      = 2         // a hunk with fewer changed lines is a weak candidate
	lineChars        = 200       // a minified line must not blow up the map
	hunkScanAnchored = 500       // how far into a hunk to look for a fragAnchor
	newFileBytes     = 64 * 1024 // how much of an untracked file to read
)

// Line is one fragment line: [class, text], class add | del | ctx.
type Line struct{ Cls, Text string }

func classify(line string) string {
	switch {
	case strings.HasPrefix(line, "+"):
		return "add"
	case strings.HasPrefix(line, "-"):
		return "del"
	}
	return "ctx"
}

func clip(s string) string {
	if jsstr.Len(s) > lineChars {
		return jsstr.Slice(s, 0, lineChars-1) + "…"
	}
	return s
}

var commentRe = regexp.MustCompile(`^[` + jsstr.SpaceClass + `]*(//|/\*|\*|#|--|<!--)`)

func isComment(s string) bool { return commentRe.MatchString(s) }

// hunkScore is how informative a hunk is. Changed code outweighs changed comments, and a hunk
// that both removes and adds (a modification) beats a pure append of the same
// size — the "first hunk" rule used to land on file-top boilerplate.
func hunkScore(hunk []Line) int {
	score, adds, dels := 0, 0, 0
	for _, l := range hunk {
		if l.Cls == "ctx" {
			continue
		}
		if l.Cls == "add" {
			adds++
		} else {
			dels++
		}
		if isComment(l.Text) {
			score++
		} else {
			score += 3
		}
	}
	if adds > 0 && dels > 0 {
		score += 6
	}
	return score
}

// window is a fragLines window over a hunk, starting a little before the line that matters.
func window(hunk []Line, idx int) []Line {
	from := max(0, min(idx-3, len(hunk)-fragLines))
	end := min(from+fragLines, len(hunk))
	return append([]Line(nil), hunk[from:end]...)
}

// pickPreview returns the 1–2 most substantive lines of a fragment, in their original order.
// Real code first: a docblock is usually the longest thing in a hunk and the
// least useful line to put on a file card.
func pickPreview(frag []Line) []Line {
	for _, wantCode := range []bool{true, false} {
		for _, cls := range []string{"add", "del", "ctx"} {
			var idx []int
			for i, l := range frag {
				if l.Cls == cls && isComment(l.Text) != wantCode {
					idx = append(idx, i)
				}
			}
			if len(idx) == 0 {
				continue
			}
			tl := func(i int) int { return jsstr.Len(jsstr.Trim(frag[i].Text)) }
			sortStable(idx, func(a, b int) bool { return tl(a) > tl(b) })
			if len(idx) > 2 {
				idx = idx[:2]
			}
			sortStable(idx, func(a, b int) bool { return a < b })
			out := make([]Line, len(idx))
			for i, k := range idx {
				out[i] = frag[k]
			}
			return out
		}
	}
	return []Line{}
}

// Frag is a file's fragment and preview.
type Frag struct{ Frag, Preview []Line }

// LinesJS is a fragment as JSON arrays.
func LinesJS(ls []Line) []any {
	out := make([]any, len(ls))
	for i, l := range ls {
		out[i] = []any{l.Cls, l.Text}
	}
	return out
}

var diffPath = regexp.MustCompile(` b/([^\n\r\x{2028}\x{2029}]*)$`) // JS `.` stops at line terminators

// ExtractFragments derives each file's frag and preview from the patch — the same lines a
// model would otherwise retype into the map. anchors maps a path to a substring (an
// identifier) whose hunk should win; skip lists generated/vendored paths that get no fragment.
//
// It scans the patch line by line with an index walk: a truncated dump or a vendored blob can
// make a single patch tens of megabytes.
func ExtractFragments(repo, patchPath string, paths []string, anchors map[string]string, skip []string) map[string]Frag {
	want := map[string]bool{}
	for _, p := range paths {
		want[p] = true
	}
	skipped := map[string]bool{}
	for _, p := range skip {
		skipped[p] = true
	}
	out := map[string]Frag{}
	type state struct {
		frag     []Line
		anchored bool
		score    int
	}
	st := map[string]*state{}
	var order []string

	if patchPath != "" {
		if raw, err := os.ReadFile(patchPath); err == nil {
			buf := DecodeUTF8(raw)
			path, inHunk := "", false
			var hunk []Line

			flushHunk := func() {
				if path == "" || len(hunk) == 0 {
					hunk = nil
					return
				}
				s := st[path]
				if s != nil && !s.anchored {
					anchor, hasAnchor := anchors[path]
					hit := -1
					if hasAnchor {
						for i, l := range hunk {
							if strings.Contains(l.Text, anchor) {
								hit = i
								break
							}
						}
					}
					changed := 0
					for _, l := range hunk {
						if l.Cls != "ctx" {
							changed++
						}
					}
					if hit >= 0 {
						// A big hunk often buries the interesting line far below its first twelve.
						s.frag = window(hunk, hit)
						s.anchored = true
					} else if changed >= fragMinKeep {
						if score := hunkScore(hunk); score > s.score {
							s.score = score
							// Start at the first changed line that is actual code — otherwise a
							// docblock above a new method fills the whole fragment.
							head := -1
							for i, l := range hunk {
								if l.Cls != "ctx" && !isComment(l.Text) {
									head = i
									break
								}
							}
							if head < 0 {
								for i, l := range hunk {
									if l.Cls != "ctx" {
										head = i
										break
									}
								}
							}
							s.frag = window(hunk, max(head, 0))
						}
					}
				}
				hunk = nil
			}

			for i := 0; i < len(buf); {
				nl := strings.IndexByte(buf[i:], '\n')
				var line string
				if nl < 0 {
					line, i = buf[i:], len(buf)
				} else {
					line, i = buf[i:i+nl], i+nl+1
				}

				if strings.HasPrefix(line, "diff --git ") {
					flushHunk()
					inHunk = false
					path = ""
					if m := diffPath.FindStringSubmatch(line); m != nil {
						path = m[1]
					}
					if path != "" && want[path] && !skipped[path] {
						if _, seen := st[path]; !seen {
							order = append(order, path)
						}
						st[path] = &state{}
					} else {
						path = ""
					}
					continue
				}
				if path == "" {
					continue
				}
				if strings.HasPrefix(line, "@@") {
					flushHunk()
					inHunk = true
					continue
				}
				if !inHunk {
					continue
				}
				if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "\\") {
					continue
				}
				if line == "" || (line[0] != '+' && line[0] != '-' && line[0] != ' ') {
					flushHunk()
					inHunk = false
					continue
				}
				text := line[1:]
				if jsstr.Trim(text) == "" {
					continue
				}
				// Scan further into the hunk when an anchor has to be found in it.
				limit := fragLines * 3
				if _, ok := anchors[path]; ok {
					limit = hunkScanAnchored
				}
				if len(hunk) < limit {
					hunk = append(hunk, Line{classify(line), clip(text)})
				}
			}
			flushHunk()
		}
	}

	for _, p := range order {
		if s := st[p]; len(s.frag) > 0 {
			out[p] = Frag{s.frag, pickPreview(s.frag)}
		}
	}

	// Untracked files are absent from the patch — take their opening lines instead.
	for _, p := range paths {
		if _, done := out[p]; done || skipped[p] {
			continue
		}
		full, err := os.ReadFile(filepath.Join(repo, p))
		if err != nil || bytes.IndexByte(full, 0) >= 0 { // unreadable, or binary
			continue
		}
		if len(full) > newFileBytes {
			full = full[:newFileBytes]
		}
		text := DecodeUTF8(full)
		var frag []Line
		for i := 0; i < len(text) && len(frag) < fragLines; {
			nl := strings.IndexByte(text[i:], '\n')
			var line string
			if nl < 0 {
				line, i = text[i:], len(text)
			} else {
				line, i = text[i:i+nl], i+nl+1
			}
			if jsstr.Trim(line) != "" {
				frag = append(frag, Line{"add", clip(line)})
			}
		}
		if len(frag) > 0 {
			out[p] = Frag{frag, pickPreview(frag)}
		}
	}
	return out
}

// CrossCheckManifest compares a review-map manifest against the real git diff and returns
// errors for missing/extra files (line counts are advisory).
func CrossCheckManifest(rm any, repo, ref string) ([]string, error) {
	real, err := CollectManifest(repo, ref)
	if err != nil {
		return nil, err
	}
	var errors []string
	inMap := map[string]bool{}
	var mapOrder []string
	for _, r := range Iter(Prop(rm, "manifest")) {
		k := ToString(Index(r, 0))
		if !inMap[k] {
			inMap[k] = true
			mapOrder = append(mapOrder, k)
		}
	}
	inGit := map[string]bool{}
	var gitOrder []string
	for _, r := range real.Rows {
		if !inGit[r.Path] {
			inGit[r.Path] = true
			gitOrder = append(gitOrder, r.Path)
		}
	}
	for _, p := range gitOrder {
		if !inMap[p] {
			errors = append(errors, "diff file missing from the map: "+p)
		}
	}
	for _, p := range mapOrder {
		if !inGit[p] {
			errors = append(errors, "map lists a file that is not in the diff: "+p)
		}
	}
	return errors, nil
}

func sortStable(s []int, less func(a, b int) bool) {
	// insertion sort: tiny slices, and stability is what matters (V8's sort is stable)
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && less(s[j], s[j-1]); j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
