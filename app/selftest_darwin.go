//go:build selftest && darwin

package main

// The self-test driver: a build (`go build -tags desktop,production,selftest`, or
// `wails build -tags selftest`) that lets a script drive the real app and look at it, on a
// machine where nobody is at the keyboard and the terminal has no screen-recording permission.
// Never part of a release build.
//
// With WHYDIFF_SELFTEST_DIR=<dir> each window process (who = "main" or "map") polls <dir>:
//   - <who>-<name>.js    is run in the page (then deleted); a script reports back through
//                        window.go.main.Selftest.Log(text), appended to <who>.log;
//   - <who>-<name>.snap  saves a snapshot of the page as <who>-<name>.png (WKWebView's own
//                        rendering, the pixels a person would see inside the window).
// Native dialogs are answered from <dir>/answers (one line per dialog, consumed in order:
// a path for a save/open dialog, a button label for a message box, empty for cancel) and every
// dialog is recorded in <dir>/dialogs.log.

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

static WKWebView *wdFindWebView(NSView *v) {
	if ([v isKindOfClass:[WKWebView class]]) return (WKWebView *)v;
	for (NSView *s in [v subviews]) { WKWebView *w = wdFindWebView(s); if (w) return w; }
	return nil;
}

static void wdSnapshot(const char *cpath) {
	NSString *path = [NSString stringWithUTF8String:cpath];
	dispatch_async(dispatch_get_main_queue(), ^{
		WKWebView *wv = nil;
		for (NSWindow *w in [NSApp windows]) { wv = wdFindWebView([w contentView]); if (wv) break; }
		if (!wv) return;
		[wv takeSnapshotWithConfiguration:nil completionHandler:^(NSImage *img, NSError *err) {
			if (!img) return;
			CGImageRef cg = [img CGImageForProposedRect:NULL context:nil hints:nil];
			NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithCGImage:cg];
			NSData *png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
			[png writeToFile:path atomically:YES];
		}];
	});
}
*/
import "C"

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// Selftest is the driver's binding: window.go.main.Selftest.
type Selftest struct{ dir, who string }

// Log appends a line to <who>.log.
func (s *Selftest) Log(text string) {
	f, err := os.OpenFile(filepath.Join(s.dir, s.who+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, text)
}

var selftestBinding = &Selftest{}

func init() {
	dir := os.Getenv("WHYDIFF_SELFTEST_DIR")
	if dir == "" {
		return
	}
	selftestBinding.dir = dir
	selftestBinds = []any{selftestBinding}
	ui = scriptedDialogs{dir: dir}
	selftestStart = func(ctx context.Context, who string) {
		selftestBinding.who = who
		go func() {
			for range time.Tick(200 * time.Millisecond) {
				entries, _ := os.ReadDir(dir)
				for _, e := range entries {
					name := e.Name()
					if !strings.HasPrefix(name, who+"-") {
						continue
					}
					full := filepath.Join(dir, name)
					switch {
					case strings.HasSuffix(name, ".js"):
						b, err := os.ReadFile(full)
						_ = os.Remove(full)
						if err == nil {
							wruntime.WindowExecJS(ctx, string(b))
						}
					case strings.HasSuffix(name, ".snap"):
						_ = os.Remove(full)
						p := C.CString(strings.TrimSuffix(full, ".snap") + ".png")
						C.wdSnapshot(p)
						C.free(unsafe.Pointer(p))
					}
				}
			}
		}()
	}
}

// scriptedDialogs answers native dialogs from <dir>/answers and records them in dialogs.log.
type scriptedDialogs struct{ dir string }

var answerMu sync.Mutex

func (d scriptedDialogs) next(kind, title, msg string) string {
	answerMu.Lock()
	defer answerMu.Unlock()
	file := filepath.Join(d.dir, "answers")
	b, _ := os.ReadFile(file)
	lines := strings.SplitN(string(b), "\n", 2)
	ans := strings.TrimSpace(lines[0])
	rest := ""
	if len(lines) > 1 {
		rest = lines[1]
	}
	_ = os.WriteFile(file, []byte(rest), 0o644)
	f, err := os.OpenFile(filepath.Join(d.dir, "dialogs.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintf(f, "%s | %s | %s | %s => %q\n", selftestBinding.who, kind, title, strings.ReplaceAll(msg, "\n", " / "), ans)
		f.Close()
	}
	return ans
}

func (d scriptedDialogs) Message(_ context.Context, o wruntime.MessageDialogOptions) (string, error) {
	ans := d.next("message", o.Title, o.Message)
	if ans == "" {
		ans = o.CancelButton
	}
	return ans, nil
}

func (d scriptedDialogs) SaveFile(_ context.Context, o wruntime.SaveDialogOptions) (string, error) {
	return d.next("save", o.Title, o.DefaultFilename), nil
}

func (d scriptedDialogs) OpenDir(_ context.Context, o wruntime.OpenDialogOptions) (string, error) {
	return d.next("opendir", o.Title, ""), nil
}
