// whydiff desktop: pick a project, browse its changes, run a review map, read it live — in a
// native window (Wails v2 over the system WebView). The same executable is also the `whydiff`
// CLI, so a run the app starts reaches it through the plugin's launcher (WHYDIFF_BIN).
//
//	whydiff                       open the app window
//	whydiff <command> [args]      the whydiff CLI (run, serve, assemble, …; see internal/cli)
//	whydiff __map-window …        one review map in a window of its own (started by the app)
//	whydiff __pdf-print …         print a review to PDF in a hidden system WebView (started by
//	                              the app's PDF export; see internal/desktop/pdf)
package main

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/smagew/whydiff/internal/desktop/pdf"
)

// The renderer (src/renderer, bundled by `vite build -c vite.wails.config.mjs`).
//
//go:embed all:frontend-dist
var frontendFS embed.FS

//go:embed build/appicon.png
var appIcon []byte

// version is the app's release version, stamped at build time with
// -ldflags "-X main.version=X.Y.Z". "dev" marks a development build: no update checks.
var version = "dev"

func isPackaged() bool { return version != "dev" }

// mapWindowCmd starts the process that shows one analysis (see mapwindow.go). Wails v2 has one
// window per process, so every map window is a process of its own, as in the whatnow app.
const mapWindowCmd = "__map-window"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && !appFlag(args[0]) {
		if args[0] == mapWindowCmd {
			os.Exit(runMapWindow(args[1:]))
		}
		if args[0] == pdf.HelperCmd {
			os.Exit(pdf.RunHelper(args[1:])) // on the main thread: the WebView needs it
		}
		os.Exit(runCLI(args))
	}
	os.Exit(runMainWindow())
}

// appFlag says whether an argument is one the OS hands a GUI launch (macOS once passed
// -psn_<n> to apps opened from Finder) rather than a CLI command.
func appFlag(a string) bool { return a == "" || strings.HasPrefix(a, "-psn_") }

// renderer is the bundled renderer, served by the Wails asset server.
func renderer() fs.FS {
	sub, err := fs.Sub(frontendFS, "frontend-dist/dist")
	if err != nil {
		return frontendFS
	}
	return sub
}

// dataDir is where the app keeps its state (projects, settings, analyses, clones): the same
// place the Electron app used (<user config>/whydiff), so an existing install carries over.
// WHYDIFF_APP_DATA overrides it (tests, a second profile).
func dataDir() string {
	if d := os.Getenv("WHYDIFF_APP_DATA"); d != "" {
		return d
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "whydiff")
}

// cacheDir holds what can be rebuilt: the extracted plugin. WHYDIFF_APP_CACHE overrides it.
func cacheDir() string {
	if d := os.Getenv("WHYDIFF_APP_CACHE"); d != "" {
		return d
	}
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "whydiff")
}

// selfExe is this executable, the whydiff CLI every child process runs.
func selfExe() string {
	exe, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		return r
	}
	return exe
}
