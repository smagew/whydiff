//go:build windows

package pdf

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

// Windows: a WebView2 (the Chromium-based system WebView Wails uses too) in a window that is
// created but never shown, printed with ICoreWebView2_7.PrintToPdf — Chromium's own
// print-to-PDF, the engine the old Chrome path used, so the pagination is the same.
//
// The PrintToPdf interfaces are called through their vtables here, NOT through go-webview2's
// generated pkg/webview2: importing that package panics in its init on windows/amd64
// ("compileCallback: argument size is larger than uintptr" — a callback with a non-pointer-sized
// argument), which crashed every process linking it, the app included. Its vtable structs also
// list only each interface's own methods, not the inherited ones, so their indices are wrong.
// The indices below count the whole inheritance chain of WebView2.h.

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	kernel32             = windows.NewLazySystemDLL("kernel32.dll")
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostThreadMsgW   = user32.NewProc("PostThreadMessageW")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmApp              = 0x8000
	wsOverlappedWindow = 0x00CF0000
	wsExToolWindow     = 0x00000080
	wsExNoActivate     = 0x08000000
)

type wndClassEx struct {
	size, style                        uint32
	wndProc                            uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSm                             uintptr
}

type msg struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	ptX, ptY       int32
	private        uint32
}

type winEngine struct {
	thread uint32
	hwnd   uintptr
	wv     *edge.Chromium
	mu     sync.Mutex
	queue  []func()
}

// comCall calls method index of a COM object's vtable with this as the first argument and
// returns the HRESULT. A float64 argument is passed as its bits: on windows/amd64 the runtime
// also copies the first four arguments into XMM0-3, where the callee reads a double.
func comCall(obj unsafe.Pointer, index int, args ...uintptr) uintptr {
	vtbl := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Add(vtbl, uintptr(index)*unsafe.Sizeof(uintptr(0))))
	hr, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(obj)}, args...)...)
	return hr
}

func failed(hr uintptr) bool { return int32(hr) < 0 }

// Vtable indices (IUnknown's three methods first, then each interface of the chain in order).
const (
	navArgsIsSuccess      = 3  // ICoreWebView2NavigationCompletedEventArgs::get_IsSuccess
	navArgsWebErrorStatus = 4  // …::get_WebErrorStatus
	webview7PrintToPdf    = 80 // ICoreWebView2_7::PrintToPdf (3 + 58 + 7 + 5 + 4 + 2 + 1)
	env6CreatePrintSet    = 14 // ICoreWebView2Environment6::CreatePrintSettings (3 + 5 + 1 + 2 + 1 + 2)
	psPutOrientation      = 4  // ICoreWebView2PrintSettings::put_Orientation
	psPutScaleFactor      = 6
	psPutPageWidth        = 8
	psPutPageHeight       = 10
	psPutMarginTop        = 12
	psPutMarginBottom     = 14
	psPutMarginLeft       = 16
	psPutMarginRight      = 18
	psPutBackgrounds      = 20
	psPutHeaderFooter     = 24
)

// pdfHandler is a minimal COM object implementing ICoreWebView2PrintToPdfCompletedHandler:
// IUnknown + Invoke(errorCode HRESULT, isSuccessful BOOL). Every callback takes only
// pointer-sized arguments. It lives in a package variable so the collector never frees what
// WebView2 holds.
type pdfHandler struct{ vtbl *[4]uintptr }

var (
	pdfHandlerVtbl = [4]uintptr{
		windows.NewCallback(func(this, _ uintptr, out *uintptr) uintptr { // QueryInterface: we are what was asked for
			*out = this
			return 0
		}),
		windows.NewCallback(func(uintptr) uintptr { return 1 }), // AddRef
		windows.NewCallback(func(uintptr) uintptr { return 1 }), // Release
		windows.NewCallback(func(_, errorCode, ok uintptr) uintptr { // Invoke
			switch {
			case failed(errorCode):
				emit(evPrintFailed, fmt.Sprintf("PrintToPdf failed: %s", syscall.Errno(errorCode)))
			case int32(ok) == 0:
				emit(evPrintFailed, "PrintToPdf did not write the file")
			default:
				emit(evPrinted, "")
			}
			return 0
		}),
	}
	printDone = &pdfHandler{vtbl: &pdfHandlerVtbl}
)

