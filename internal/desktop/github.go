package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// GitHub bits: parse a repo URL, and list a repo's open pull requests through the REST API.
// Unauthenticated by default (fine for public repos, rate-limited); a token lifts the limit and
// reaches private repos.

// Repo is owner/repo.
type Repo struct{ Owner, Repo string }

var githubRepo = regexp.MustCompile(`github\.com[/:]([^/]+)/([^/]+)`)

// ParseRepo reads owner/repo from https://github.com/owner/repo(.git), the git@ form, or a
// deeper GitHub URL; nil for anything else.
func ParseRepo(url string) *Repo {
	m := githubRepo.FindStringSubmatch(strings.TrimSuffix(strings.TrimSpace(url), ".git"))
	if m == nil {
		return nil
	}
	return &Repo{Owner: m[1], Repo: m[2]}
}

var githubURL = regexp.MustCompile(`^(https?://github\.com/|git@github\.com:)[^/:]+/[^/]+`)

// IsGithubURL says whether u looks like a GitHub repository URL.
func IsGithubURL(u string) bool { return githubURL.MatchString(strings.TrimSpace(u)) }

// PR is the small shape of a pull request the UI needs.
type PR struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Author  string `json:"author"`
	BaseRef string `json:"baseRef"`
	HeadRef string `json:"headRef"`
	Updated string `json:"updated"`
	Draft   bool   `json:"draft"`
}

type apiPR struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	User   *struct {
		Login string `json:"login"`
	} `json:"user"`
	Base *struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head *struct {
		Ref string `json:"ref"`
	} `json:"head"`
	UpdatedAt string `json:"updated_at"`
	Draft     bool   `json:"draft"`
}

// MapPRs maps the API's pull request objects to PR.
func MapPRs(arr []apiPR) []PR {
	out := []PR{}
	for _, p := range arr {
		pr := PR{Number: p.Number, Title: p.Title, Author: "?", BaseRef: "main", Draft: p.Draft}
		if p.User != nil && p.User.Login != "" {
			pr.Author = p.User.Login
		}
		if p.Base != nil && p.Base.Ref != "" {
			pr.BaseRef = p.Base.Ref
		}
		if p.Head != nil {
			pr.HeadRef = p.Head.Ref
		}
		if len(p.UpdatedAt) >= 10 {
			pr.Updated = p.UpdatedAt[:10]
		}
		out = append(out, pr)
	}
	return out
}

// GitHubAPI is the API base; tests point it at a local server.
var GitHubAPI = "https://api.github.com"

// FetchPRs lists a repository's open pull requests.
func FetchPRs(url, token string) ([]PR, error) {
	r := ParseRepo(url)
	if r == nil {
		return nil, errors.New("not a GitHub repo URL")
	}
	req, err := http.NewRequest("GET", fmt.Sprintf("%s/repos/%s/%s/pulls?state=open&per_page=50", GitHubAPI, r.Owner, r.Repo), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "whydiff-desktop")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == 404:
		return nil, errors.New("repo not found (or private — set a GitHub token)")
	case res.StatusCode == 403:
		return nil, errors.New("GitHub rate limit or access denied — set a GitHub token")
	case res.StatusCode < 200 || res.StatusCode > 299:
		return nil, fmt.Errorf("GitHub API %d", res.StatusCode)
	}
	var arr []apiPR
	if err := json.NewDecoder(res.Body).Decode(&arr); err != nil {
		return nil, err
	}
	return MapPRs(arr), nil
}
