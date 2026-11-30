# whydiff desktop (app/)

The desktop host for whydiff — pick a project (a local folder or a GitHub URL), browse its
commits and pull requests, run a review map and read it, all in one window on
macOS/Linux/Windows. Wails v2 (Go) with the React renderer in `src/renderer`. The executable is
also the `whydiff` CLI. Architecture and history: [`../docs/desktop-app.md`](../docs/desktop-app.md).

## Develop

From the repository root:

```bash
(cd app && npm ci)                                   # the renderer (Vite + React) and pdfjs
go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1
make app-dev     # run the app with a live-reloading renderer
make app         # build app/build/bin (macOS: whydiff.app)
make app-test    # the Go tests of the app and internal/desktop, incl. the PDF e2e (system WebView)
```

`make app` first runs `make bundles` (mermaid, highlight.js) and `make pdfjs` (the pdfjs build
the PDF export runs in the system WebView); both copy from `node_modules` and are not committed.

## Layout

```
*.go                    the Wails main: windows, bindings (App, MapApp), dialogs, appearance
src/renderer/           the React UI; bridge.js maps window.api onto the Wails bindings
../internal/desktop/    store, settings (token in the OS keychain), git, GitHub, updates,
                        window state, PATH, the embedded plugin; pdf/ is the PDF export
test/renderer.test.mjs  the renderer's pure logic (runs in the root npm test)
```

The projects store is a plain JSON file in the app's data directory (the same file the
Electron build wrote, so projects carry over).
