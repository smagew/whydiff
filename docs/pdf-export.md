# PDF export — the spec

How a whydiff review turns into a PDF, and the invariants that must not silently regress.
This is the contract: change the PDF pipeline only with this file (and its tests) in front of
you, and update both together. Every acceptance item below names the test that enforces it —
if an item has no test, it is not "fixed", it is a hope.

## One mechanism, and why the button behaves by context

Real PDF export = **print the viewer to PDF bytes in a WebView we control, then annotate those
bytes with pdfcpu**. The annotate step needs the raw bytes; `window.print()` never hands them
over, so it is NOT our mechanism — it is dropped. Only the **desktop app** controls a WebView
that can print to a file: it prints with the **operating system's own WebView** — WKWebView on
macOS, WebView2 on Windows, WebKitGTK on Linux — so no browser has to be installed. Wails v2
never exposes its window's WebView and can only open the print dialog, so the app starts a
helper process of its own executable (`<app> __pdf-print …`, `internal/desktop/pdf`) that owns
a hidden WebView of the same engine. Hence the single pipeline lives in the app, and the
viewer's PDF button behaves by where it runs:

- **In the desktop app** (`IN_APP`: the map window's bridge defines `window.whydiff.exportPdf`
  before the viewer runs): the content button calls `window.whydiff.exportPdf()` →
  `MapApp.ExportPdf` → `pdf.Export` (the helper prints in the system WebView → pdfjs in that
  WebView locates the notes → `Annotate`). Notes become real PDF **comment annotations**;
  questions become **in-document links**. This is the real deliverable. If printing fails, the
  app shows an error that says why (no PDF is written).
- **In the browser / served map / a standalone file**: no controlled print engine, so the button
  does **not** print. It stays visible, carries an "app only" tooltip, and on click shows a
  popover with an OS-detected **download link** to the desktop app (`appDownloadUrl()`; the
  footer carries the same link). `serve` and the CLI do not print: a served page has no
  controlled print engine, and the CLI stays free of GUI toolkits.
  - **The download link targets the app, not the plugin.** The desktop app has its own version
    (`app-v*` tags), separate from the plugin (`v*`), so GitHub's repo-wide `/releases/latest`
    is the WRONG target — it is usually a plugin release with no installer. `desktop.yml`
    publishes a moving **`app-latest`** release holding the current installers under stable
    version-less names (`whydiff-<os>-<arch>.<ext>`, set by the package step of `desktop.yml`), so
    `appDownloadUrl()` links to `/releases/download/app-latest/…` and always resolves. Unknown
    OS (and "All versions") → the releases list. These three — the artifact names, the
    `app-latest` publish step, and `appDownloadUrl()` — must stay in sync.
