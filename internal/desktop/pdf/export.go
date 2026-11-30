package pdf

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// pdfjs-dist's browser build (pdf.min.mjs + pdf.worker.min.mjs), copied in from app/node_modules
// by `make pdfjs` and not committed. Without it the app still builds and still prints; the notes
// then cannot become comments and the export says so.
//
//go:embed pdfjs
var pdfjsFS embed.FS

// HasPdfjs says whether this binary carries the pdfjs bundle Locate needs.
func HasPdfjs() bool {
	_, err := fs.Stat(pdfjsFS, "pdfjs/pdf.min.mjs")
	_, err2 := fs.Stat(pdfjsFS, "pdfjs/pdf.worker.min.mjs")
	return err == nil && err2 == nil
}

// Scope is what to print: one tab (the viewer's PDF button sends its tab), or every tab.
type Scope struct {
	Tab string `json:"tab"`
	All bool   `json:"all"`
}

// Report is what happened to the notes: how many were expected to become comments, how many
// did, how many anchors were found of how many, and why not, when not.
type Report struct {
	Expected int
	Added    int
	Located  int
	Total    int
	Warns    []string
	Err      string
}

// Incomplete says whether notes were expected but not all of them became comments — the case
// the user must be told about instead of quietly getting a comment-less PDF.
func (r Report) Incomplete() bool { return r.Expected > 0 && (r.Err != "" || r.Added < r.Expected) }

// HelperCmd is the first argument that makes a whydiff executable the print helper: the desktop
// app's main dispatches it to RunHelper before anything else (app/main.go), and this package's
// tests re-execute their own binary the same way (TestMain).
//
// Printing runs in a process of its own because the system WebView must be driven from the
// process's main thread with the platform's run loop, and a Wails window process already owns
// both (Wails v2 also never exposes its WebView). The helper owns a hidden WebView of the same
// system engine — WKWebView on macOS, WebView2 on Windows, WebKitGTK on Linux — prints the page
// into a file with no dialog, and reads the note locators back out of that file with pdfjs in
// the same WebView. The caller then adds the comments with pdfcpu (Annotate).
const HelperCmd = "__pdf-print"

// Helper is how to start the print helper: an executable whose main hands HelperCmd's
// arguments to RunHelper on its main thread.
type Helper struct {
	Path string   // the executable
	Args []string // what goes before the helper's own flags, normally {HelperCmd}
	Env  []string // added to the environment
}

// helperResult is what the helper writes next to the printed PDF.
type helperResult struct {
	Manifest  []Place        `json:"manifest"`
	Links     []LinkPlace    `json:"links,omitempty"`
	Positions map[string]Pos `json:"positions"`
	LocateErr string         `json:"locateError,omitempty"`
}

const (
	printedName = "print.pdf"
	resultName  = "result.json"
)

// run starts the helper with flags and waits for it. A failure carries the helper's own
// explanation (the last line it wrote to stderr), not only an exit status.
func (h Helper) run(ctx context.Context, flags ...string) error {
	if h.Path == "" {
		return errors.New("no print helper configured")
	}
	cmd := exec.CommandContext(ctx, h.Path, append(append([]string{}, h.Args...), flags...)...)
	cmd.Env = append(os.Environ(), h.Env...)
	var stderr tailBuffer
	cmd.Stderr = &stderr
	cmd.Stdout = &stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("the print helper did not finish in time: %w", ctx.Err())
	}
	if msg := stderr.lastLine(); msg != "" {
		return errors.New(msg)
	}
	return fmt.Errorf("the print helper failed: %w", err)
}

// tailBuffer keeps the last few KB a child wrote.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 8192 {
		t.b = t.b[len(t.b)-8192:]
	}
	return len(p), nil
}

