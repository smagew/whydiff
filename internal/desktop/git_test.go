package desktop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These are thin wrappers over git, so they run against real throwaway repositories — a mock
// would only test itself.

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitT(t, dir, "init", "-q", "-b", "main", ".")
	gitT(t, dir, "config", "user.email", "t@example.com")
	gitT(t, dir, "config", "user.name", "Test")
	gitT(t, dir, "config", "commit.gpgsign", "false")
	return dir
}

func commitFile(t *testing.T, dir, name, body, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-qm", msg)
}

func TestGitStateAndRanges(t *testing.T) {
	repo := newRepo(t)
	commitFile(t, repo, "f.txt", "a\n", "one")
	commitFile(t, repo, "f.txt", "b\n", "two")
	_ = os.WriteFile(filepath.Join(repo, "f.txt"), []byte("c\n"), 0o644) // uncommitted
	st := ReadGitState(repo, 30, "")
	if !st.OK {
		t.Fatalf("gitState should be ok: %s", st.Reason)
	}
	if !st.Uncommitted.Dirty || st.Uncommitted.Count < 1 {
		t.Fatal("uncommitted change not detected")
	}
	if len(st.Commits) != 2 || st.Commits[0].Subject != "two" {
		t.Fatalf("commits newest first: %+v", st.Commits)
	}
	c := st.Commits[0]
	if c.Hash == "" || c.Short == "" || c.Date == "" || c.Author != "Test" {
		t.Fatalf("commit record is incomplete: %+v", c)
	}
	if got := RangeForCommit(repo, c.Hash); got != c.Hash+"^.."+c.Hash {
		t.Fatalf("range for a normal commit: %s", got)
	}
	root := st.Commits[1].Hash
	if got := RangeForCommit(repo, root); got != EmptyTree+".."+root {
		t.Fatalf("range for the root commit falls back to the empty tree: %s", got)
	}
	if ReadGitState(t.TempDir(), 30, "").OK {
		t.Fatal("a non-repo reports ok:false")
	}
}

func browseRepo(t *testing.T) string {
	repo := newRepo(t)
	for i := 1; i <= 8; i++ {
		commitFile(t, repo, fmt.Sprintf("f%d.txt", i), fmt.Sprintf("content %d\n", i), fmt.Sprintf("commit %d", i))
	}
	gitT(t, repo, "branch", "feature/x")
	gitT(t, repo, "checkout", "-q", "feature/x")
	commitFile(t, repo, "only-on-feature.txt", "x\n", "feature work")
	gitT(t, repo, "checkout", "-q", "main")
	return repo
}

func TestGitBrowse(t *testing.T) {
	repo := browseRepo(t)

	st := ReadGitState(repo, 3, "")
	if len(st.Commits) != 3 || !st.More || st.Commits[0].Subject != "commit 8" {
		t.Fatalf("pages the log and says whether more exist: %+v", st)
	}
	if ReadGitState(repo, 50, "").More {
		t.Fatal("no more once the whole log fits")
	}

	next := must(MoreCommits(repo, 3, 3, ""))
	for _, c := range next.Commits {
		for _, f := range st.Commits {
			if c.Hash == f.Hash {
				t.Fatal("the pages overlap")
			}
		}
	}
	if next.Commits[0].Subject != "commit 5" {
		t.Fatalf("a second page continues where the first stopped: %s", next.Commits[0].Subject)
	}

	onFeature := ReadGitState(repo, 5, "feature/x")
	if onFeature.Commits[0].Subject != "feature work" || *onFeature.Branch != "main" || onFeature.Ref != "feature/x" {
		t.Fatalf("a branch other than the checked-out one can be walked: %+v", onFeature)
	}

	b := must(ListBranches(repo))
	if b.Current == nil || *b.Current != "main" || !slices.Contains(b.Local, "feature/x") || !slices.Contains(b.Local, "main") {
		t.Fatalf("branches with the current one named: %+v", b)
	}

	if r := must(CompareRange(repo, "main", "feature/x")); r != "main...feature/x" {
		t.Fatalf("a comparison range is base...head: %s", r)
	}
	if _, err := CompareRange(repo, "main", "no-such-branch"); err == nil || !strings.Contains(err.Error(), "unknown ref: no-such-branch") {
		t.Fatalf("unknown refs are named: %v", err)
	}
	if _, err := CompareRange(repo, "", "main"); err == nil || !strings.Contains(err.Error(), "pick both") {
		t.Fatalf("both refs are needed: %v", err)
	}
	if !RefExists(repo, "feature/x") || RefExists(repo, "nope") {
		t.Fatal("refExists")
	}
}

// The regression this exists for: every analysed PR used to leave its scratch ref in the
// clone forever, pinning objects against gc.
func TestPrunePRRefs(t *testing.T) {
	repo := browseRepo(t)
	for n := 1; n <= 7; n++ {
		gitT(t, repo, "branch", fmt.Sprintf("%s%d", PRRefPrefix, n), "main")
	}
	keep := PRRefPrefix + "7"
	if _, err := PrunePRRefs(repo, 5, []string{keep}); err != nil {
		t.Fatal(err)
	}
	after := must(refNames(repo, "refs/heads/"+PRRefPrefix+"*"))
	if len(after) != 5 || !slices.Contains(after, keep) {
		t.Fatalf("pruned to the keep count, the ref in use kept: %v", after)
	}
	b := must(ListBranches(repo))
	for _, n := range b.Local {
		if strings.HasPrefix(n, PRRefPrefix) {
			t.Fatal("scratch refs are not offered as branches")
		}
	}
}

// Clone streams progress and leaves a repo whose state reads; a fresh clone's remote branches
// are offered, its origin/HEAD is not (newer git prints it as a bare "origin").
func TestCloneAndRemoteBranches(t *testing.T) {
	src := browseRepo(t)
	dest := filepath.Join(t.TempDir(), "clone")
	var lines []string
	if err := Clone(src, dest, func(l string) { lines = append(lines, l) }); err != nil {
		t.Fatal(err)
	}
	st := ReadGitState(dest, 30, "")
	if !st.OK || st.Commits[0].Subject != "commit 8" {
		t.Fatalf("cloned repo state: %+v", st)
	}
	if len(lines) == 0 {
		t.Fatal("clone progress was not streamed")
	}
	b := must(ListBranches(dest))
	if !slices.Contains(b.Remote, "origin/feature/x") {
		t.Fatalf("a remote-only branch is offered: %+v", b)
	}
	for _, r := range b.Remote {
		if r == "origin" || strings.HasSuffix(r, "/HEAD") || r == "origin/main" {
			t.Fatalf("not a reviewable branch: %q in %v", r, b.Remote)
		}
	}
	if err := Clone(filepath.Join(t.TempDir(), "nope"), filepath.Join(t.TempDir(), "x"), nil); err == nil || !strings.HasPrefix(err.Error(), "clone failed:") {
		t.Fatalf("a failing clone says so: %v", err)
	}
}

func TestFetchPRRange(t *testing.T) {
	src := browseRepo(t)
	// A PR head as GitHub exposes it: refs/pull/<n>/head.
	gitT(t, src, "update-ref", "refs/pull/42/head", "feature/x")
	dest := filepath.Join(t.TempDir(), "clone")
	if err := Clone(src, dest, nil); err != nil {
		t.Fatal(err)
	}
	r := must(FetchPRRange(dest, 42, "main"))
	if r != "origin/main..."+PRRefPrefix+"42" {
		t.Fatalf("PR range: %s", r)
	}
	if !RefExists(dest, PRRefPrefix+"42") {
		t.Fatal("the PR head was fetched into its scratch ref")
	}
}
