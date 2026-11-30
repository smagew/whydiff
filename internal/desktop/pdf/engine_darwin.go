//go:build darwin

package pdf

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#include <stdlib.h>
void wdxInit(int w, int h);
void wdxRun(void);
void wdxLoad(const char *url);
void wdxEval(const char *js);
void wdxPrint(const char *path);
*/
import "C"

import "unsafe"

// macOS: a WKWebView in a hidden window of this process, printed with AppKit's NSPrintOperation
// straight into a file (engine_darwin.m has the details and why each setting is there).
type darwinEngine struct{}

func newEngine(w, h int) (engine, error) {
	C.wdxInit(C.int(w), C.int(h))
	return darwinEngine{}, nil
}

func withCString(s string, f func(*C.char)) {
	cs := C.CString(s)
	defer C.free(unsafe.Pointer(cs))
	f(cs)
}

func (darwinEngine) load(url string)   { withCString(url, func(c *C.char) { C.wdxLoad(c) }) }
func (darwinEngine) eval(js string)    { withCString(js, func(c *C.char) { C.wdxEval(c) }) }
func (darwinEngine) print(path string) { withCString(path, func(c *C.char) { C.wdxPrint(c) }) }
func (darwinEngine) postJS() string {
	return `(s) => window.webkit.messageHandlers.wdx.postMessage(s)`
}
func (darwinEngine) run() { C.wdxRun() }

//export wdxEvent
func wdxEvent(kind, data *C.char) { emit(C.GoString(kind), C.GoString(data)) }
