# Gotchas

Surprises that cost real time on this repo. Add one whenever something bites you —
future agents (and you) read this before touching the area.

## Viewer (`templates/viewer.html`)

- **`hidden` loses to a CSS `display`.** An element styled `display: flex` stays visible
  with the `hidden` attribute set. Give it a `[hidden] { display: none; }` rule (see
  `.verdict[hidden]`). The verdict row shipped visible-when-empty until a test caught it.
- **Measure only what is on screen.** A clamped note in a hidden pane measures 0, so a
  "does it clip?" check at render time never fires. Re-run it when the tab is shown
  (`revealNoteToggles` in `setTab('files')`).
- **Sticky things stick at `--stick`, below the title bar.** The title bar is pinned to
  the top, so anything `position: sticky` in the reading column must use `top:
  var(--stick)`, not a few px, or it slides under the bar. A sticky panel as tall as the
  window also rides up with the end of its column on a short page: cap its height to
  leave room for what sits below the column (see `.askpanel, .inspector`).
- **Two sticky lines: `--bar-top` and `--stick`.** A section's own menu (`.dg-tabs`,
  `.files-modebar`) pins at `--bar-top` (under the title bar, and under the side-bar row
  on a narrow window — its height is measured into `--sb-row`). What sticks inside such
  a section uses that section's `--stick` (`#pane-files` sets it below its menu). A
  sticky box as tall as the window must also be capped by the room left at the very end
  of the page (`fitFilesNav` measures what sits below the column), or it rides up under
  the menus there.
- **Two palettes.** `graphite` (dark, default) and `slate` (light, also the print
  palette). `bond` was retired: `RETIRED_PALETTE` maps a saved one to `slate`. Tests that
  need a light palette switch to `slate`.
- **Section tabs live in the side bar.** `#tabs` is inside `#sidebar`; the Help button is
  in the same list but is not a `.tab` (tests count tabs). Select a section with
  `#tabs .tab[data-pane=…]`. The intent block (`.sub`) is hidden on screen (it is the
  title's hover text) but still carries the prose measure the design test reads.
- **A translation is a catalog over the map, never a rewrite.** `translatableStrings`
  (templates/viewer-logic.mjs) is the one list of reader-facing text; a new prose field in
  the schema must be added to its `TEXT_PATHS` or it stays untranslated. Diagrams are baked
  per language by `whydiff assemble` into `<template data-dg-lang>`, swapped in at startup before
  anything reads the cards. Node anchors key by the ORIGINAL label (`labelOrigin`), or notes
  vanish when the language changes. An ER relation label is bare in the source: once
  translated into several words it must be quoted, or the diagram falls back.
- **Diagrams on other tabs are `.dg-off`, never `display:none`.** Mermaid must measure a
  diagram to render, fit or re-render it on a palette switch, so an inactive diagram is
  taken out of flow with `visibility:hidden` and height 0. Anything that leads into a
  diagram must call `showDiagram`/`revealDiagramOf` first. Print and the app's PDF export
  (`body.dg-print`, set by `preparePrint`) show every diagram again. In tests, open the
  diagram's tab (`#dgTabs .dg-tab[data-dgkey=…]`) before interacting, and select a
  diagram's SVG with `pre.mermaid > svg`: legend samples are SVGs too.
- **The reading column may not carry a fill, legends included.** `tests/design.mjs`
  fails any filled element in `.main-panel` outside an SVG. Draw a legend sample as a
  small SVG (`swatchSVG`), the way the diagram draws the mark. Storyboard cards are
  outlined (status = `.sb-rail` edge), so design checks of diff fills sample only
  `.diagram:not(.storyboard)`.

- **The design gate covers the desktop shell too.** `tests/design.mjs` checks
  `app/src/renderer/styles.css` with the same rules it applies to the viewer (radius ≤ 5px,
  font ≥ 13px, weights 400/500, colour literals only above the `* { box-sizing… }` marker,
  shadows only on the named overlays, a `prefers-reduced-motion` block). Both appearances
  live in that one token block — the app sets the window appearance (see Desktop app), which drives
  the renderer's `prefers-color-scheme`, so the Light/Dark/System switch needs no class plumbing, and a
  colour hard-coded outside the block silently breaks one of the two themes.
- **Design test is a hard gate.** `tests/design.mjs` fails the build on: any
  single `border-radius` > 5px, any `font-size` < 13px, `text-transform: uppercase`,
  a hex colour outside the `:root`/`[data-p]` token block, a shadow on a
  non-overlay, or a second level of box nesting in the reading column. Style new UI
  within these from the start — the big-map work tripped all three of the first
  ones at once.
- **Palette order matters.** Palettes are token blocks selected by `[data-p=…]`,
  and `:root` always matches `<html>` whatever `data-p` says. The default palette
  must be defined FIRST (on `:root, [data-p="…"]`); the others come AFTER it so
  their attribute selector wins by source order. Put a palette on `:root` in the
  middle and it silently overrides the ones above it.
- **Diagrams bake the palette at render.** Mermaid diagrams are compiled with the
  palette's tokens once; switching palette re-renders them (`applyPalette` →
  `runDiagrams`). Since Diagrams is the default tab, they render eagerly at load —
  so a palette switch that sets `data-p` directly (not via `applyPalette`/the
  swatch) will NOT re-render. Tests must switch palette the way the UI does.
