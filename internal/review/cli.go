package review

// The two command lines over the journal — `whydiff review` and `whydiff rebind` — kept
// here, beside the library, so their output and exit codes are tested with it.

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smagew/whydiff/internal/jsstr"
)

// resolvePath is node's path.resolve(p): absolute and cleaned.
func resolvePath(p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(Cwd(), p)
}

// Cwd is node's process.cwd(): the physical working directory, symlinks resolved, as
// getcwd(3) returns it. os.Getwd may answer with $PWD, which keeps symlinks (/var vs
// /private/var on macOS), and printed paths would then differ from what Node printed.
func Cwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	if real, err := filepath.EvalSymlinks(wd); err == nil {
		return real
	}
	return wd
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// argv is the flag access review.mjs and rebind.mjs use: `args[args.indexOf(name) + 1]`,
// which is null when the flag is absent and undefined when it is the last word.
type argv []string

func (a argv) index(name string) int {
	for i, w := range a {
		if w == name {
			return i
		}
	}
	return -1
}

func (a argv) flag(name string) bool { return a.index(name) >= 0 }

func (a argv) val(name string) any {
	i := a.index(name)
	if i < 0 {
		return nil
	}
	if i+1 < len(a) {
		return a[i+1]
	}
	return Undefined
}

// accLine is `${a.type}: ${a.name || a.key || a.what || ”}` (a defaults to {} when undefined).
func accLine(a any) string {
	if a == Undefined {
		a = NewObj()
	}
	return toStr(get(a, "type")) + ": " + toStr(or(or(or(get(a, "name"), get(a, "key")), get(a, "what")), ""))
}

// sliceOf is `v.slice(0, n)` on a string (UTF-16 units) or an array; anything else has no slice.
func sliceOf(v any, n int) string {
	switch x := v.(type) {
	case string:
		return jsstr.Slice(x, 0, n)
	case []any:
		if len(x) > n {
			x = x[:n]
		}
		return toStr(x)
	}
	throw("%s.slice is not a function", typeName(v))
	return ""
}

