package desktop

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// must unwraps a (value, error) pair; an error fails the test with its stack.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestStoreProjects(t *testing.T) {
	file := filepath.Join(t.TempDir(), "projects.json")
	s := must(OpenStore(file))
	if len(s.ListProjects()) != 0 {
		t.Fatal("starts empty")
	}
	a := must(s.AddProject("local", "/tmp/foo", "", "foo"))
	if a.ID == 0 || a.Kind != "local" || a.Path == nil || *a.Path != "/tmp/foo" || a.URL != nil {
		t.Fatalf("added a local project: %+v", a)
	}
	if must(s.AddProject("local", "/tmp/foo", "", "foo")).ID != a.ID {
		t.Fatal("a local project dedups by path")
	}
	if RepoNameFromURL("https://github.com/owner/repo.git") != "owner/repo" {
		t.Fatal("repo name from a URL")
	}
	s.now = func() time.Time { return time.Now().Add(time.Second) }
	g := must(s.AddProject("github", "", "https://github.com/owner/repo", RepoNameFromURL("https://github.com/owner/repo")))
	if g.Kind != "github" || g.URL == nil || *g.URL != "https://github.com/owner/repo" || g.Path != nil || g.Name != "owner/repo" {
		t.Fatalf("added a github project: %+v", g)
	}
	if must(s.AddProject("github", "", "https://github.com/owner/repo", "x")).ID != g.ID {
		t.Fatal("a github project dedups by url")
	}
	listed := s.ListProjects()
	if len(listed) != 2 || listed[0].ID != g.ID {
		t.Fatalf("two projects, newest first: %+v", listed)
	}
	if p := s.GetProject(a.ID); p == nil || *p.Path != "/tmp/foo" {
		t.Fatal("get by id")
	}
	if !must(s.RemoveProject(a.ID)) || len(s.ListProjects()) != 1 {
		t.Fatal("remove")
	}
	if must(s.RemoveProject(999999)) {
		t.Fatal("removing a missing id returns false")
	}
	if _, err := s.AddProject("local", "", "", "x"); err == nil {
		t.Fatal("a local project without a path is refused")
	}
	if _, err := s.AddProject("bogus", "/x", "", "x"); err == nil {
		t.Fatal("an unknown kind is refused")
	}
}

func TestStoreAnalyses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "projects.json")
	s := must(OpenStore(file))
	clock := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { clock = clock.Add(time.Millisecond); return clock }
	proj := must(s.AddProject("local", "/tmp/bar", "", "bar"))
	an1 := must(s.AddAnalysis(proj.ID, "commit", "abc123", "t1"))
	if an1.ID == 0 || an1.ProjectID != proj.ID || an1.Ref != "abc123" {
		t.Fatalf("added a commit analysis: %+v", an1)
	}
	an2 := must(s.AddAnalysis(proj.ID, "working", "", "wt"))
	if l := s.ListAnalyses(proj.ID, 0); len(l) != 2 || l[0].ID != an2.ID {
		t.Fatalf("two analyses, newest first: %+v", l)
	}
	if a := s.AnalysisForRef(proj.ID, "abc123"); a == nil || a.ID != an1.ID {
		t.Fatal("analysisForRef finds a commit map")
	}
	if s.AnalysisForRef(proj.ID, "nope") != nil {
		t.Fatal("analysisForRef is nil when none match")
	}
	t0 := s.GetAnalysis(an1.ID).CreatedAt
	touched := must(s.TouchAnalysis(an1.ID))
	if touched == nil || touched.ID != an1.ID || touched.Ref != "abc123" || touched.Title != "t1" || touched.CreatedAt <= t0 {
		t.Fatalf("touchAnalysis keeps id/ref/title and restamps: %+v", touched)
	}
	if s.ListAnalyses(proj.ID, 0)[0].ID != an1.ID {
		t.Fatal("a touched analysis sorts to the top")
	}
	if must(s.TouchAnalysis(999999)) != nil {
		t.Fatal("touchAnalysis on a missing id is nil")
	}
	if len(s.ListAnalyses(0, 1)) != 1 {
		t.Fatal("limit")
	}
	if _, err := s.AddAnalysis(999999, "commit", "x", ""); err == nil {
		t.Fatal("an analysis for an unknown project is refused")
	}
	if !must(s.RemoveAnalysis(an1.ID)) || len(s.ListAnalyses(proj.ID, 0)) != 1 {
		t.Fatal("removeAnalysis")
	}
	if len(must(OpenStore(file)).ListAnalyses(proj.ID, 0)) != 1 {
		t.Fatal("analyses persist across reopen")
	}
}

// An existing Electron-era projects.json opens unchanged: the Go app reads the same file.
func TestStoreReadsElectronFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "projects.json")
	legacy := `{"seq":3,"projects":[{"id":1,"name":"spy","kind":"local","path":"/Users/x/spy","url":null,"added_at":"2026-08-12T10:00:00.000Z"},{"id":2,"name":"o/r","kind":"github","path":null,"url":"https://github.com/o/r","added_at":"2026-08-12T11:00:00.000Z"}],"analyses":[{"id":3,"projectId":1,"kind":"commit","ref":"abc","title":"t","created_at":"2026-08-12T12:00:00.000Z"}]}`
	if err := os.WriteFile(file, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	s := must(OpenStore(file))
	if l := s.ListProjects(); len(l) != 2 || l[0].Name != "o/r" || l[1].Path == nil {
		t.Fatalf("legacy projects: %+v", l)
	}
	a := must(s.AddAnalysis(1, "working", "", ""))
	if a.ID != 4 {
		t.Fatalf("the id sequence continues from the legacy seq, got %d", a.ID)
	}
	// A corrupt file starts empty instead of crashing.
	bad := filepath.Join(t.TempDir(), "p.json")
	_ = os.WriteFile(bad, []byte("{nope"), 0o644)
	if len(must(OpenStore(bad)).ListProjects()) != 0 {
		t.Fatal("corrupt store starts empty")
	}
}