- **TDZ across the one big script.** The viewer is a single top-to-bottom script.
  A `const`/arrow function called from code ABOVE its definition throws
  "Cannot access before initialization". If something early (e.g. the story
  render, showOverview at init) calls a helper, that helper must be a hoisted
  `function` declaration — see `canGenerate`, `lazyPane`.
- **Edges are placed from live rects.** Code-map connectors are positioned from
  node `getBoundingClientRect()`. Anything that reflows the layout — collapsing or
  resizing the aside, folding a group, changing column width — must call
  `drawEdges()` (rAF) or the lines point at where nodes used to be.
- **Default tab, not last tab.** A normal load opens on the default tab; it does
  NOT restore the last tab visited. Only a one-shot `flashTab` (set by `generate()`
  before its reload) survives, so Generate returns you to its tab. Don't
  reintroduce last-tab persistence.
- **The Files navigator's height is fitted by JS.** `.files-nav-body` is sticky, but where
  it starts on screen moves (below the header until the page scrolls), so `fitFilesNav()`
  re-fits its `max-height` on scroll, resize, tab and mode switch. Revealing a row must
  happen AFTER the fit (same rAF), or the row lands outside the re-sized box. Scroll a row
  into the navigator with `revealInNav`, never `scrollIntoView`, which scrolls the page too.
- **File status comes from git, read with `-z`.** `collectManifest` returns
  `[path, add, del, isNew, status, from?]`. Plain `--numstat` prints a rename as
  `src/{a => b}.ts`, which used to land in the map as a path.
- **Look at a screenshot baseline before you commit it.** `tests/visual` compares every tab
  against committed PNGs, which locks in whatever they show, bugs included. The first baselines
  showed both reference diagrams clipped on screen, a bug no behaviour test had caught. After
  `make screenshots-update`, open every changed PNG. A full-page capture stamps
  `position: fixed` elements mid-image, and the footer version changes per release. Both are
  neutralised in `tests/visual/capture.css`; add anything similar there, not to the viewer.

## PDF export (`docs/pdf-export.md` is the spec — read it first)

- **The PDF pipeline has a written contract.** `docs/pdf-export.md` holds the acceptance
  checklist, the locator-glyph mechanism, and every invariant tied to the test that
  enforces it. Change the pipeline only with that file open, and update it in the same PR.
- **No print engine makes comment annotations.** A WebView's print-to-PDF preserves at most
  *link* annotations (WebKitGTK not even those). Real PDF comments are produced after printing:
  a painted-but-invisible locator glyph → pdfjs readback of its real position → pdfcpu `/Text`.
  Do not try to compute PDF coordinates from the DOM — paginated layout (forced page breaks,
  diagram fit-scaling) is not exposed to JS.