// RunReview is `whydiff review`: read and drive the journal from a terminal.
//
//	whydiff review <dir>                       what the review stands at
//	whydiff review <dir> --json [--map <f>]    the whole projection
//	whydiff review <dir> --next                the next task + its discussion
//	whydiff review <dir> --thread <taskId>     one task + its discussion
//	whydiff review <dir> --start <taskId>
//	whydiff review <dir> --resolve <taskId> --patch <f> [--files a,b] [--commit sha]
//	whydiff review <dir> --verify <taskId> --evidence "<what ran, and its output>"
//	whydiff review <dir> --decline <taskId> --reason "…"
//	whydiff review <dir> --report <taskId> --text "…"
func RunReview(args []string, stdout, stderr io.Writer) (code int) {
	defer func() {
		if r := recover(); r != nil {
			te, ok := r.(*TypeError)
			if !ok {
				panic(r)
			}
			fmt.Fprintf(stderr, "TypeError: %s\n", te.Msg)
			code = 1
		}
	}()
	a := argv(args)
	dirArg := ".whydiff"
	for _, w := range a {
		if !strings.HasPrefix(w, "--") {
			dirArg = w
			break
		}
	}
	dir := resolvePath(dirArg)
	mapArg := a.val("--map")
	if !a.flag("--map") {
		mapArg = filepath.Join(dir, "review-map.json")
	}
	die := func(msg string) int { fmt.Fprintln(stderr, msg); return 1 }
	fail := func(err error) int {
		var te *TypeError
		if errors.As(err, &te) {
			return die("TypeError: " + te.Msg)
		}
		return die(err.Error())
	}

	// Writes. Every one goes through AppendEvents, so the CLI cannot record what the
	// journal would refuse — a work session gets the same rules the page gets.
	write := func(ev *Obj, said string) int {
		if _, _, err := AppendEvents(dir, []*Obj{ev}, AppendOptions{By: "claude"}); err != nil {
			return die("refused: " + err.Error())
		}
		fmt.Fprintln(stdout, said)
		return 0
	}
	switch {
	case a.flag("--start"):
		id := a.val("--start")
		return write(NewObj("type", "task.state", "taskId", id, "state", "in_progress"), toStr(id)+" → in progress")
	case a.flag("--resolve"):
		id := a.val("--resolve")
		files := []any{}
		filesArg, _ := or(a.val("--files"), "").(string)
		for _, f := range strings.Split(filesArg, ",") {
			if f = jsstr.Trim(f); f != "" {
				files = append(files, f)
			}
		}
		return write(NewObj("type", "task.resolved", "taskId", id, "patch", a.val("--patch"), "files", files,
			"commit", or(a.val("--commit"), Undefined)), fmt.Sprintf("%s → done, patch %s", toStr(id), toStr(a.val("--patch"))))
	case a.flag("--verify"):
		// Evidence is the output of something that ran. The work skill is told never to
		// pass its own opinion here, and `story`/`finding`/`manual` criteria are not its
		// to close — see skills/whydiff-work.
		id := a.val("--verify")
		return write(NewObj("type", "task.verified", "taskId", id, "evidence", a.val("--evidence")), toStr(id)+" → verified")
	case a.flag("--decline"):
		id := a.val("--decline")
		return write(NewObj("type", "task.state", "taskId", id, "state", "declined", "reason", a.val("--reason")), toStr(id)+" → declined")
	case a.flag("--report"):
		id := a.val("--report")
		_, _, state, err := ReadReview(dir)
		if err != nil {
			return fail(err)
		}
		task := state.findTask(id)
		if task == nil {
			return die("unknown task " + toStr(id))
		}
		return write(NewObj("type", "note.added", "kind", "report", "anchor", task.Get("anchor"), "taskId", id, "text", a.val("--text")),
			"noted on "+toStr(id))
	}

	_, skipped, state, err := ReadReview(dir)
	if err != nil {
		return fail(err)
	}
	var cov *Coverage
	if mp, ok := mapArg.(string); ok && exists(mp) {
		if data, rerr := os.ReadFile(mp); rerr == nil {
			if rm, perr := Parse(data); perr == nil {
				if c, cerr := CoverageOf(rm, state); cerr == nil {
					cov = c
				}
			}
		}
	}
	out := func(format string, x ...any) { fmt.Fprintf(stdout, format+"\n", x...) }
	switch {
	case a.flag("--json"):
		var v any = state
		if cov != nil {
			v = WithCoverage{State: state, Coverage: cov}
		}
		fmt.Fprint(stdout, Stringify(v, 1)+"\n")
	case a.flag("--next") || a.flag("--thread"):
		// What a work session needs and nothing else: one task, its criterion, and the
		// discussion that produced it.
		var task *Obj
		if a.flag("--thread") {
			if task = state.findTask(a.val("--thread")); task == nil {
				return die("unknown task " + toStr(a.val("--thread")))
			}
		} else if task, err = NextTask(state); err != nil {
			return fail(err)
		}
		if task == nil {
			out("nothing to work: no open task in the journal")
			return 0
		}
		anchor := task.Obj("anchor")
		out("task     %s (%s)", toStr(task.Get("taskId")), toStr(task.Get("state")))
		out("spec     %s", toStr(task.Get("spec")))
		out("proof    %s", accLine(task.Get("acceptance")))
		stale := ""
		if truthy(anchor.Get("stale")) {
			stale = " [stale: its place in the report is gone]"
		}
		out("place    %s%s", toStr(or(anchor.Get("label"), anchor.Get("key"))), stale)
		if files := anchor.Get("files"); truthy(optGet(files, "length")) {
			list, ok := files.([]any)
			if !ok {
				throw("task.anchor.files.join is not a function")
			}
			out("files    %s", join(list, ", "))
		}
		if f := task.Get("finding"); truthy(f) {
			out("finding  %s", toStr(f))
		}
		if r := task.Get("resolution"); truthy(r) {
			out("patch    %s", toStr(get(r, "patch")))
		}
		out("discussion:")
		for _, n := range ThreadOf(state, task) {
			text, ok := n.Get("text").(string)
			if !ok {
				throw("n.text.replace is not a function")
			}
			out("  [%s %s] %s", toStr(n.Get("by")), toStr(n.Get("kind")), jsstr.Slice(collapseSpace(text), 0, 400))
			for _, v := range iterate(or(optGet(n.Get("proposal"), "variants"), []any{})) {
				out("    (%s) %s — %s", toStr(get(v, "kind")), toStr(get(v, "what")), accLine(get(v, "acceptance")))
			}
		}
	default:
		c := state.Counts
		out("review journal: %s", filepath.Join(dir, ReviewLog))
		out("  notes    %d (%d question(s), %d unanswered)", c.Notes, c.Questions, c.Unanswered)
		out("  tasks    %d — blocking %d · proposed %d · open %d · in progress %d · done %d · verified %d · declined %d",
			c.Tasks, c.Blocking, c.Proposed, c.Open, c.InProgress, c.Done, c.Verified, c.Declined)
		out("  maps     %d", len(state.Maps))
		if cov != nil {
			out("  decided  %d of %d finding(s) the map reported", cov.Decided, cov.Total)
			for _, f := range cov.Open {
				out("    · %s %s", toStr(f.Get("key")), sliceOf(f.Get("text"), 78))
			}
		}
		if len(state.Rebinds) > 0 {
			out("  rebinds  %d", len(state.Rebinds))
		}
		if len(state.Unknown) > 0 {
			out("  unknown  %d event(s) from a newer whydiff, kept as-is", len(state.Unknown))
		}
		if skipped > 0 {
			out("  skipped  %d unparseable line(s)", skipped)
		}
	}
	return 0
}

