package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/smagew/whydiff/internal/desktop/pdf"
)

// PDF export needs no browser any more; what is left to get right when printing fails is that
// the user learns why, and that no half-written file is left behind. The helper here fails the
// way the real one does: its reason on the last stderr line.
func TestPDFExportFailureIsReported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in helper is a POSIX shell script")
	}
	c := &core{ctx: context.Background(), printHelper: pdf.Helper{
		Path: "/bin/sh",
		Args: []string{"-c", `echo "loading…"; echo "whydiff-pdf: the page did not load: connection refused" >&2; exit 1`, "sh"},
	}}
	out := filepath.Join(t.TempDir(), "review.pdf")
	err := c.printPDF("http://127.0.0.1:1/", pdf.Scope{Tab: "diagrams"}, out)
	if err == nil {
		t.Fatal("a failed print must be an error, not a silent success")
	}
	for _, want := range []string{"could not export the PDF", "the page did not load: connection refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error must say what failed and why (%q): %v", want, err)
		}
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a failed print leaves no file behind")
	}
}

// The app starts its print helper as itself, with the command its main dispatches.
func TestPDFHelperIsThisExecutable(t *testing.T) {
	h := (&core{}).pdfHelper()
	if h.Path != selfExe() || len(h.Args) != 1 || h.Args[0] != pdf.HelperCmd {
		t.Fatalf("the helper is this executable with %s: %+v", pdf.HelperCmd, h)
	}
}
