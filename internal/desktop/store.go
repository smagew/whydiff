// Package desktop holds the desktop app's main-process logic — the projects store, settings,
// git and GitHub access, the bridge to the whydiff CLI, update checks, window placement and the
// login-shell PATH — kept free of Wails so it is tested under plain `go test`.
package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Project is one remembered project: a local folder (Path) or a GitHub repository (URL).
// The JSON shape is the one the Electron app wrote to projects.json, so an existing store
// opens unchanged.
type Project struct {
	ID      int     `json:"id"`
	Name    string  `json:"name"`
	Kind    string  `json:"kind"` // "local" | "github"
	Path    *string `json:"path"`
	URL     *string `json:"url"`
	AddedAt string  `json:"added_at"`
}

// Analysis is one saved review map. Ref identifies what was mapped: a commit hash, a range
// such as "main...feat", "" for the working tree, or "pr:123". The map itself lives on disk
// under a directory named after the id.
type Analysis struct {
	ID        int    `json:"id"`
	ProjectID int    `json:"projectId"`
	Kind      string `json:"kind"` // "working" | "commit" | "pr"
	Ref       string `json:"ref"`
	Title     string `json:"title"`
	CreatedAt string `json:"created_at"`
}

type storeData struct {
	Seq      int        `json:"seq"`
	Projects []Project  `json:"projects"`
	Analyses []Analysis `json:"analyses"`
}

// Store is the projects store — a picked project is remembered and listed on the next launch —
// and the index of past analyses. A plain JSON file: no native dependency, and this scale (a
// lookup is a slice scan) never needs more. A local project is unique by its path, a GitHub one
// by its URL; adding the same one again returns the existing row.
type Store struct {
	mu   sync.Mutex
	file string
	data storeData
	now  func() time.Time
}

// OpenStore opens (or starts) the store at file. A corrupt file starts empty rather than
// crashing the app.
func OpenStore(file string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, err
	}
	s := &Store{file: file, now: time.Now}
	s.data = storeData{Projects: []Project{}, Analyses: []Analysis{}}
	if b, err := os.ReadFile(file); err == nil {
		var d storeData
		var probe map[string]json.RawMessage
		if json.Unmarshal(b, &probe) == nil && probe["projects"] != nil && json.Unmarshal(b, &d) == nil {
			if d.Projects == nil {
				d.Projects = []Project{}
			}
			if d.Analyses == nil {
				d.Analyses = []Analysis{}
			}
			s.data = d
		}
	}
	return s, nil
}

// isoNow is JavaScript's Date#toISOString: UTC, milliseconds, a Z suffix. Rows sort by it as
// strings, so it must stay in exactly this shape.
func (s *Store) isoNow() string { return s.now().UTC().Format("2006-01-02T15:04:05.000Z") }

// save writes through a temporary file and a rename, so a crash never leaves half a store.
func (s *Store) save() error {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

// ListProjects returns every project, newest first; the id breaks ties so two added in the
// same millisecond stay ordered.
func (s *Store) ListProjects() []Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Project{}, s.data.Projects...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AddedAt != out[j].AddedAt {
			return out[i].AddedAt > out[j].AddedAt
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// GetProject returns the project with this id, or nil.
func (s *Store) GetProject(id int) *Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Projects {
		if p.ID == id {
			p := p
			return &p
		}
	}
	return nil
}

// RemoveProject forgets a project; false when there was none with this id.
func (s *Store) RemoveProject(id int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.data.Projects[:0:0]
	for _, p := range s.data.Projects {
		if p.ID != id {
			kept = append(kept, p)
		}
	}
	if len(kept) == len(s.data.Projects) {
		return false, nil
	}
	s.data.Projects = kept
	return true, s.save()
}

// AddProject adds (or returns the existing) project. Kind "local" needs path, "github" needs
// url.
func (s *Store) AddProject(kind, path, url, name string) (Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch kind {
	case "local":
		if path == "" {
			return Project{}, errors.New("a local project needs a path")
		}
		for _, p := range s.data.Projects {
			if p.Kind == "local" && p.Path != nil && *p.Path == path {
				return p, nil
			}
		}
	case "github":
		if url == "" {
			return Project{}, errors.New("a github project needs a url")
		}
		for _, p := range s.data.Projects {
			if p.Kind == "github" && p.URL != nil && *p.URL == url {
				return p, nil
			}
		}
	default:
		return Project{}, fmt.Errorf("unknown project kind: %s", kind)
	}
	if name == "" {
		name = path + url
	}
	s.data.Seq++
	row := Project{ID: s.data.Seq, Name: name, Kind: kind, AddedAt: s.isoNow()}
	if kind == "local" {
		row.Path = &path
	} else {
		row.URL = &url
	}
	s.data.Projects = append(s.data.Projects, row)
	return row, s.save()
}

// AddAnalysis records a new analysis of a known project.
func (s *Store) AddAnalysis(projectID int, kind, ref, title string) (Analysis, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	known := false
	for _, p := range s.data.Projects {
		known = known || p.ID == projectID
	}
	if !known {
		return Analysis{}, fmt.Errorf("unknown project %d", projectID)
	}
	s.data.Seq++
	row := Analysis{ID: s.data.Seq, ProjectID: projectID, Kind: kind, Ref: ref, Title: title, CreatedAt: s.isoNow()}
	s.data.Analyses = append(s.data.Analyses, row)
	return row, s.save()
}

// GetAnalysis returns the analysis with this id, or nil.
func (s *Store) GetAnalysis(id int) *Analysis {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.data.Analyses {
		if a.ID == id {
			a := a
			return &a
		}
	}
	return nil
}

// TouchAnalysis restamps an analysis being regenerated in place — same id, ref and title —
// so it sorts to the top. Nil when the id is gone.
func (s *Store) TouchAnalysis(id int) (*Analysis, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Analyses {
		if s.data.Analyses[i].ID == id {
			s.data.Analyses[i].CreatedAt = s.isoNow()
			a := s.data.Analyses[i]
			return &a, s.save()
		}
	}
	return nil, nil
}

// RemoveAnalysis drops an analysis from the index; false when there was none with this id.
func (s *Store) RemoveAnalysis(id int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.data.Analyses[:0:0]
	for _, a := range s.data.Analyses {
		if a.ID != id {
			kept = append(kept, a)
		}
	}
	if len(kept) == len(s.data.Analyses) {
		return false, nil
	}
	s.data.Analyses = kept
	return true, s.save()
}

// ListAnalyses returns analyses newest first: all of them, one project's (projectID > 0), and
// at most limit (limit > 0).
func (s *Store) ListAnalyses(projectID, limit int) []Analysis {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Analysis{}
	for _, a := range s.data.Analyses {
		if projectID <= 0 || a.ProjectID == projectID {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// AnalysisForRef is the most recent analysis of a project for one ref, or nil — for marking a
// commit that already has a map.
func (s *Store) AnalysisForRef(projectID int, ref string) *Analysis {
	for _, a := range s.ListAnalyses(projectID, 0) {
		if a.Ref == ref {
			a := a
			return &a
		}
	}
	return nil
}

var repoTail = regexp.MustCompile(`([^/:]+/[^/]+)$`)

// RepoNameFromURL is the friendly "owner/repo" tail of a GitHub URL, .git stripped.
func RepoNameFromURL(url string) string {
	if m := repoTail.FindStringSubmatch(strings.TrimSuffix(url, ".git")); m != nil {
		return m[1]
	}
	return url
}