- **The desktop app prints with the system WebView, in a helper process** (`<app> __pdf-print`,
  `internal/desktop/pdf`): Wails v2 never exposes its WebView and its print only opens the
  dialog. The helper owns a hidden WKWebView / WebView2 / WebKitGTK view on its MAIN thread
  (the package's `init` locks it; `RunHelper` must be the first thing main does). Tests re-exec
  the test binary as the helper (`TestMain`, `WHYDIFF_PDF_HELPER_TEST=1`).
- **WebKit on macOS stops timers and rAF in a window that is not on screen.** Never ordered in,
  moved off every display, or COVERED by other windows: mermaid never draws and
  `__whydiffPreparePrint` never resolves (each reproduced; `inactiveSchedulingPolicy = .none`
  alone does not help). The print window is alpha 0, ignores the mouse, and sits at
  `NSPopUpMenuWindowLevel` on every Space so nothing covers it. `TestExportOccluded` covers it
  with an opaque window; keep that test green.
- **AppKit: `-[NSPrintOperation runOperation]` made a runaway PDF (1.1 GB and growing).** Use
  `runOperationModalForWindow:` with the panels off, `NSPrintSaveJob` and `NSPrintJobSavingURL`,
  and set `op.view.frame` to the web view's bounds. The helper's watchdog caps size and time.
- **WebKitGTK prints through Skia's PDF backend**: whole fonts embedded once per use (3.3 MB for
  4 pages — `Compact` folds them) and every link dropped (`AddLinks` restores them from link
  locators). Its "Print to File" printer is found by its TRANSLATED name — look it up with
  `g_dgettext("gtk30", "Print to File")`, never the English literal.
- **A locator glyph past the page edge is dropped by the print.** A full-size link token after a
  link at the right edge lost its last letters and was never found; link glyphs are 4px.
- **Read the tokens back with pdfjs IN the WebView that printed, not with a Go PDF library.**
  Print engines embed subset CID fonts; `github.com/ledongthuc/pdf` returned glyph ids instead
  of text and found 0 of 4 locators (a prototype with plain Helvetica had passed, which is why
  it looked fine). The helper loads the embedded pdfjs build (`make pdfjs`) into its WebView
  after printing.
- **The locator glyph must be PAINTED, and styled inline only.** `display:none`/`opacity:0`/
  `font-size:0` drop it from the PDF text stream, so readback can't find it — hide it by
  paper colour instead. And style it via `element.style`, never a stylesheet rule, or the
  design gate (`tests/design.mjs`: font ≥ 13px, hex only in the token block) fails.