func newEngine(w, h int) (engine, error) {
	e := &winEngine{thread: windows.GetCurrentThreadId()}
	inst, _, _ := procGetModuleHandleW.Call(0)
	cls, _ := windows.UTF16PtrFromString("whydiffPdfPrint")
	wc := wndClassEx{
		wndProc:   windows.NewCallback(func(h, m, wp, lp uintptr) uintptr { r, _, _ := procDefWindowProcW.Call(h, m, wp, lp); return r }),
		instance:  inst,
		className: cls,
	}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return nil, fmt.Errorf("register window class: %w", err)
	}
	// Never shown (no WS_VISIBLE, no ShowWindow): nothing appears on screen or the taskbar. The
	// WebView2 controller stays IsVisible, so the page renders and its timers and animation
	// frames run; the browser flags below keep Chromium from throttling it as a hidden window.
	hwnd, _, err := procCreateWindowExW.Call(wsExToolWindow|wsExNoActivate, uintptr(unsafe.Pointer(cls)), 0, wsOverlappedWindow,
		0, 0, uintptr(w), uintptr(h), 0, 0, inst, 0)
	if hwnd == 0 {
		return nil, fmt.Errorf("create window: %w", err)
	}
	e.hwnd = hwnd

	wv := edge.NewChromium()
	wv.SetErrorCallback(func(err error) {
		fmt.Fprintln(os.Stderr, helperPrefix+"WebView2: "+err.Error())
	})
	if base, err := os.UserCacheDir(); err == nil {
		wv.DataPath = filepath.Join(base, "whydiff", "pdf-webview2")
	} else {
		wv.DataPath = filepath.Join(os.TempDir(), "whydiff-pdf-webview2")
	}
	wv.AdditionalBrowserArgs = []string{
		"--disable-features=CalculateNativeWinOcclusion",
		"--disable-background-timer-throttling",
		"--disable-renderer-backgrounding",
		"--disable-backgrounding-occluded-windows",
	}
	wv.MessageCallback = func(m string, _ *edge.ICoreWebView2, _ *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		emit(evMessage, m)
	}
	wv.NavigationCompletedCallback = func(_ *edge.ICoreWebView2, args *edge.ICoreWebView2NavigationCompletedEventArgs) {
		var ok, status int32
		if hr := comCall(unsafe.Pointer(args), navArgsIsSuccess, uintptr(unsafe.Pointer(&ok))); !failed(hr) && ok == 0 {
			comCall(unsafe.Pointer(args), navArgsWebErrorStatus, uintptr(unsafe.Pointer(&status)))
			emit(evLoadFailed, fmt.Sprintf("navigation failed (WebView2 web error status %d)", status))
			return
		}
		emit(evLoaded, "")
	}
	wv.ProcessFailedCallback = func(_ *edge.ICoreWebView2, _ *edge.ICoreWebView2ProcessFailedEventArgs) {
		emit(evCrashed, "a WebView2 process failed")
	}
	if !wv.Embed(hwnd) {
		return nil, errors.New("could not start WebView2 (is the WebView2 Runtime installed?)")
	}
	wv.Resize()
	if c := wv.GetController(); c != nil {
		_ = c.PutIsVisible(true)
	}
	e.wv = wv
	return e, nil
}

// do runs f on the UI thread: queue it and wake the message loop.
func (e *winEngine) do(f func()) {
	e.mu.Lock()
	e.queue = append(e.queue, f)
	e.mu.Unlock()
	procPostThreadMsgW.Call(uintptr(e.thread), wmApp, 0, 0)
}

