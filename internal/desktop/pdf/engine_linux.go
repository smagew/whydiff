//go:build linux

package pdf

/*
#cgo !webkit2_41 pkg-config: gtk+-3.0 webkit2gtk-4.0
#cgo webkit2_41 pkg-config: gtk+-3.0 webkit2gtk-4.1
#cgo CFLAGS: -Wno-deprecated-declarations
#include <stdlib.h>
int wdxInit(int w, int h);
void wdxRun(void);
void wdxLoad(const char *url);
void wdxEval(const char *js);
void wdxPrint(const char *path);
*/
import "C"

import (
	"errors"
	"unsafe"
)

// Linux: a WebKitGTK web view in a GtkOffscreenWindow (rendered, never shown), printed with
// webkit_print_operation_print to GTK's "Print to File" printer — no dialog (engine_linux.c).
// The pkg-config line follows Wails: webkit2gtk-4.0 by default, 4.1 with -tags webkit2_41.
type gtkEngine struct{}

func newEngine(w, h int) (engine, error) {
	if C.wdxInit(C.int(w), C.int(h)) == 0 {
		return nil, errors.New("GTK could not start (no display?)")
	}
	return gtkEngine{}, nil
}

func withCString(s string, f func(*C.char)) {
	cs := C.CString(s)
	defer C.free(unsafe.Pointer(cs))
	f(cs)
}

func (gtkEngine) load(url string)   { withCString(url, func(c *C.char) { C.wdxLoad(c) }) }
func (gtkEngine) eval(js string)    { withCString(js, func(c *C.char) { C.wdxEval(c) }) }
func (gtkEngine) print(path string) { withCString(path, func(c *C.char) { C.wdxPrint(c) }) }
func (gtkEngine) postJS() string {
	return `(s) => window.webkit.messageHandlers.wdx.postMessage(s)`
}
func (gtkEngine) run() { C.wdxRun() }

//export wdxEvent
func wdxEvent(kind, data *C.char) { emit(C.GoString(kind), C.GoString(data)) }