- **The locator token must be LETTERS ONLY — no digits.** In some print fonts (the diagram
  caption font, under Electron's `printToPDF`) the digit glyphs lost their ToUnicode mapping
  and read back as NUL, so `WDX000WDX` became `WDX\0\0\0WDX` and was never found → zero
  comments, notes silently dropped. It reproduced only on the packaged engine, never on
  Playwright `page.pdf()`; `tests/print-pdf.mjs` asserts the token matches `^WDX[A-Za-z]+WDX$`.
  Debug a print engine by printing from it directly and reading the token back, not by
  reasoning from the DOM.
- **`beforeprint` fires during printing and re-runs the note build.** Under the desktop
  comment path the body carries `.wdx-comments` and the handler skips the rebuild — otherwise
  it re-adds inline footnotes and fights the comment placement. Do not remove that guard.
- **The e2e is a Go test, on every OS.** `go test ./internal/desktop/pdf` prints the fixture
  through this OS's WebView, places the comments and asserts every item of the old
  `tests/pdf-comments.mjs`, the links, the page count and size. On Linux it needs a display
  (`xvfb-run -a`). CI runs it on Linux, Windows and macOS with `WHYDIFF_PDF_E2E_REQUIRED=1`, so a
  missing bundle fails instead of skipping. The cheaper `tests/print-pdf.mjs` never prints.
- **Run the PDF e2e on its own**, after the rest (`make go-test`, CI): the helper has a time
  budget, and a machine busy building every other package should not eat it.
- **Diagram comments pin to their node or region** — the glyph is SVG `<text>` injected into the
  diagram, so it scales with it; only an anchor that can't be resolved falls back to the caption.

## Desktop app (`app/`, Wails v2)

- **Asking the login shell for PATH is slow — never on the critical path.** `$SHELL -lic`
  costs whatever the user's rc files cost (~0.8s here, seconds on a heavy zshrc). The window
  opens on `QuickPath()` (inherited PATH ∪ the usual bin dirs) and `StartPathResolve()`
  resolves the real one in the background; anything that spawns `claude`/`git` — analyze,
  clone, the preflight — must `Wait()` for it first, or it reports a false "not found".
- **Wails v2 has one window per process.** Each map window is its own process
  (`<app> __map-window --analysis <id>`) that runs `whydiff serve` and proxies it through the
  Wails asset server, so the page keeps the app's origin and the bindings work. Its bridge
  script defines `window.whydiff.exportPdf` before the viewer runs — that, not the user agent,
  is how the viewer knows it is in the app (`IN_APP`).
- **Wails v2's theme calls do nothing on macOS.** The Light/Dark/System switch sets the
  NSApp/window appearance through cgo (`app/theme_darwin.go`), the equivalent of Electron's
  `themeSource`. Playwright's `colorScheme` emulation proves the CSS, not this wiring: check
  it in the real app (`make app-selftest` builds a scripted driver that snapshots the real
  WKWebView; it is excluded from release builds).
- **`screencapture` fails from a terminal without screen-recording permission** ("could not
  create image from display"). Use the self-test build's in-app snapshots instead.
- **The app executable is the whydiff CLI.** Started with a command it dispatches
  `internal/cli`; an analysis it starts sets `WHYDIFF_BIN=<itself>` so the plugin's launcher
  runs the app, and the plugin files are embedded and extracted to a version-keyed cache.
- **A stretched link cannot wrap another control.** The project row opens the project AND has
  a Remove button. A `<button>` row wrapping a `<span onClick>` looked fine and was
  unreachable by keyboard; a button inside a button is invalid. The row is a plain element,
  the name is a button with a stretched `::after`, and Remove is a sibling button with
  `z-index` above it.

## Generator (`internal/`, `cmd/whydiff`, `agents/`, `skills/`)

- **Golden files are the contract, and they embed the templates.** Every command's tests
  compare against committed goldens (captured from the Node scripts before their removal;
  JSON.parse errors keep V8's wording, outputs keep JSON.stringify's key order and escaping —
  use `internal/ojson`, never bare `encoding/json`, for anything written). The assemble, serve,
  translate and jsl goldens contain `templates/viewer.html`, `viewer-logic.mjs`,
  `storyboard-icons.json` and `agents/*.md`, so after editing any of them run
  `WHYDIFF_UPDATE_GOLDEN=1 go test ./...` and read the golden diff before committing.
- **JS semantics hide in ported code.** String length and slicing are UTF-16 code units, `trim`
  and regex `\s` use JS's whitespace set (`internal/jsstr`), `localeCompare` follows the
  process locale (x/text collation; a few locales differ from ICU and are pinned as known
  differences), and integer-like object keys sort first. Port a JS expression only with these
  in mind, and pin it with a golden.
- **The Write tool turns `\uXXXX` inside Go backtick strings into the raw character.** Write
  such literals as rune numbers (`0x2028`) or double-quoted escapes, and grep for the raw
  character after writing.
- **`make bundles` before building the binary.** The binary embeds mermaid and highlight.js
  from `bundles/` (copied from node_modules, not committed). Without them it still builds and
  every diagram renders as source text. `tests/whydiff-bin.mjs` copies the bundles itself.
- **Byte-compared fixtures keep their line endings.** `core.autocrlf=input` stripped the CRs
  from the CRLF fixture on commit — a fresh clone would have failed its case.
  `.gitattributes` marks `internal/*/testdata/**` as `-text`.
- **The approve hook runs on EVERY tool call in every session with the plugin**, not only
  during /whydiff. It auto-approved writes into source and running programs until the Go
  port (`git -c diff.external=…`, `echo x>/src/f`, `sed -E -i`). It now lexes like bash (every
  unquoted `>`/`<` is an operator; newlines, escapes and comments as bash reads them), checks
  write targets after cleaning the path, and allows only known-safe flags per tool. Add a
  command to it only with a failing "must not allow" row first (`internal/approve/security_test.go`)
  and the pipeline regression table still green.
- **Claude Code names the subagent tool `Agent`** (2.1.x; it was `Task`). The hook matcher,
  the approve decision and run's stage detection accept both — keep it that way.
- **`.whydiff/` outlives a run.** A map from yesterday sits there until it is overwritten, so
  "the file exists" proves nothing about this run. `whydiff run` checks the diff is non-empty
  before starting Claude and refuses a map whose mtime did not move. A clean working tree on
  a committed branch once failed with 26 "not in the diff" errors from exactly this.
- **`whydiff serve` assembles once at startup.** It builds the served HTML from the template
  embedded in the binary when it boots (and on a generate). Editing `templates/viewer.html`
  shows nothing until you rebuild the binary (`make go-build`) and restart the server.
- **The schema is enforced, not just documented.** The schema checker in `internal/core`
  holds every map to `schema/review-map.schema.json` (required fields, types, enums) inside
  `ValidateStructure`, so `merge` and `validate` refuse a drifted map. Before it, only
  cross-references were checked: a map whose groups had only `{ id, files }` passed as
  "valid" and the viewer printed "undefined" as every group heading; object-form
  `ops.migrations` printed "[object Object]". `assemble` only warns, so an old saved map still
  opens; the viewer's `normalizeMap` makes it render. A new schema keyword must be
  implemented in the checker (its test fails otherwise).
- **`GROUPS:` means `narrative.groups` is mandatory.** A classifier given `GROUPS:` emits
  `{ id, files }` only, by design; the group's name/role/why then exist nowhere but in
  the orchestrator's `narrative.json`. `merge` refuses the map and says so.
- **`generated` must match content.** The viewer treats a section as present iff
  it's in `map.generated`. `merge` ties `story`→`generated` to the story array
  being non-empty; keep any new lazy section's presence and its `generated` entry
  in step, or the viewer shows a Generate button over real content (or vice-versa).
- **A lazy section = one file + one Sections entry.** To add a Generate-able pass:
  an `agents/<name>.md` that prints the section's keys, plus an entry in `Sections` in
  `internal/serve/generate.go` (`{ agent, keys }`). The generic path folds `keys` into the
  map and marks `generated`. The classifier is core; don't put lazy output there.
- **Private polygon is unnamed.** The real test-bed repo (hydron) is private:
  never name it in shipped files, examples, or fixtures. `PLAN.md` calls it "the
  private test-bed project". Leak-scan runs in `make bump`'s release path.

## Process

- **Version-keyed plugin cache.** Installed users get an update only when
  `plugin.json`'s version changes. Merging code to main without a bump reaches
  nobody (this actually happened — 0.10.2 code shipped invisibly). `make bump` +
  the `version-guard` prevent it. The binary is keyed by the same version: the launcher
  downloads `v<version>`'s release assets, so a plugin release without its binaries cannot
  run — `release.yml` builds them before it creates the release.
- **`gh` is the wrong account here.** `gh` is signed in as the work account
  (alishervertex); whydiff is smagew's. `git push` uses the smagew SSH key
  (correct), but `gh pr create` / release / repo-settings via `gh` would act as the
  wrong identity. Push the branch; open PRs and toggle repo settings as smagew.
- **The project instructions live in `.claude/CLAUDE.md`, not the repo root.** The repo root is
  the plugin, and `claude plugin validate --strict` (part of `make check`) warns about a root
  CLAUDE.md, which plugins do not ship as context. Claude Code loads `.claude/CLAUDE.md` exactly
  like a root one (checked: the same heading reaches a session either way). Don't move it back.
- **Headless `claude -p` hangs under whatnow's `--watch` hook.** On a machine with whatnow's
  hooks installed, the SessionStart/Stop `whatnow hook --watch` (asyncRewake) keeps a `-p` session
  from finishing, so `whydiff run`, the app's analyze and `make eval` time out (900 s) without
  writing anything — on any branch. To run them there, give claude a settings set without that
  hook (`--setting-sources project,local --settings <copy without --watch>`, via `--claude-cmd`).
- **Playwright needs Node 20+.** The default `node` on this machine is 17; run `npm test`
  with a newer one (`PATH=~/.nvm/versions/node/v22.11.0/bin:$PATH`).
