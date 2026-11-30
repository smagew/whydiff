package assemble

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smagew/whydiff"
	"github.com/smagew/whydiff/internal/core"
	"github.com/smagew/whydiff/internal/golden"
)

// The goldens (testdata/cases/<name>/expected.json and expected.html.gz) were captured from
// scripts/assemble.mjs, run on each case's inputs, before its removal; they are now the Go
// assembler's regression baseline. Every golden page embeds templates/viewer.html,
// viewer-logic.mjs and storyboard-icons.json, so after changing any of them refresh with
// `WHYDIFF_UPDATE_GOLDEN=1 go test ./internal/assemble` (see internal/golden) and review the diff.
//
// Masks, the same in a comparison and in an update:
//   - the mermaid and highlight.js bundles (`<script>\n…\n</script>`) become @@MERMAID_BUNDLE@@
//     and @@HLJS_BUNDLE@@: 3.7 MB of third-party bytes copied verbatim, present or not depending
//     on `make bundles`. The mask replaces the EXACT inlined form, so a bundle inlined with other
//     framing or escaping stays unmasked and fails.
//   - the plugin version, wherever it appears (the footer, a title), becomes @@VERSION@@, so a release bump does not
//     invalidate every golden.
//   - a crash (the case is marked "crash") is matched by its error message only.