// lastLine is the helper's last "whydiff-pdf: …" line — its error — or else its last line.
func (t *tailBuffer) lastLine() string {
	lines := strings.Split(strings.TrimSpace(string(t.b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if s, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), helperPrefix); ok {
			return s
		}
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

// Export prints the map served at pageURL to PDF in the system WebView and turns its notes into
// comments. The print options are fixed for stable geometry (docs/pdf-export.md): A4 portrait,
// backgrounds on, 0.4in margins, no header or footer.
//
// It fails only when there is no PDF at all. When the comment step fails it returns the printed
// PDF anyway — the clean layout with questions as links — and puts the reason in the report:
// a note that cannot become a comment is otherwise dropped silently (the comment path prints no
// footnotes).
func Export(parent context.Context, h Helper, pageURL string, scope Scope, now time.Time) ([]byte, Report, error) {
	var rep Report
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "whydiff-pdf-")
	if err != nil {
		return nil, rep, err
	}
	defer os.RemoveAll(dir)

	flags := []string{"--url", pageURL, "--dir", dir}
	if scope.Tab != "" {
		flags = append(flags, "--tab", scope.Tab)
	}
	if scope.All {
		flags = append(flags, "--all")
	}
	if err := h.run(ctx, flags...); err != nil {
		return nil, rep, fmt.Errorf("print to PDF: %w", err)
	}
	printed, err := os.ReadFile(filepath.Join(dir, printedName))
	if err != nil || len(printed) == 0 {
		return nil, rep, errors.New("print to PDF: the system WebView produced no PDF")
	}
	if small, _, err := Compact(printed); err == nil {
		printed = small // a PDF pdfcpu cannot read is kept as printed; Annotate will say so
	}
	var res helperResult
	if raw, err := os.ReadFile(filepath.Join(dir, resultName)); err == nil {
		_ = json.Unmarshal(raw, &res)
	}
	for _, m := range res.Manifest {
		rep.Expected += len(m.Notes)
	}
	printed = restoreLinks(printed, res)
	if len(res.Manifest) == 0 {
		return printed, rep, nil
	}
	if res.LocateErr != "" {
		rep.Err = res.LocateErr
		return printed, rep, nil
	}
	out, ares, err := Annotate(printed, res.Manifest, res.Positions, now, func(w string) { rep.Warns = append(rep.Warns, w) })
	rep.Added, rep.Located, rep.Total = ares.Added, ares.Located, ares.Total
	if err != nil {
		rep.Err = err.Error()
		return printed, rep, nil
	}
	return out, rep, nil
}

// Locate reads each token's rendered position back out of pdfBytes with pdfjs, running in the
// helper's system WebView. Tokens that are not in the PDF are simply absent from the result.
func Locate(parent context.Context, h Helper, pdfBytes []byte, tokens []string) (map[string]Pos, error) {
	if !HasPdfjs() {
		return nil, errNoPdfjs
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "whydiff-pdf-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in.pdf")
	if err := os.WriteFile(in, pdfBytes, 0o600); err != nil {
		return nil, err
	}
	if tokens == nil {
		tokens = []string{}
	}
	tj, _ := json.Marshal(tokens)
	if err := h.run(ctx, "--locate", in, "--tokens", string(tj), "--dir", dir); err != nil {
		return nil, fmt.Errorf("locate tokens: %w", err)
	}
	var res helperResult
	raw, err := os.ReadFile(filepath.Join(dir, resultName))
	if err == nil {
		err = json.Unmarshal(raw, &res)
	}
	if err != nil {
		return nil, fmt.Errorf("locate tokens: %w", err)
	}
	if res.LocateErr != "" {
		return nil, errors.New(res.LocateErr)
	}
	if res.Positions == nil {
		res.Positions = map[string]Pos{}
	}
	return res.Positions, nil
}

// restoreLinks adds the print's in-document links back when the engine dropped every one of
// them (WebKitGTK); an engine that keeps links (Chromium, macOS WebKit) is left alone, so no
// link is doubled. A PDF that cannot be read or changed is returned as it was.
func restoreLinks(printed []byte, res helperResult) []byte {
	if len(res.Links) == 0 || res.LocateErr != "" {
		return printed
	}
	if kept, err := ReadLinks(printed); err != nil || len(kept) > 0 {
		return printed
	}
	if out, _, err := AddLinks(printed, res.Links, res.Positions); err == nil {
		return out
	}
	return printed
}

var errNoPdfjs = errors.New("this build carries no pdfjs bundle (run `make pdfjs` before building)")

// helperPrefix starts the line a failing helper writes last: the reason the caller shows.
const helperPrefix = "whydiff-pdf: "

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
