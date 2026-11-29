package desktop

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestParseRepoAndMapPRs(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/owner/repo":     "owner/repo",
		"https://github.com/owner/repo.git": "owner/repo",
		"git@github.com:owner/repo.git":     "owner/repo",
		"https://github.com/o/r/pulls":      "o/r",
	} {
		r := ParseRepo(url)
		if r == nil || r.Owner+"/"+r.Repo != want {
			t.Fatalf("ParseRepo(%s) = %+v", url, r)
		}
	}
	if ParseRepo("https://gitlab.com/o/r") != nil {
		t.Fatal("ParseRepo rejects non-GitHub")
	}
	if !IsGithubURL("https://github.com/o/r") || !IsGithubURL("git@github.com:o/r.git") || IsGithubURL("https://example.com/o/r") {
		t.Fatal("IsGithubURL")
	}
	var arr []apiPR
	_ = json.Unmarshal([]byte(`[{"number":7,"title":"Add thing","user":{"login":"ann"},"base":{"ref":"main"},"head":{"ref":"feat"},"updated_at":"2026-08-12T09:00:00Z","draft":true}]`), &arr)
	m := MapPRs(arr)
	if len(m) != 1 || m[0] != (PR{Number: 7, Title: "Add thing", Author: "ann", BaseRef: "main", HeadRef: "feat", Updated: "2026-08-12", Draft: true}) {
		t.Fatalf("MapPRs shape: %+v", m)
	}
	if len(MapPRs(nil)) != 0 {
		t.Fatal("MapPRs tolerates nil")
	}
}

func TestFetchPRs(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/repos/o/r/pulls":
			_, _ = w.Write([]byte(`[{"number":3,"title":"t","user":{"login":"u"},"base":{"ref":"dev"},"head":{"ref":"h"},"updated_at":"2026-01-02T00:00:00Z"}]`))
		case "/repos/o/private/pulls":
			w.WriteHeader(404)
		default:
			w.WriteHeader(403)
		}
	}))
	defer srv.Close()
	old := GitHubAPI
	GitHubAPI = srv.URL
	defer func() { GitHubAPI = old }()
	prs := must(FetchPRs("https://github.com/o/r", "tok"))
	if len(prs) != 1 || prs[0].BaseRef != "dev" || auth != "Bearer tok" {
		t.Fatalf("prs %+v auth %q", prs, auth)
	}
	if _, err := FetchPRs("https://github.com/o/private", ""); err == nil || auth != "" {
		t.Fatal("404 is an error, and no token means no Authorization header")
	}
	if _, err := FetchPRs("https://github.com/o/limited", ""); err == nil {
		t.Fatal("403 is an error")
	}
}

var testAssets = []ReleaseAsset{
	{"whydiff-0.4.0-arm64.dmg", "u/dmg"},
	{"whydiff-0.4.0-arm64-mac.zip", "u/zip"},
	{"whydiff.Setup.0.4.0.exe", "u/exe"},
	{"whydiff-0.4.0.AppImage", "u/appimage"},
	{"whydiff-desktop_0.4.0_amd64.deb", "u/deb"},
}

func TestPickAssetAndVersions(t *testing.T) {
	for _, c := range []struct{ os, arch, want string }{
		{"darwin", "arm64", "u/dmg"}, {"darwin", "amd64", ""}, {"windows", "amd64", "u/exe"},
		{"linux", "amd64", "u/appimage"}, {"linux", "arm64", ""}, {"freebsd", "amd64", ""},
	} {
		if got := PickAsset(testAssets, c.os, c.arch); got != c.want {
			t.Fatalf("%s/%s → %q, want %q", c.os, c.arch, got, c.want)
		}
	}
	if PickAsset(testAssets[4:], "linux", "amd64") != "u/deb" || PickAsset(nil, "darwin", "arm64") != "" {
		t.Fatal("deb fallback / no assets")
	}
	if CmpVersion("0.2.0", "0.1.9") <= 0 || CmpVersion("0.1.2", "0.1.2") != 0 || CmpVersion("0.1.1", "0.1.2") >= 0 || CmpVersion("1.0.0", "0.9.9") <= 0 {
		t.Fatal("version compare")
	}
}