type expected struct {
	Status int    `json:"status"`
	Crash  bool   `json:"crash"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	HTML   bool   `json:"html"`
}

func inlined(name string) string {
	b := whydiff.Bundle(name)
	if b == nil {
		return ""
	}
	return "<script>\n" + strings.ReplaceAll(string(b), "</script", `<\/script`) + "\n</script>"
}

func version() string {
	pj, _ := core.ParseJSON(whydiff.PluginJSON)
	return core.ToString(core.Prop(pj, "version"))
}

// mask applies the goldens' masks to the Go output (see the top of this file for why each
// exists). Each is an exact replacement, so a bundle inlined with different framing
// or escaping stays unmasked and the comparison fails.
func mask(html string) string {
	if m := inlined("mermaid.min.js"); m != "" {
		html = strings.ReplaceAll(html, m, "@@MERMAID_BUNDLE@@")
	}
	if h := inlined("highlight.min.js"); h != "" {
		html = strings.ReplaceAll(html, h, "@@HLJS_BUNDLE@@")
	}
	// Every occurrence, not only the footer's: a map's own text can carry the version
	// placeholder (the hostile case puts __WHYDIFF_VERSION__ in meta.project, so the title shows
	// the version too), and a footer-only mask broke that golden on the 0.55.0 bump.
	return strings.ReplaceAll(html, version(), "@@VERSION@@")
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if strings.HasPrefix(rel, "expected.") || rel == "args.json" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func gunzip(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// firstDiff reports where two long strings part, with a little context on each side.
func firstDiff(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	lo := max(0, i-120)
	return "at byte " + core.NumberToString(float64(i)) + "\n  go:     " + quote(a[lo:min(len(a), i+120)]) + "\n  golden: " + quote(b[lo:min(len(b), i+120)])
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// htmlOut is the page a case's command line asks for, as the assembler chooses it: --out, or
// the map's own name with .html; none when the first non-flag argument is missing or empty.
func htmlOut(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "--") {
			if a == "" {
				return ""
			}
			return core.OptOr(args, "--out", DefaultOut(a))
		}
	}
	return ""
}

func TestAssembleGoldens(t *testing.T) {
	cases, err := filepath.Glob(filepath.Join("testdata", "cases", "*"))
	if err != nil || len(cases) == 0 {
		t.Fatalf("no golden cases in testdata/cases: %v", err)
	}
	update := golden.Update(t)
	haveBundles := whydiff.Bundle("mermaid.min.js") != nil && whydiff.Bundle("highlight.min.js") != nil
	if update && !haveBundles {
		t.Fatal("updating the goldens needs both bundles embedded: run `make bundles` first")
	}
	if !haveBundles {
		t.Log("built without bundles (`make bundles`): checking the degraded page and skipping stdout/stderr")
	}
	for _, dir := range cases {
		name := filepath.Base(dir)
		dir, _ := filepath.Abs(dir)
		t.Run(name, func(t *testing.T) {
			var exp expected
			raw, err := os.ReadFile(filepath.Join(dir, "expected.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &exp); err != nil {
				t.Fatal(err)
			}
			var args []string
			raw, _ = os.ReadFile(filepath.Join(dir, "args.json"))
			if err := json.Unmarshal(raw, &args); err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			copyDir(t, dir, work)
			t.Chdir(work)

			var stdout, stderr bytes.Buffer
			code := Run(args, &stdout, &stderr)
			if update {
				updateCase(t, dir, args, exp, code, stdout.String(), stderr.String())
				return
			}
			if code != exp.Status {
				t.Fatalf("exit %d, golden %d (stderr: %s)", code, exp.Status, stderr.String())
			}
			switch {
			case exp.Crash:
				// The run died with an error; its message is the contract.
				if !strings.Contains(stderr.String(), strings.TrimSpace(exp.Stderr)) {
					t.Errorf("stderr %q does not carry the golden message %q", stderr.String(), exp.Stderr)
				}
			case haveBundles:
				if stdout.String() != exp.Stdout {
					t.Errorf("stdout:\n  go:     %q\n  golden: %q", stdout.String(), exp.Stdout)
				}
				if stderr.String() != exp.Stderr {
					t.Errorf("stderr:\n  go:     %q\n  golden: %q", stderr.String(), exp.Stderr)
				}
			}

			if !exp.HTML {
				if entries, _ := filepath.Glob(filepath.Join(work, "*.html")); len(entries) > 0 {
					t.Errorf("the golden has no HTML, go wrote %v", entries)
				}
				return
			}
			b, err := os.ReadFile(htmlOut(args))
			if err != nil {
				t.Fatalf("no HTML written: %v", err)
			}
			want := gunzip(t, filepath.Join(dir, "expected.html.gz"))
			if !haveBundles {
				want = strings.ReplaceAll(strings.ReplaceAll(want, "@@MERMAID_BUNDLE@@", ""), "@@HLJS_BUNDLE@@", "")
			}
			if got := mask(string(b)); got != want {
				t.Errorf("HTML differs from the golden (%d vs %d bytes) %s", len(got), len(want), firstDiff(got, want))
			}
		})
	}
}

// updateCase rewrites one case's expected.json and expected.html.gz from the Go run (the
// working directory is the case's copy). It keeps what still holds: a crash's recorded message
// while Go's stderr carries it, and the gzip bytes while the page they hold is unchanged (two
// compressors write different bytes for the same page).
func updateCase(t *testing.T, dir string, args []string, exp expected, code int, stdout, stderr string) {
	t.Helper()
	got := expected{Status: code, Crash: exp.Crash, Stdout: stdout, Stderr: stderr}
	if exp.Crash && strings.Contains(stderr, strings.TrimSpace(exp.Stderr)) {
		got.Stderr = exp.Stderr
	}
	html := ""
	if out := htmlOut(args); out != "" && !strings.HasSuffix(out, ".json") {
		if fi, err := os.Stat(out); err == nil && fi.Mode().IsRegular() {
			b, _ := os.ReadFile(out)
			html, got.HTML = mask(string(b)), true
		}
	}
	golden.WriteJSON(t, filepath.Join(dir, "expected.json"), got, 1)
	gz := filepath.Join(dir, "expected.html.gz")
	if !got.HTML {
		if err := os.Remove(gz); err == nil {
			t.Logf("golden removed: %s", gz)
		}
		return
	}
	if _, err := os.Stat(gz); err == nil && gunzip(t, gz) == html {
		return
	}
	golden.Write(t, gz, gzipBytes(t, html))
}

// The export rewrite must follow JS multiline ^ (after \n, \r, U+2028, U+2029) and \s+ across
// lines, which RE2's (?m)^ does not.
func TestStripExports(t *testing.T) {
	for in, want := range map[string]string{
		"export const a = 1\nexport function f() {}": "const a = 1\nfunction f() {}",
		"x\rexport  let b":                           "x\rlet b",
		"x\u2028export\tclass C":                     "x\u2028class C",
		"export\n\nexport const c":                   "const c",
		"  export const d":                           "  export const d",
		"exports.e = 1\nexport":                      "exports.e = 1\nexport",
		"a; export const f":                          "a; export const f",
	} {
		if got := StripExports(in); got != want {
			t.Errorf("StripExports(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStripDiagramColour(t *testing.T) {
	in := "flowchart TD\n  classDef added fill:#fff\n  style A fill:#f00\n\tstyle B stroke-width:2px\n\u00a0classDef x y\nclassDefNot kept\n  style C\u2028color:red\n  style D x\u2028color:red\n  style E \u2028x color:red\n\n\n\nA --> B  \n"
	// Node's verdicts: C and E go (U+2028 is \s), D stays (`.` cannot cross U+2028).
	want := "flowchart TD\n\tstyle B stroke-width:2px\nclassDefNot kept\n  style D x\u2028color:red\n\nA --> B"
	if got := stripDiagramColour(in); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