- **A standalone HTML opened as a file, if the user hits Cmd-P themselves**: the browser's own
  print runs (we can't stop it). `beforeprint` still lays notes out as **footnotes at their
  place** and questions as in-document links, so that raw print is not ugly — but this is a
  by-necessity last resort, not an export path we offer.

## Acceptance checklist (`Done =`)

| # | Outcome | Enforced by |
|---|---------|-------------|
| 1 | No wasted header page — content starts on page 1 (title/intent/stats hidden in print). | `tests/print-pdf.mjs` (`#title`, `.kicker` hidden in print media) |
| 2 | Each diagram starts on its own page, whole, scaled to fit that page (never split, never clipped past its SVG). | `tests/print-pdf.mjs` (no `.node` hangs past the SVG edge after `beforeprint`) |
| 3 | **Notes → real PDF `/Text` comment annotations** (marker on the page, listed in the reader's Comments panel), each on the page where its fragment printed. | `internal/desktop/pdf` `TestAnnotate` (injection) + `TestLocateCoordinateInvariant` (coordinate, pdfjs in the system WebView) · `TestExportE2E` (real print on this OS's engine, one comment per diagram page, `located == total`; also: 4 A4 pages, every page prints text, < 2 MB) |
| 4 | **A note's comment lands at its EXACT anchor** — a text/code selection at the highlight, a diagram node at the node, a diagram region at the framed area — never at the caption or top of the diagram. | `TestExportE2E` (comments on different anchors land at different, anchor-tracking positions) |
| 4a | **The framed region is drawn into the PDF** (an outline at the region), and **text/code highlights print** as they show in the report — everything highlighted in the report is visible in the PDF. | `TestExportE2E` (region `<rect>` injected; `.askquote` highlight prints) |
| 5 | **Questions → an in-document link** at the place + a **"Questions"** appendix (question + answer), linked both ways — in the PDF, on every engine. | `tests/print-pdf.mjs` (link targets + back-links resolve; link locators painted, letters-only, no layout shift; appendix titled "Questions") · `TestExportE2E` (a PDF link from the question's page to the appendix and back) · `TestRestoreLinks` |
| 6 | There is **no combined "Notes & questions"** heading anywhere. | `tests/print-pdf.mjs` |
| 7 | The PDF button appears only where there is content (hidden on an un-generated tab). | `tests/print-pdf.mjs` (`.content-tools` hidden on the lazy tab) |
| 8 | Browser fallback: notes print as footnotes at their place; the comment path suppresses that. | `tests/print-pdf.mjs` (`.pn-inline-note` present in the fallback, absent under `forComments`) |
| 9 | A note whose tab did not print produces no comment, and no stray locator glyph. | `TestAnnotate` (missing token skipped, warned once by name, not fabricated) |
| 10 | **No browser needed.** The PDF is printed by the system WebView of each OS (macOS, Windows, Linux), with nothing visible on screen; the print still works when other windows cover the helper's. If printing fails, the user gets an error that says why and no file is written. | `TestExportE2E` on each OS's engine (CI: Linux under Xvfb, Windows, macOS) · `TestExportOccluded` (macOS: an opaque window over the print window) · `app` `TestPDFExportFailureIsReported`, `TestPDFHelperIsThisExecutable` |

## Mechanism — how a note becomes a comment (do not reinvent this)

No WebView's print-to-PDF can create comment annotations; at most it preserves link annotations
(WebKitGTK not even those). So real comments are produced by **locator-glyph readback**,
entirely in the desktop path:

1. **Viewer** (`templates/viewer.html`): `preparePrint({ forComments: true })` lays the chosen
   scope out for print, then `placeLocators()` drops one invisible-but-painted glyph
   (`WDX<letters>WDX` — letters only, see gotchas — paper-coloured, `font-size:6px`, styled **inline only**) at each note's place
   and returns a manifest `[{ token, anchorKey, notes:[{contents, author, nm}] }]`.
2. **Helper** (`internal/desktop/pdf`, `RunHelper`, a process of the app's own executable):
   loads the served map in a hidden system WebView, runs `__whydiffPreparePrint`, prints to a
   file with no dialog, then loads pdfjs (embedded, `make pdfjs`) into the **same WebView** and
   reads each glyph's **real rendered position** back out of the produced PDF. pdfjs runs in the
   WebView, not in Go: Go PDF text extractors cannot decode the subset CID fonts browsers embed
   (one found 0 of 4 locators).
3. **App** (`pdf.Export`): folds duplicate embedded fonts (`Compact`), restores the in-document
   links if the engine dropped every one (`AddLinks`, from link locators the viewer also places),
   and `Annotate` injects a `/Text` (+`/Popup`) annotation at each note's position with pdfcpu.

### The engines

| OS | WebView | Print to file | Hidden how |
|----|---------|---------------|------------|
| macOS | WKWebView (`engine_darwin.m`) | `NSPrintOperation`, window-modal run with the panels off and a save job (`-runOperation` made a runaway PDF past 1 GB) | a borderless window, alpha 0, ignoring the mouse, above ordinary windows on every Space — WebKit stops timers and animation frames in a window that is off screen or covered (reproduced; `TestExportOccluded`) |
| Windows | WebView2 (`engine_windows.go`, go-webview2) | `ICoreWebView2_7.PrintToPdf` — Chromium's own print, the same pagination | a window that is created but never shown; Chromium's occlusion and background throttling switched off by browser flags |
| Linux | WebKitGTK (`engine_linux.c`) | `webkit_print_operation_print` to GTK's "Print to File" printer (name looked up in GTK's catalog, so any locale) | a `GtkOffscreenWindow` |

A watchdog in the helper deletes the file and fails if the PDF passes 256 MB or the helper runs
past its time budget; the app kills a helper that outlives its own deadline.

Reading the position from the finished PDF is the whole point: it survives forced page breaks
(`break-before: page` per diagram) and diagram fit-scaling with **no** px→point/page math to get
wrong. Do not replace it with DOM-coordinate computation — a WebView's paginated layout is not
exposed to JavaScript, so that approach cannot be made correct (see the architect spec that led
here).

### Invariants the mechanism rests on

- **Coordinate identity**: pdfjs text-item `transform[4],[5]` is the glyph's point in PDF user
  space, **origin bottom-left, no flip** — fed straight into the annotation's `Rect`. Empirically
  pinned by `TestLocateCoordinateInvariant` (draws a token at a known point, asserts readback
  matches). If pdfjs ever changes this, that test fails loudly instead of misplacing comments.
- **The glyph must be painted**: `display:none` / `visibility:hidden` / `opacity:0` /
  `font-size:0` all drop it from the PDF text stream, so readback can't find it. It is hidden by
  colour, not by removal. `tests/print-pdf.mjs` asserts it is painted.
- **Glyph styling stays inline, never a stylesheet rule** — a `font-size:6px` / paper-hex rule in
  the template would trip the design gate (`tests/design.mjs`: font-size ≥ 13px, hex only in the
  token block).
- **`beforeprint` must not fight the comment path**: under `forComments` the body carries
  `.wdx-comments`, and the `beforeprint` handler skips rebuilding notes (it would otherwise
  re-add inline footnotes). Covered indirectly by `TestExportE2E` (no duplicate/dropped
  comments through a real print).
- **A link locator stays inside the page**: link glyphs (`WDLK…`/`WDLT…`) are absolutely
  positioned (no layout shift), painted beneath the text in the colour behind it, and drawn at
  4px — a full-size token after a link at the right edge ran past the page and the print
  dropped its glyphs.
- **Links are restored only when the print has none**, so an engine that keeps them (WebView2,
  WKWebView) never gets a second set (`TestRestoreLinks`).

## Print options (fixed for stable geometry)

A4 portrait, 0.4in margins on every side, scale 1, backgrounds printed, no header or footer —
the same on every engine (WebView2 print settings; `NSPrintInfo` with fit-to-width pagination;
`GtkPageSetup`). Because positions are read back from the produced PDF, these need only be
**fixed and consistent**, not fed into any hand computation — but keep backgrounds on (the light
palette / diagram ink) and never print a page range that could drop a page a glyph lives on.

### Engine differences found (all pages checked)

- **WebKit lays print out a little larger than Chromium**, and the grey card stops short of the
  page bottom; nothing is clipped, every diagram still fits its own page.
- **WebKitGTK (Skia PDF) embeds whole fonts, once per use** — 3.3 MB for 4 pages. `Compact`
  folds byte-identical font programs into one (≈ 600 KB, one copy per font, whatever the page
  count; pixel-identical render). `TestCompact`, and `TestExportE2E` caps the size at 2 MB.
- **WebKitGTK drops every link** of the print; `AddLinks` restores them (above).

## Known limitations (honest, not bugs to hide)

- **How exact placement works (not a limitation — the mechanism).** Diagram locators are SVG
  `<text>` injected INTO the diagram's SVG at the node's centre (screen→user coords via
  `getScreenCTM().inverse()`) or the region's stored user-space rect, so they scale and re-fit
  WITH the diagram; the region's outline is an SVG `<rect>` (`.wdx-region`) drawn there too.
  Text/code locators are an HTML glyph in the highlight. If a diagram node/region can't be
  resolved, the glyph falls back to the caption rather than being lost.
- **Comments are top-level, flat.** A question's reply thread is not modelled as PDF `/IRT`
  reply chains; each note is one `/Text`.
- **Real comments are desktop-only.** A plain browser print has no annotation API; that path
  falls back to footnotes. This is a hard browser constraint, not a gap to close.
- **A restored link's area is approximate**: one line high, from the link's start to its end
  token (a link at the right page edge whose end token is cut gets a short area at its start).
  It covers the link's text; it is not a pixel-exact box.

## When you change the PDF pipeline

1. Update this file's checklist first if the intended behaviour changes.
2. `make check` (viewer + unit contracts), which includes `go test ./internal/desktop/pdf` —
   the real print → annotate e2e on this OS's WebView (needs `make bundles pdfjs`; on Linux a
   display — `xvfb-run`). CI runs it on all three: the `go` job (Linux, Xvfb) and the `pdf` job
   (Windows, macOS) of `validate.yml`, with `WHYDIFF_PDF_E2E_REQUIRED=1` so it can't skip.
   Look at every page of the produced PDF (`WHYDIFF_KEEP_PDF=<file>`, then `pdftoppm`).
3. `templates/viewer.html` and the Go sources are version-watched — a shipped change bumps the
   plugin. `tests/`, `docs/`, `.github/` are not; the desktop app has its own `app-v*` version.