func TestCheckForUpdate(t *testing.T) {
	releases := []map[string]any{
		{"tag_name": "v0.24.0", "html_url": "https://github.com/smagew/whydiff/releases/tag/v0.24.0"},
		{"tag_name": "app-v0.1.1", "html_url": "https://github.com/smagew/whydiff/releases/tag/app-v0.1.1"},
		{"tag_name": "app-v0.2.0", "html_url": "https://github.com/smagew/whydiff/releases/tag/app-v0.2.0", "assets": []map[string]string{{"name": "whydiff.Setup.0.4.0.exe", "browser_download_url": "u/exe"}}},
		{"tag_name": "app-v0.1.2", "html_url": "https://github.com/smagew/whydiff/releases/tag/app-v0.1.2"},
		{"tag_name": "app-v0.3.0-rc", "prerelease": true, "html_url": "x"},
	}
	status, body := 200, releases
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	old := ReleasesURL
	ReleasesURL = srv.URL
	defer func() { ReleasesURL = old }()

	r := CheckForUpdate("0.1.2", "windows", "amd64", nil)
	if r == nil || !r.Available || r.Latest != "0.2.0" || r.Current != "0.1.2" || r.AssetURL != "u/exe" || r.URL != "https://github.com/smagew/whydiff/releases/tag/app-v0.2.0" {
		t.Fatalf("newest app-v release, not the plugin tag: %+v", r)
	}
	if r := CheckForUpdate("0.1.2", "darwin", "amd64", nil); r.AssetURL != "" {
		t.Fatal("no direct asset for a platform we do not build")
	}
	if r := CheckForUpdate("0.2.0", "darwin", "arm64", nil); r == nil || r.Available || r.Latest != "0.2.0" {
		t.Fatalf("already latest: %+v", r)
	}
	body = releases[:1]
	if CheckForUpdate("0.1.0", "darwin", "arm64", nil) != nil {
		t.Fatal("only plugin releases → nil")
	}
	status = 500
	if CheckForUpdate("0.1.0", "darwin", "arm64", nil) != nil {
		t.Fatal("non-ok → nil")
	}
	if CheckForUpdate("", "darwin", "arm64", nil) != nil {
		t.Fatal("no current version → nil")
	}
	ReleasesURL = "http://127.0.0.1:1/unreachable"
	if CheckForUpdate("0.1.0", "darwin", "arm64", nil) != nil {
		t.Fatal("offline → nil")
	}
	if !IsReleaseURL("https://github.com/smagew/whydiff/releases/download/app-latest/x.dmg") || IsReleaseURL("https://evil.example/releases/") {
		t.Fatal("only this repo's release URLs may be opened")
	}
}

func f64(v float64) *float64 { return &v }

func TestPlaceWindow(t *testing.T) {
	laptop := Rect{0, 25, 1512, 945}
	external := Rect{1512, 0, 2560, 1440}
	if p := PlaceWindow(nil, []Rect{laptop}); p.Width != DefaultWidth || p.Height != DefaultHeight || p.HasPos {
		t.Fatalf("nothing saved → defaults, centred: %+v", p)
	}
	if p := PlaceWindow(&Bounds{X: f64(100), Y: f64(80), Width: f64(1300), Height: f64(900)}, []Rect{laptop, external}); !p.HasPos || p.X != 100 || p.Y != 80 || p.Width != 1300 {
		t.Fatalf("usable bounds restored: %+v", p)
	}
	if p := PlaceWindow(&Bounds{X: f64(2000), Y: f64(400), Width: f64(1300), Height: f64(900)}, []Rect{laptop}); p.HasPos || p.Width != 1300 {
		t.Fatalf("off-screen position dropped, size kept: %+v", p)
	}
	if p := PlaceWindow(&Bounds{X: f64(1500), Y: f64(400), Width: f64(1300), Height: f64(900)}, []Rect{laptop}); p.HasPos {
		t.Fatal("12px of overlap is not on-screen")
	}
	if p := PlaceWindow(&Bounds{X: f64(1400), Y: f64(400), Width: f64(1300), Height: f64(900)}, []Rect{laptop}); !p.HasPos {
		t.Fatal("a properly overlapping window is kept")
	}
	if p := PlaceWindow(&Bounds{X: f64(10), Y: f64(40), Width: f64(200), Height: f64(100)}, []Rect{laptop}); p.Width < MinWidth || p.Height < MinHeight {
		t.Fatal("a size below the minimum is clamped up")
	}
	if p := PlaceWindow(&Bounds{Width: nil}, []Rect{laptop}); p.Width != DefaultWidth {
		t.Fatal("a corrupt entry falls back to the defaults")
	}

	file := filepath.Join(t.TempDir(), "window.json")
	ws := OpenWindowState(file)
	if ws.Saved() != nil {
		t.Fatal("no file → nothing saved")
	}
	ws.Remember(Rect{12, 34, 1200, 800}, true)
	if p := ws.Place([]Rect{laptop, external}); !p.Maximized || p.Width != 1200 || p.X != 12 {
		t.Fatalf("round trip carries bounds and the maximised flag: %+v", p)
	}
	_ = os.WriteFile(file, []byte(`{"x":"left","width":null}`), 0o644)
	if p := ws.Place([]Rect{laptop}); p.Width != DefaultWidth {
		t.Fatal("garbage in the file reads as nothing saved")
	}
}

func TestWhichBin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable bits")
	}
	dir := t.TempDir()
	good := filepath.Join(dir, "mytool")
	_ = os.WriteFile(good, []byte("#!/bin/sh\necho hi\n"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "notexec"), []byte("x\n"), 0o644)
	if WhichBin("mytool", dir) != good {
		t.Fatal("finds an executable on the given PATH")
	}
	if WhichBin("nope-xyz", dir) != "" || WhichBin("notexec", dir) != "" {
		t.Fatal("missing or non-executable → empty")
	}
	if WhichBin("mytool", "/no/such:"+dir+":/also/nope") != good {
		t.Fatal("scans every PATH entry")
	}
	if p := ResolvedPathEnv("a:b").Wait(); p != "a:b" {
		t.Fatal("a resolved PathEnv answers at once")
	}
}
