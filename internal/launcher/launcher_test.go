// Package launcher tests bin/whydiff, the shell launcher the plugin calls: it must run the binary
// of the plugin's own version, download it once from the release, refuse a download whose
// checksum does not match, and say clearly why when it cannot get the binary.
package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

const version = "9.8.7"

// plugin lays out a plugin root with only the launcher and plugin.json, so no whydiff-local
// exists and the launcher has to use the cache or the release.
func plugin(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	src, err := os.ReadFile(filepath.Join("..", "..", "bin", "whydiff"))
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	os.MkdirAll(filepath.Join(root, ".claude-plugin"), 0o755)
	os.WriteFile(filepath.Join(root, "bin", "whydiff"), src, 0o755)
	os.WriteFile(filepath.Join(root, ".claude-plugin", "plugin.json"), []byte(fmt.Sprintf("{\n  \"name\": \"whydiff\",\n  \"version\": \"%s\"\n}\n", version)), 0o644)
	return root
}

// fakeBinary is a tiny program standing in for whydiff: it prints its arguments.
func fakeBinary(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nimport (\"fmt\";\"os\";\"strings\")\nfunc main(){fmt.Println(\"fake whydiff:\", strings.Join(os.Args[1:], \" \"))}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fake\ngo 1.26\n"), 0o644)
	out := filepath.Join(dir, "fake")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake: %v\n%s", err, b)
	}
	b, _ := os.ReadFile(out)
	return b
}

func asset() string {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	return fmt.Sprintf("whydiff-%s-%s%s", runtime.GOOS, runtime.GOARCH, exe)
}

// release serves /v<version>/<asset> and /v<version>/SHA256SUMS, counting downloads.
func release(t *testing.T, bin []byte, sums string) (*httptest.Server, *int32) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v" + version + "/" + asset():
			atomic.AddInt32(&hits, 1)
			w.Write(bin)
		case "/v" + version + "/SHA256SUMS":
			w.Write([]byte(sums))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func run(t *testing.T, root, url, cache string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.Join(root, "bin", "whydiff")}, args...)...)
	cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache, "WHYDIFF_RELEASE_URL="+url, "WHYDIFF_BIN=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDownloadsOnceThenRunsFromCache(t *testing.T) {
	bin := fakeBinary(t)
	srv, hits := release(t, bin, sum(bin)+"  "+asset()+"\n"+strings.Repeat("0", 64)+"  whydiff-other-os\n")
	root, cache := plugin(t), t.TempDir()
	out, err := run(t, root, srv.URL, cache, "merge", "--repo", "a b")
	if err != nil || !strings.Contains(out, "fake whydiff: merge --repo a b") {
		t.Fatalf("first run must download and run the binary with the same arguments: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(cache, "whydiff", version, "whydiff")); err != nil && runtime.GOOS != "windows" {
		t.Fatalf("the binary must be cached under the plugin version: %v", err)
	}
	srv.Close() // the second run must not need the network at all
	out, err = run(t, root, srv.URL, cache, "version")
	if err != nil || !strings.Contains(out, "fake whydiff: version") {
		t.Fatalf("second run must use the cache: %v\n%s", err, out)
	}
	if *hits != 1 {
		t.Fatalf("downloaded %d times, want once", *hits)
	}
}

func TestRefusesABinaryWhoseChecksumDiffers(t *testing.T) {
	bin := fakeBinary(t)
	srv, _ := release(t, bin, strings.Repeat("a", 64)+"  "+asset()+"\n")
	root, cache := plugin(t), t.TempDir()
	out, err := run(t, root, srv.URL, cache, "version")
	if err == nil || !strings.Contains(out, "checksum mismatch") || strings.Contains(out, "fake whydiff") {
		t.Fatalf("a mismatching download must be refused and never run: %v\n%s", err, out)
	}
	if entries, _ := os.ReadDir(filepath.Join(cache, "whydiff", version)); len(entries) != 0 {
		t.Fatalf("nothing may be left in the cache after a refused download: %v", entries)
	}
}

func TestSaysWhyWhenTheBinaryIsUnavailable(t *testing.T) {
	bin := fakeBinary(t)
	cases := map[string]struct{ sums, url, want string }{
		"not in SHA256SUMS": {sums: strings.Repeat("0", 64) + "  whydiff-other-os\n", want: "is not listed in the v" + version + " SHA256SUMS"},
		"offline":           {url: "http://127.0.0.1:1", want: "offline, or the v" + version + " release is still being built"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _ := release(t, bin, c.sums)
			url := srv.URL
			if c.url != "" {
				url = c.url
			}
			out, err := run(t, plugin(t), url, t.TempDir(), "version")
			if err == nil || !strings.Contains(out, c.want) {
				t.Fatalf("want an error saying %q, got %v\n%s", c.want, err, out)
			}
		})
	}
}

func TestPrefersWhydiffBinAndALocalBuild(t *testing.T) {
	bin := fakeBinary(t)
	root := plugin(t)
	local := filepath.Join(root, "bin", "whydiff-local")
	os.WriteFile(local, bin, 0o755)
	out, err := run(t, root, "http://127.0.0.1:1", t.TempDir(), "x")
	if err != nil || !strings.Contains(out, "fake whydiff: x") {
		t.Fatalf("a local build must be used without any download: %v\n%s", err, out)
	}
}

// `whydiff run` hands claude a --plugin-dir; when the caller gives none it is the plugin the
// launcher belongs to, which the cached binary cannot know unless the launcher says so.
func TestTellsTheBinaryWhichPluginItServes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stand-in")
	}
	root := plugin(t)
	show := filepath.Join(t.TempDir(), "show")
	os.WriteFile(show, []byte("#!/bin/sh\nprintf 'root=%s' \"$WHYDIFF_PLUGIN_ROOT\"\n"), 0o755)
	cmd := exec.Command("sh", filepath.Join(root, "bin", "whydiff"), "run")
	cmd.Env = append(os.Environ(), "WHYDIFF_BIN="+show, "WHYDIFF_PLUGIN_ROOT=")
	out, err := cmd.CombinedOutput()
	real, _ := filepath.EvalSymlinks(root)
	if err != nil || (string(out) != "root="+root && string(out) != "root="+real) {
		t.Fatalf("the binary must get WHYDIFF_PLUGIN_ROOT=%s: %v %q", root, err, out)
	}
}
