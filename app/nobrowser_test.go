package main

import (
	"context"
	"strings"
	"testing"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/smagew/whydiff/internal/desktop/pdf"
)

// answerDialogs answers every message dialog with one button and records what it was shown.
type answerDialogs struct {
	answer string
	shown  []wruntime.MessageDialogOptions
}

func (d *answerDialogs) Message(_ context.Context, o wruntime.MessageDialogOptions) (string, error) {
	d.shown = append(d.shown, o)
	return d.answer, nil
}
func (d *answerDialogs) SaveFile(context.Context, wruntime.SaveDialogOptions) (string, error) {
	return "", nil
}
func (d *answerDialogs) OpenDir(context.Context, wruntime.OpenDialogOptions) (string, error) {
	return "", nil
}

// A machine with no Chrome, Chromium or Edge: the export says what is missing and prints with
// the system dialog only when the user asks for it (no comments, footnotes instead).
func TestPDFExportWithoutABrowser(t *testing.T) {
	t.Setenv("WHYDIFF_CHROME", "none")
	if b := pdf.FindBrowser(); b != "" {
		t.Fatalf("WHYDIFF_CHROME=none must mean no browser, found %q", b)
	}
	saved := ui
	defer func() { ui = saved }()
	scope := pdf.Scope{Tab: "diagrams"}
	for _, c := range []struct {
		answer string
		prints bool
	}{
		{"Print Without Comments…", true},
		{"Yes", true}, // Windows answers a question dialog with Yes/No
		{"Cancel", false},
		{"No", false},
	} {
		d := &answerDialogs{answer: c.answer}
		ui = d
		var printed *pdf.Scope
		err := (&core{ctx: context.Background()}).noBrowser(scope, func(s pdf.Scope) error { printed = &s; return nil })
		if err != nil {
			t.Fatalf("%s: %v", c.answer, err)
		}
		if len(d.shown) != 1 || !strings.Contains(d.shown[0].Title, "needs Chrome, Chromium or Edge") {
			t.Fatalf("%s: the user must be told what is missing, got %+v", c.answer, d.shown)
		}
		if (printed != nil) != c.prints {
			t.Fatalf("answer %q: printed=%v, want %v", c.answer, printed != nil, c.prints)
		}
		if printed != nil && printed.Tab != scope.Tab {
			t.Fatalf("the system print must keep the chosen scope: got %+v", *printed)
		}
	}
}