func (e *winEngine) drain() {
	e.mu.Lock()
	q := e.queue
	e.queue = nil
	e.mu.Unlock()
	for _, f := range q {
		f()
	}
}

func (e *winEngine) run() {
	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			os.Exit(1)
		}
		if m.hwnd == 0 && m.message == wmApp {
			e.drain()
			continue
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (e *winEngine) load(url string) { e.do(func() { e.wv.Navigate(url) }) }
func (e *winEngine) eval(js string)  { e.do(func() { e.wv.Eval(js) }) }
func (e *winEngine) postJS() string  { return `(s) => window.chrome.webview.postMessage(s)` }

func (e *winEngine) print(path string) {
	e.do(func() {
		if err := e.printToPdf(path); err != nil {
			emit(evPrintFailed, err.Error())
		}
	})
}

// IIDs of the WebView2 interfaces PrintToPdf needs (WebView2.h).
const (
	iidWebView2_7   = "{79c24d83-09a3-45ae-9418-487f32a58740}"
	iidEnvironment6 = "{e59ee362-acbd-4857-9a8e-d3644d9459a9}"
)

// queryInterface asks a COM object for another of its interfaces; nil when it has none.
func queryInterface(obj unsafe.Pointer, iid string) unsafe.Pointer {
	if obj == nil {
		return nil
	}
	g, err := windows.GUIDFromString(iid)
	if err != nil {
		return nil
	}
	var out unsafe.Pointer
	if failed(comCall(obj, 0, uintptr(unsafe.Pointer(&g)), uintptr(unsafe.Pointer(&out)))) {
		return nil
	}
	return out
}

// printToPdf prints the page to path with the fixed geometry of docs/pdf-export.md: A4 portrait
// (inches), 0.4in margins, scale 1, backgrounds on, no header or footer.
func (e *winEngine) printToPdf(path string) error {
	ctrl := e.wv.GetController()
	if ctrl == nil {
		return errors.New("WebView2 has no controller")
	}
	core, err := ctrl.GetCoreWebView2()
	if err != nil {
		return err
	}
	wv7 := queryInterface(unsafe.Pointer(core), iidWebView2_7)
	env6 := queryInterface(unsafe.Pointer(e.wv.Environment()), iidEnvironment6)
	if wv7 == nil || env6 == nil {
		return errors.New("this WebView2 Runtime cannot print to PDF — update Microsoft Edge WebView2")
	}
	var ps unsafe.Pointer
	if hr := comCall(env6, env6CreatePrintSet, uintptr(unsafe.Pointer(&ps))); failed(hr) || ps == nil {
		return fmt.Errorf("print settings: %s", syscall.Errno(hr))
	}
	f := func(v float64) uintptr { return uintptr(math.Float64bits(v)) }
	for _, set := range []struct {
		index int
		arg   uintptr
	}{
		{psPutOrientation, 0}, // COREWEBVIEW2_PRINT_ORIENTATION_PORTRAIT
		{psPutPageWidth, f(8.27)},
		{psPutPageHeight, f(11.69)},
		{psPutMarginTop, f(0.4)},
		{psPutMarginBottom, f(0.4)},
		{psPutMarginLeft, f(0.4)},
		{psPutMarginRight, f(0.4)},
		{psPutScaleFactor, f(1)},
		{psPutBackgrounds, 1},
		{psPutHeaderFooter, 0},
	} {
		if hr := comCall(ps, set.index, set.arg); failed(hr) {
			return fmt.Errorf("print settings (vtable %d): %s", set.index, syscall.Errno(hr))
		}
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	hr := comCall(wv7, webview7PrintToPdf, uintptr(unsafe.Pointer(p)), uintptr(ps), uintptr(unsafe.Pointer(printDone)))
	runtime.KeepAlive(p)
	if failed(hr) {
		return fmt.Errorf("PrintToPdf: %s", syscall.Errno(hr))
	}
	return nil
}
