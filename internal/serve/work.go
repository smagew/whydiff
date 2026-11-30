package serve

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/smagew/whydiff/internal/jsstr"
	"github.com/smagew/whydiff/internal/review"
)

// ── working a task in a throwaway worktree ──────────────────────────────────────
// Why a worktree: the whole point of the report is that no LLM edit lands in the reviewed
// tree unlooked-at. The agent gets a copy of that tree, produces a patch, and the patch is
// applied only when the reviewer says so. This isolates *files*, not the process — the worker
// can run commands, which is what makes it able to run the tests its criterion names, and is
// why the mode is opt-in.

// gitError is a failed git command, worded as Node's execFileSync error ("Command failed: …").
type gitError struct {
	cmd    string
	stderr string
	err    error
}

func (e *gitError) Error() string {
	msg := "Command failed: " + e.cmd
	if e.stderr != "" {
		msg += "\n" + e.stderr
	}
	return msg
}

// git runs git -C cwd argv… directly (no shell) and returns its stdout. Its stderr is also
// passed through to the server's stderr, as execFileSync does by default.
func (s *Server) git(cwd string, argv ...string) (string, error) {
	full := append([]string{"-C", cwd}, argv...)
	cmd := exec.Command("git", full...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, io.MultiWriter(&errb, s.errw)
	if err := cmd.Run(); err != nil {
		return out.String(), &gitError{cmd: "git " + strings.Join(full, " "), stderr: errb.String(), err: err}
	}
	return out.String(), nil
}

// stderrOr is `String(e.stderr || e.message)`.
func stderrOr(err error) string {
	if ge, ok := err.(*gitError); ok && ge.stderr != "" {
		return ge.stderr
	}
	return err.Error()
}

type worktree struct {
	dir, base, seeded string
	untracked         []string
}

func hex3() string {
	var b [3]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// makeWorktree makes a worktree holding what the reviewer is actually looking at. The
// reviewed change is often the working tree itself, so seeding from HEAD would hand the agent
// a tree without the diff under review. `git stash create` snapshots the modified tracked
// files as a commit without touching anything; untracked files cannot ride along, so they are
// reported rather than silently missing.
func (s *Server) makeWorktree(taskID string) (*worktree, error) {
	dir := filepath.Join(os.TempDir(), "whydiff-work-"+taskID+"-"+hex3())
	head, err := s.git(s.repo, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	wt := &worktree{dir: dir, base: jsstr.Trim(head), seeded: "HEAD"}
	dirty, err := s.git(s.repo, "status", "--porcelain")
	if err != nil {
		return nil, err
	}
	if jsstr.Trim(dirty) != "" {
		snap, err := s.git(s.repo, "stash", "create")
		if err != nil {
			return nil, err
		}
		if snap = jsstr.Trim(snap); snap != "" {
			wt.base, wt.seeded = snap, "the working tree as it stands"
		}
	}
	others, err := s.git(s.repo, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	for _, p := range strings.Split(others, "\n") {
		if p = jsstr.Trim(p); p != "" && !strings.HasPrefix(p, ".whydiff/") {
			wt.untracked = append(wt.untracked, p)
		}
	}
	if _, err := s.git(s.repo, "worktree", "add", "--detach", dir, wt.base); err != nil {
		return nil, err
	}
	return wt, nil
}

func (s *Server) dropWorktree(dir string) {
	if _, err := s.git(s.repo, "worktree", "remove", "--force", dir); err != nil {
		os.RemoveAll(dir)
	}
}

var worktreeLine = regexp.MustCompile(`(?m)^worktree ([^\n\r\x{2028}\x{2029}]+)$`)

// sweepWorktrees reclaims worktrees a killed run left behind. Ours are named
// `whydiff-work-*`: `prune` clears registrations whose directory is already gone (a reboot
// wiped the temp dir); a force-remove reclaims the ones a SIGKILL left on disk. Only our own
// worktrees are touched — never someone else's. Runs once at startup, under --work. (Two
// `serve --work` on one repo is unsupported — the worker lock is per process — so a second
// start reclaiming a first's in-flight worktree is not a real case.)
func (s *Server) sweepWorktrees() {
	s.git(s.repo, "worktree", "prune")
	list, err := s.git(s.repo, "worktree", "list", "--porcelain")
	if err != nil {
		return
	}
	cleaned := 0
	for _, block := range strings.Split(list, "\n\n") {
		m := worktreeLine.FindStringSubmatch(block)
		if m == nil || !strings.Contains(m[1], "/whydiff-work-") {
			continue
		}
		s.git(s.repo, "worktree", "remove", "--force", m[1])
		os.RemoveAll(m[1])
		cleaned++
	}
	if cleaned > 0 {
		s.git(s.repo, "worktree", "prune")
		s.logf("  ⌫ reclaimed %d leftover worktree(s) from a previous run\n", cleaned)
	}
}

// The produced patch, split for reading: file, counts, and the changed lines with the same
// add/del/ctx shape the report's own fragments use.
const (
	patchFiles = 40
	patchLines = 300
)

var patchPathRe = regexp.MustCompile(` b/([^\n\r\x{2028}\x{2029}]*)$`)

func parsePatch(text string) []any {
	files := []any{}
	var cur *review.Obj
	var hunks []any
	add, del := 0, 0
	flush := func() {
		if cur != nil {
			cur.Set("add", float64(add)).Set("del", float64(del)).Set("hunks", hunks)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			path := "?"
			// JS exec finds the leftmost " b/" from which `.*$` reaches the end.
			for i := 0; i < len(line); i++ {
				if strings.HasPrefix(line[i:], " b/") {
					if m := patchPathRe.FindStringSubmatch(line[i:]); m != nil {
						path = m[1]
						break
					}
				}
			}
			cur, hunks, add, del = review.NewObj("path", path, "isNew", false, "add", 0.0, "del", 0.0, "hunks", []any{}), []any{}, 0, 0
			if len(files) < patchFiles {
				files = append(files, cur)
			} else {
				cur = nil
			}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "new file mode") {
			cur.Set("isNew", true)
			continue
		}
		if strings.HasPrefix(line, "---") || strings.HasPrefix(line, "+++") || strings.HasPrefix(line, `\`) {
			continue
		}
		if strings.HasPrefix(line, "@@") {
			if len(hunks) < patchLines {
				hunks = append(hunks, []any{"ctx", jsSlice(line, 0, 200)})
			}
			continue
		}
		if line == "" {
			continue
		}
		c := line[0]
		if c != '+' && c != '-' && c != ' ' {
			continue
		}
		cls := "ctx"
		if c == '+' {
			add++
			cls = "add"
		} else if c == '-' {
			del++
			cls = "del"
		}
		if len(hunks) < patchLines {
			hunks = append(hunks, []any{cls, jsSlice(line, 1, 200)})
		}
	}
	flush()
	return files
}

func pathsOf(files []any) []any {
	out := make([]any, len(files))
	for i, f := range files {
		out[i] = f.(*review.Obj).Get("path")
	}
	return out
}

// workTask works one agreed task. One at a time: two agents at once would double the spend
// and make the report of what happened ambiguous, and neither is worth it for a queue a human
// is watching.
func (s *Server) workTask(w http.ResponseWriter, taskID string) {
	s.mu.Lock()
	s.refreshLocked()
	task := s.state.Task(taskID)
	if task == nil {
		s.mu.Unlock()
		writeJSON(w, 404, review.NewObj("error", "unknown task "+taskID))
		return
	}
	if st := task.Get("state"); !strictEq(st, "open") && !strictEq(st, "in_progress") {
		s.mu.Unlock()
		writeJSON(w, 400, review.NewObj("error", "task is "+str(st)+" — only an agreed task is worked"))
		return
	}
	if s.working != "" {
		busy := s.working
		s.mu.Unlock()
		writeJSON(w, 409, review.NewObj("error", "already working "+busy))
		return
	}
	s.working = taskID
	s.mu.Unlock()

	st := startStream(w)
	var steps []any
	var wt *worktree
	defer func() {
		if wt != nil {
			s.dropWorktree(wt.dir)
		}
		s.mu.Lock()
		s.working = ""
		s.mu.Unlock()
		st.end()
	}()
	fail := func(err error) {
		s.logf("  ✗ %s: %s\n", taskID, err.Error())
		st.emit(review.NewObj("kind", "error", "error", err.Error()))
	}
	var err error
	if wt, err = s.makeWorktree(taskID); err != nil {
		wt = nil
		fail(err)
		return
	}
	st.emit(event{"step", "worktree from " + wt.seeded}.obj())
	if len(wt.untracked) > 0 {
		st.emit(event{"step", fmt.Sprintf("%d untracked file(s) not carried over", len(wt.untracked))}.obj())
	}
	if strictEq(task.Get("state"), "open") {
		s.append([]*review.Obj{review.NewObj("type", "task.state", "taskId", taskID, "state", "in_progress")}, review.AppendOptions{By: "claude"})
	}
	s.logf("  ⚙ working %s in %s\n", taskID, wt.dir)
	s.mu.Lock()
	thread := review.ThreadOf(s.state, task)
	s.mu.Unlock()
	report, err := s.run(s.buildWorkPrompt(task, thread, wt), func(ev event) {
		if ev.Kind == "step" {
			steps = append(steps, ev.Text)
		}
		st.emit(ev.obj())
	}, runOpts{cwd: wt.dir, tools: writeTools, noDeny: true, timeout: s.workTimeout})
	if err != nil {
		fail(err)
		return
	}
	if _, err := s.git(wt.dir, "add", "-A"); err != nil {
		fail(err)
		return
	}
	patch, err := s.git(wt.dir, "diff", "--cached")
	if err != nil {
		fail(err)
		return
	}
	if jsstr.Trim(patch) == "" {
		// A resolution with an empty patch would be a lie; hand the task back instead.
		if err := s.append([]*review.Obj{
			review.NewObj("type", "note.added", "by", "claude", "kind", "report", "anchor", task.Get("anchor"), "taskId", taskID, "text", report),
			review.NewObj("type", "task.state", "taskId", taskID, "state", "open"),
		}, review.AppendOptions{By: "claude"}); err != nil {
			s.logf("  ! not journalled: %s\n", err.Error())
		}
		s.logf("  ∅ %s produced no changes\n", taskID)
		st.emit(s.withReview(review.NewObj("kind", "done", "empty", true, "report", report)))
		return
	}
	if err := os.MkdirAll(s.patchDir, 0o777); err != nil {
		fail(err)
		return
	}
	patchPath := filepath.Join(s.patchDir, taskID+".patch")
	if err := os.WriteFile(patchPath, []byte(patch), 0o666); err != nil {
		fail(err)
		return
	}
	files := parsePatch(patch)
	if steps == nil {
		steps = []any{}
	}
	if err := s.append([]*review.Obj{
		review.NewObj("type", "note.added", "by", "claude", "kind", "report", "anchor", task.Get("anchor"), "taskId", taskID, "text", report, "steps", steps),
		review.NewObj("type", "task.resolved", "taskId", taskID, "patch", patchPath, "files", pathsOf(files)),
	}, review.AppendOptions{By: "claude"}); err != nil {
		s.logf("  ! not journalled: %s\n", err.Error())
	}
	s.logf("  ✓ %s → %d file(s), patch %s\n", taskID, len(files), patchPath)
	st.emit(s.withReview(review.NewObj("kind", "done", "report", report, "patch", patchPath, "files", files)))
}

// applyPatch is the gate. A patch that does not apply cleanly is reported, never forced: the
// reviewed tree moved on, or this patch is already in it.
func (s *Server) applyPatch(w http.ResponseWriter, taskID string) {
	s.mu.Lock()
	s.refreshLocked()
	task := s.state.Task(taskID)
	s.mu.Unlock()
	res := get(task, "resolution")
	if task == nil || !truthy(get(res, "patch")) {
		writeJSON(w, 400, review.NewObj("error", "this task has no patch to apply"))
		return
	}
	patch := str(get(res, "patch"))
	if _, err := os.Stat(patch); err != nil {
		writeJSON(w, 400, review.NewObj("error", "patch is gone: "+patch))
		return
	}
	if _, err := s.git(s.repo, "apply", "--check", patch); err != nil {
		// Tell the two cases apart, because the fix differs. If the reverse patch applies
		// cleanly the change is already in the tree — nothing to do. Otherwise the tree moved
		// on since this task was worked, and the honest recovery is to re-run the task so the
		// worker rebases it on the tree as it stands now. The gate stays clean-or-refuse: a
		// patch that does not fit is never forced, so the working tree is never left
		// half-applied or carrying conflict markers.
		if _, rerr := s.git(s.repo, "apply", "--reverse", "--check", patch); rerr == nil {
			writeJSON(w, 409, review.NewObj("applied", true, "error", "this patch is already in your working tree — there is nothing to apply"))
			return
		}
		writeJSON(w, 409, review.NewObj("movedOn", true, "error", "the patch no longer fits the working tree — it changed since this task was worked. Re-run the task to rebase it on the tree as it stands now ("+jsSlice(jsstr.Trim(stderrOr(err)), 0, 200)+")"))
		return
	}
	if _, err := s.git(s.repo, "apply", patch); err != nil {
		writeJSON(w, 500, review.NewObj("error", jsSlice(jsstr.Trim(stderrOr(err)), 0, 300)))
		return
	}
	files := get(res, "files")
	if err := s.append([]*review.Obj{review.NewObj(
		"type", "note.added", "by", "reviewer", "kind", "decision", "anchor", task.Get("anchor"), "taskId", taskID,
		"applied", files,
		"text", "Patch applied to the working tree: "+join(files, ", "),
	)}, review.AppendOptions{}); err != nil {
		s.logf("  ! apply not journalled: %s\n", err.Error())
	}
	s.logf("  ⇩ applied %s to %s\n", taskID, s.repo)
	writeJSON(w, 200, s.withReview(review.NewObj("applied", files)))
}