// MapID is the map's identity, so the journal records which observations this review has
// seen: `m_` + the first 6 hex digits of sha1(project|ref|generatedAt).
func MapID(rm any) string {
	meta := get(rm, "meta")
	src := join([]any{optGet(meta, "project"), optGet(meta, "ref"), optGet(meta, "generatedAt")}, "|")
	sum := sha1.Sum([]byte(src))
	return "m_" + hex.EncodeToString(sum[:])[:6]
}

// RunRebind is `whydiff rebind`: re-attaches a review journal to a freshly generated map.
//
//	whydiff rebind --repo <path> [--dir <d>] [--map <file>] [--dry]
//
// A map is an observation of one snapshot. Regenerate it and the places remarks were
// attached to have moved: a story is at a different index, a finding was resolved and is
// gone, a Logic block was rewritten. The journal outlives all of that, so something has to
// decide, per anchor, whether its place still exists.
//
// The rule is that nothing is dropped. A place that moved is rebound; a place that is gone
// is marked `stale` with its original text kept, so the thread still reads and says
// plainly that its home in the report is gone; a stale place whose text came back is
// revived. Silently discarding a remark is the one thing a review tool cannot do and stay
// trustworthy.
//
// Run it after merge/validate. With no journal in the repo it does nothing, which is why
// the pipeline can call it unconditionally.
func RunRebind(args []string, stdout, stderr io.Writer) (code int) {
	defer func() {
		if r := recover(); r != nil {
			te, ok := r.(*TypeError)
			if !ok {
				panic(r)
			}
			fmt.Fprintf(stderr, "TypeError: %s\n", te.Msg)
			code = 1
		}
	}()
	a := argv(args)
	opt := func(name, dflt string) string {
		if s, ok := a.val(name).(string); ok && s != "" {
			return s
		}
		return dflt
	}
	repo := resolvePath(opt("--repo", "."))
	dir := resolvePath(opt("--dir", filepath.Join(repo, ".whydiff")))
	mapPath := resolvePath(opt("--map", filepath.Join(dir, "review-map.json")))
	dry := a.flag("--dry")

	if !exists(filepath.Join(dir, ReviewLog)) {
		fmt.Fprintf(stdout, "rebind: no review journal in %s — nothing to rebind\n", dir)
		return 0
	}
	if !exists(mapPath) {
		fmt.Fprintf(stderr, "rebind: no map at %s\n", mapPath)
		return 1
	}
	data, err := os.ReadFile(mapPath)
	if err != nil {
		fmt.Fprintf(stderr, "rebind: %v\n", err)
		return 1
	}
	rm, err := Parse(data)
	if err != nil {
		fmt.Fprintf(stderr, "SyntaxError: %v\n", err)
		return 1
	}
	_, _, state, err := ReadReview(dir)
	if err != nil {
		fmt.Fprintf(stderr, "TypeError: %v\n", err)
		return 1
	}

	mapID := MapID(rm)
	plan := planRebinds(rm, state, mapID)
	var observed []*Obj
	seen := false
	for _, m := range state.Maps {
		if isStr(m.Get("mapId"), mapID) {
			seen = true
			break
		}
	}
	if !seen {
		meta := get(rm, "meta")
		observed = append(observed, NewObj("type", "map.observed", "by", "claude", "mapId", mapID,
			"ref", optGet(meta, "ref"), "generatedAt", optGet(meta, "generatedAt"), "stats", optGet(meta, "stats")))
	}

	say := func(format string, x ...any) { fmt.Fprintf(stdout, "  "+format+"\n", x...) }
	fmt.Fprintf(stdout, "rebind: %s\n", mapPath)
	recorded := " (already recorded)"
	if len(observed) > 0 {
		recorded = " (new to this journal)"
	}
	say("map      %s%s", mapID, recorded)
	s := plan.Summary
	skipped := ""
	if s.Skipped > 0 {
		skipped = fmt.Sprintf(" · %d not rebindable", s.Skipped)
	}
	say("anchors  %d unchanged · %d moved · %d now stale · %d revived%s", s.Unchanged, s.Moved, s.Stale, s.Revived, skipped)
	for _, e := range plan.Events {
		if isStr(e.Get("how"), "stale") {
			say("stale    %s", toStr(e.Get("oldKey")))
		} else {
			say("moved    %s → %s", toStr(e.Get("oldKey")), toStr(e.Get("newKey")))
		}
	}

	if dry {
		say("--dry: nothing written")
		return 0
	}
	if len(plan.Events) == 0 && len(observed) == 0 {
		say("journal already matches this map")
		return 0
	}
	if _, _, err := AppendEvents(dir, append(observed, plan.Events...), AppendOptions{By: "claude"}); err != nil {
		fmt.Fprintf(stderr, "rebind: refused — %s\n", err.Error())
		return 1
	}
	say("written to %s", filepath.Join(dir, ReviewLog))
	return 0
}
