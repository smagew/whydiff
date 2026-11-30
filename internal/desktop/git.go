package desktop

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Thin git over a repo path: is this a repo, does it have uncommitted work, its commits and
// branches, a range for a commit, a PR or a comparison. Everything shells out to `git`
// (required by the rest of the toolchain anyway); only clone and the PR fetch write.

func gitRun(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}

// IsRepo says whether dir is the top of a git work tree (has a .git entry).
func IsRepo(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// Uncommitted summarises `git status --porcelain`: staged, unstaged or untracked work.
type Uncommitted struct {
	Dirty bool     `json:"dirty"`
	Count int      `json:"count"`
	Files []string `json:"files"`
}

// Commit is one log entry.
type Commit struct {
	Hash    string `json:"hash"`
	Short   string `json:"short"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
}

// Branches are the branches a user could review: local ones, plus remote-tracking ones with
// no local counterpart. Current is the checked-out branch, nil on a detached HEAD.
type Branches struct {
	Current *string  `json:"current"`
	Local   []string `json:"local"`
	Remote  []string `json:"remote"`
}

// GitState is everything the project view needs in one call. OK is false (with Reason) when
// the path is not a repo, so the UI can say so instead of erroring.
type GitState struct {
	OK          bool         `json:"ok"`
	Reason      string       `json:"reason,omitempty"`
	Branch      *string      `json:"branch,omitempty"`
	Ref         string       `json:"ref,omitempty"`
	Uncommitted *Uncommitted `json:"uncommitted,omitempty"`
	Commits     []Commit     `json:"commits,omitempty"`
	More        bool         `json:"more"`
	Branches    *Branches    `json:"branches,omitempty"`
}

// CommitPage is another page of commits.
type CommitPage struct {
	Commits []Commit `json:"commits"`
	More    bool     `json:"more"`
}

// GetUncommitted reports the work tree's uncommitted changes (the first 50 paths).
func GetUncommitted(dir string) (Uncommitted, error) {
	out, err := gitRun(dir, "status", "--porcelain")
	if err != nil {
		return Uncommitted{}, err
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	files := []string{}
	for i, l := range lines {
		if i == 50 {
			break
		}
		if len(l) > 3 {
			files = append(files, l[3:])
		}
	}
	return Uncommitted{Dirty: len(lines) > 0, Count: len(lines), Files: files}, nil
}

// RecentCommits lists n commits newest first, walking ref (default HEAD) and skipping skip.
// Unit- and record-separator delimited, so subjects with any punctuation survive.
func RecentCommits(dir string, n int, ref string, skip int) ([]Commit, error) {
	const sep, rec = "\x1f", "\x1e"
	args := []string{"log", fmt.Sprintf("-n%d", n), "--date=short", "--pretty=format:%H" + sep + "%h" + sep + "%s" + sep + "%an" + sep + "%ad" + rec}
	if skip > 0 {
		args = append(args, fmt.Sprintf("--skip=%d", skip))
	}
	if ref == "" {
		ref = "HEAD"
	}
	args = append(args, ref, "--")
	out, err := gitRun(dir, args...)
	if err != nil {
		return nil, err
	}
	commits := []Commit{}
	for _, r := range strings.Split(out, rec) {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		f := strings.Split(r, sep)
		for len(f) < 5 {
			f = append(f, "")
		}
		commits = append(commits, Commit{Hash: f[0], Short: f[1], Subject: f[2], Author: f[3], Date: f[4]})
	}
	return commits, nil
}

// PRRefPrefix names where a fetched PR head is parked locally: recognisable, and prunable,
// as ours.
const PRRefPrefix = "whydiff/pr-"

func refNames(dir, glob string, extra ...string) ([]string, error) {
	out, err := gitRun(dir, append(append([]string{"for-each-ref"}, extra...), "--format=%(refname:short)", glob)...)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}

// ListBranches lists the branches offered in the picker. A fresh clone has one local branch
// and a dozen remote ones, so remote-only branches are offered too; our PR scratch refs are not.
func ListBranches(dir string) (Branches, error) {
	all, err := refNames(dir, "refs/heads")
	if err != nil {
		return Branches{}, err
	}
	local := []string{}
	for _, n := range all {
		if !strings.HasPrefix(n, PRRefPrefix) {
			local = append(local, n)
		}
	}
	remotes, err := refNames(dir, "refs/remotes")
	if err != nil {
		return Branches{}, err
	}
	remote := []string{}
	for _, n := range remotes {
		short := n
		if i := strings.Index(n, "/"); i >= 0 {
			short = n[i+1:]
		}
		// refs/remotes/origin/HEAD reads back as "origin/HEAD" or, in newer git, a bare
		// "origin": neither is a branch.
		if strings.HasSuffix(n, "/HEAD") || !strings.Contains(n, "/") || slices.Contains(local, short) {
			continue
		}
		remote = append(remote, n)
	}
	b := Branches{Local: local, Remote: remote}
	if cur, err := CurrentBranch(dir); err == nil && cur != "HEAD" {
		b.Current = &cur
	}
	return b, nil
}

// RefExists says whether ref resolves to a commit in this repo.
func RefExists(dir, ref string) bool {
	_, err := gitRun(dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

// CompareRange is the range comparing two refs: base...head — what head introduces since the
// two diverged, which is what a reviewer means by "what's on this branch".
func CompareRange(dir, base, head string) (string, error) {
	b, h := strings.TrimSpace(base), strings.TrimSpace(head)
	if b == "" || h == "" {
		return "", errors.New("pick both a base and a branch to compare")
	}
	if !RefExists(dir, b) {
		return "", fmt.Errorf("unknown ref: %s", b)
	}
	if !RefExists(dir, h) {
		return "", fmt.Errorf("unknown ref: %s", h)
	}
	return b + "..." + h, nil
}

// CurrentBranch is the checked-out branch ("HEAD" when detached).
func CurrentBranch(dir string) (string, error) {
	out, err := gitRun(dir, "rev-parse", "--abbrev-ref", "HEAD")
	return strings.TrimSpace(out), err
}

// ReadGitState reads a repo's state; limit commits of ref (default: the checked-out branch),
// and whether another page exists behind them.
func ReadGitState(dir string, limit int, ref string) GitState {
	if limit <= 0 {
		limit = 30
	}
	if !IsRepo(dir) {
		return GitState{OK: false, Reason: "not a git repository"}
	}
	changes, err := GetUncommitted(dir)
	if err != nil {
		return GitState{OK: false, Reason: err.Error()}
	}
	page, err := RecentCommits(dir, limit+1, ref, 0)
	if err != nil {
		return GitState{OK: false, Reason: err.Error()}
	}
	st := GitState{OK: true, Uncommitted: &changes}
	if cur, err := CurrentBranch(dir); err == nil {
		st.Branch = &cur
	}
	br, err := ListBranches(dir)
	if err != nil {
		br = Branches{Local: []string{}, Remote: []string{}}
	}
	st.Branches = &br
	st.Ref = ref
	if st.Ref == "" && st.Branch != nil {
		st.Ref = *st.Branch
	}
	if st.Ref == "" {
		st.Ref = "HEAD"
	}
	st.More = len(page) > limit
	if st.More {
		page = page[:limit]
	}
	st.Commits = page
	return st
}

// MoreCommits is the next page of commits for the branch already shown.
func MoreCommits(dir string, limit, skip int, ref string) (CommitPage, error) {
	if limit <= 0 {
		limit = 30
	}
	page, err := RecentCommits(dir, limit+1, ref, skip)
	if err != nil {
		return CommitPage{}, err
	}
	more := len(page) > limit
	if more {
		page = page[:limit]
	}
	return CommitPage{Commits: page, More: more}, nil
}

// EmptyTree is git's empty tree: the "parent" of a root commit.
const EmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// RangeForCommit is the diff range for one commit: parent..commit, or emptytree..commit for a
// root commit so its first files still show.
func RangeForCommit(dir, hash string) string {
	if _, err := gitRun(dir, "rev-parse", "--verify", hash+"^"); err == nil {
		return hash + "^.." + hash
	}
	return EmptyTree + ".." + hash
}

// Clone clones url (a GitHub URL or any git remote — even a local path, which is how it is
// tested) into dest, handing each of git's progress lines to onProgress.
func Clone(url, dest string, onProgress func(string)) error {
	cmd := exec.Command("git", "clone", "--progress", url, dest)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("clone failed: %w", err)
	}
	last := readProgress(stderr, onProgress)
	if err := cmd.Wait(); err != nil {
		if last == "" {
			last = err.Error()
		}
		return fmt.Errorf("clone failed: %s", last)
	}
	return nil
}

// readProgress splits git's progress output on \r and \n (it redraws one line with \r) and
// returns the last non-empty line, for an error message.
func readProgress(r io.Reader, onProgress func(string)) string {
	sc := bufio.NewScanner(r)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	last := ""
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			last = l
			if onProgress != nil {
				onProgress(l)
			}
		}
	}
	return last
}

// FetchPRRange fetches PR number's head into a local scratch ref and returns its range,
// origin/<base>...<scratch> (what the PR introduces). Older scratch refs are pruned on the
// way, or every PR ever analysed would pin its objects in the clone forever.
func FetchPRRange(dir string, number int, baseRef string) (string, error) {
	local := fmt.Sprintf("%s%d", PRRefPrefix, number)
	if _, err := gitRun(dir, "fetch", "--force", "origin", fmt.Sprintf("pull/%d/head:%s", number, local)); err != nil {
		return "", err
	}
	_, _ = PrunePRRefs(dir, 5, []string{local})
	return "origin/" + baseRef + "..." + local, nil
}

// PrunePRRefs drops our PR scratch refs, keeping the keep most recently committed-to plus
// those in exclude (the one in use). It returns the refs removed.
func PrunePRRefs(dir string, keep int, exclude []string) ([]string, error) {
	refs, err := refNames(dir, "refs/heads/"+PRRefPrefix+"*", "--sort=-committerdate")
	if err != nil {
		return nil, err
	}
	var candidates []string
	for _, r := range refs {
		if !slices.Contains(exclude, r) {
			candidates = append(candidates, r)
		}
	}
	start := max(0, keep-len(exclude))
	if start > len(candidates) {
		start = len(candidates)
	}
	doomed := candidates[start:]
	for _, r := range doomed {
		_, _ = gitRun(dir, "branch", "-D", r)
	}
	return doomed, nil
}
