package pdf

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// PDF export prints with a Chromium-family browser already on the machine (Chrome, Chromium or
// Edge) — the same engine the viewer is designed and tested in, driven headless over CDP. The
// app ships no browser of its own: that would add hundreds of megabytes for one optional
// feature.

// DownloadHeadlessShell is the seam for fetching a private chrome-headless-shell once, for
// machines with no Chromium-family browser. Nil: not offered yet. When it is set, the app may
// offer it from the "PDF export needs Chrome" dialog and use the path it returns.
var DownloadHeadlessShell func(ctx context.Context) (string, error)

// browserCandidates lists where Chrome, Chromium and Edge live, most preferred first.
func browserCandidates() []string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		var out []string
		for _, root := range []string{"/Applications", filepath.Join(home, "Applications")} {
			out = append(out,
				filepath.Join(root, "Google Chrome.app/Contents/MacOS/Google Chrome"),
				filepath.Join(root, "Chromium.app/Contents/MacOS/Chromium"),
				filepath.Join(root, "Microsoft Edge.app/Contents/MacOS/Microsoft Edge"),
				filepath.Join(root, "Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary"),
			)
		}
		return out
	case "windows":
		local := os.Getenv("LOCALAPPDATA")
		pf, pf86 := os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")
		return []string{
			filepath.Join(pf, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(pf86, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(local, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(local, `Chromium\Application\chrome.exe`),
			filepath.Join(pf86, `Microsoft\Edge\Application\msedge.exe`),
			filepath.Join(pf, `Microsoft\Edge\Application\msedge.exe`),
			"chrome.exe", "msedge.exe",
		}
	default:
		return []string{
			"google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
			"microsoft-edge", "microsoft-edge-stable", "/snap/bin/chromium",
			"headless_shell", "chrome",
		}
	}
}

// FindBrowser returns the path of a Chromium-family browser, or "" when there is none. The
// WHYDIFF_CHROME environment variable, when set to an executable, wins; WHYDIFF_CHROME=none
// pretends there is no browser (how the no-browser path is tested and tried by hand).
func FindBrowser() string {
	if os.Getenv("WHYDIFF_CHROME") == "none" {
		return ""
	}
	if p := os.Getenv("WHYDIFF_CHROME"); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	for _, c := range browserCandidates() {
		if filepath.IsAbs(c) {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}
