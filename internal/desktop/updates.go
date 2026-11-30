package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Check GitHub Releases for a newer desktop-app build and report it — nothing more. There is
// no auto-install: the macOS builds are unsigned and an unsigned app cannot update itself in
// place, so a notifier (a banner with a Download button) is what works on every platform.

// CmpVersion compares two X.Y.Z versions: > 0 when a is newer than b.
func CmpVersion(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	num := func(p []string, i int) int {
		if i >= len(p) {
			return 0
		}
		n, _ := strconv.Atoi(leadingDigits(p[i]))
		return n
	}
	for i := 0; i < 3; i++ {
		if d := num(pa, i) - num(pb, i); d != 0 {
			return d
		}
	}
	return 0
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

// ReleaseAsset is one downloadable file of a release.
type ReleaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

// PickAsset is the installer for goos/goarch among a release's assets, or "" when none fits
// (the caller then opens the release page). Matched by the published file names: a macOS
// .dmg/.zip (Apple Silicon only), a Windows .exe, a Linux AppImage or .deb (amd64 only).
func PickAsset(assets []ReleaseAsset, goos, goarch string) string {
	find := func(re string) string {
		rx := regexp.MustCompile(re)
		for _, a := range assets {
			if a.Name != "" && a.URL != "" && rx.MatchString(strings.ToLower(a.Name)) {
				return a.URL
			}
		}
		return ""
	}
	first := func(res ...string) string {
		for _, re := range res {
			if u := find(re); u != "" {
				return u
			}
		}
		return ""
	}
	switch goos {
	case "darwin":
		if goarch == "arm64" {
			return first(`\.dmg$`, `mac\.zip$`)
		}
	case "windows":
		return find(`\.exe$`)
	case "linux":
		if goarch == "amd64" {
			return first(`\.appimage$`, `amd64\.deb$`, `\.deb$`)
		}
	}
	return ""
}

// Update is what a check found.
type Update struct {
	Available bool   `json:"available"`
	Latest    string `json:"latest"`
	Current   string `json:"current"`
	URL       string `json:"url"`
	AssetURL  string `json:"assetUrl"`
}

var appTag = regexp.MustCompile(`^app-v\d+\.\d+\.\d+$`)

// ReleasesURL is where the releases are listed; tests point it at a local server.
var ReleasesURL = "https://api.github.com/repos/smagew/whydiff/releases?per_page=30"

// CheckForUpdate looks for an app-v* release newer than current. It returns nil on any failure
// (offline, rate limit, a bad response): a notifier must never get in the way.
func CheckForUpdate(current, goos, goarch string, client *http.Client) *Update {
	if current == "" {
		return nil
	}
	if client == nil {
		client = &http.Client{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", ReleasesURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "whydiff-desktop")
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil
	}
	var rels []struct {
		Tag        string         `json:"tag_name"`
		HTMLURL    string         `json:"html_url"`
		Draft      bool           `json:"draft"`
		Prerelease bool           `json:"prerelease"`
		Assets     []ReleaseAsset `json:"assets"`
	}
	if json.NewDecoder(res.Body).Decode(&rels) != nil {
		return nil
	}
	type app struct {
		version, url string
		assets       []ReleaseAsset
	}
	var apps []app
	for _, r := range rels {
		// Only the desktop app's releases (app-vX.Y.Z), never the plugin's vX.Y.Z.
		if r.Draft || r.Prerelease || !appTag.MatchString(r.Tag) {
			continue
		}
		apps = append(apps, app{strings.TrimPrefix(r.Tag, "app-v"), r.HTMLURL, r.Assets})
	}
	if len(apps) == 0 {
		return nil
	}
	sort.SliceStable(apps, func(i, j int) bool { return CmpVersion(apps[i].version, apps[j].version) > 0 })
	latest := apps[0]
	u := &Update{Available: CmpVersion(latest.version, current) > 0, Latest: latest.version, Current: current, URL: latest.url}
	if u.Available {
		u.AssetURL = PickAsset(latest.assets, goos, goarch)
	}
	return u
}

var releasePage = regexp.MustCompile(`^https://github\.com/smagew/whydiff/releases/`)

// IsReleaseURL says whether u is one of this repository's release pages or downloads — the
// only URLs the renderer may ask the app to open.
func IsReleaseURL(u string) bool { return releasePage.MatchString(u) }
