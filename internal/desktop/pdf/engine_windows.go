//go:build windows

package pdf

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/wailsapp/go-webview2/pkg/webview2"
	"golang.org/x/sys/windows"
)

// Windows: a WebView2 (the Chromium-based system WebView Wails uses too) in a window that is
// created but never shown, printed with ICoreWebView2_7.PrintToPdf — Chromium's own
// print-to-PDF, the engine the old Chrome path used, so the pagination is the same.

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

// printDone is the PrintToPdf completion handler; kept in a package variable so the collector
// never frees what WebView2 holds.
var printDone *webview2.ICoreWebView2PrintToPdfCompletedHandler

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
		ok, err := (*webview2.ICoreWebView2NavigationCompletedEventArgs)(unsafe.Pointer(args)).GetIsSuccess()
		if err == nil && !ok {
			status, _ := (*webview2.ICoreWebView2NavigationCompletedEventArgs)(unsafe.Pointer(args)).GetWebErrorStatus()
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
const iidEnvironment6 = "{e59ee362-acbd-4857-9a8e-d3644d9459a9}"

// queryInterface asks a COM object for another of its interfaces; nil when it has none.
func queryInterface(obj unsafe.Pointer, iid string) unsafe.Pointer {
	if obj == nil {
		return nil
	}
	vtbl := *(**[3]uintptr)(obj)
	var out unsafe.Pointer
	syscall.SyscallN(vtbl[0], uintptr(obj), uintptr(unsafe.Pointer(webview2.NewGUID(iid))), uintptr(unsafe.Pointer(&out)))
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
	wv7 := (*webview2.ICoreWebView2)(unsafe.Pointer(core)).GetICoreWebView2_7()
	env6 := (*webview2.ICoreWebView2Environment6)(queryInterface(unsafe.Pointer(e.wv.Environment()), iidEnvironment6))
	if wv7 == nil || env6 == nil {
		return errors.New("this WebView2 Runtime cannot print to PDF — update Microsoft Edge WebView2")
	}
	ps, err := env6.CreatePrintSettings()
	if err != nil {
		return fmt.Errorf("print settings: %w", err)
	}
	for _, set := range []func() error{
		func() error { return ps.PutOrientation(webview2.COREWEBVIEW2_PRINT_ORIENTATION_PORTRAIT) },
		func() error { return ps.PutPageWidth(8.27) },
		func() error { return ps.PutPageHeight(11.69) },
		func() error { return ps.PutMarginTop(0.4) },
		func() error { return ps.PutMarginBottom(0.4) },
		func() error { return ps.PutMarginLeft(0.4) },
		func() error { return ps.PutMarginRight(0.4) },
		func() error { return ps.PutScaleFactor(1) },
		func() error { return ps.PutShouldPrintBackgrounds(true) },
		func() error { return ps.PutShouldPrintHeaderAndFooter(false) },
	} {
		if err := set(); err != nil {
			return fmt.Errorf("print settings: %w", err)
		}
	}
	printDone = webview2.NewICoreWebView2PrintToPdfCompletedHandler(&printHandler{})
	if err := wv7.PrintToPdf(path, ps, printDone); err != nil {
		return fmt.Errorf("PrintToPdf: %w", err)
	}
	return nil
}

type printHandler struct{}

func (*printHandler) QueryInterface(_, _ uintptr) uintptr { return 0 }
func (*printHandler) AddRef() uintptr                     { return 1 }
func (*printHandler) Release() uintptr                    { return 1 }
func (*printHandler) PrintToPdfCompleted(errorCode uintptr, ok bool) uintptr {
	switch {
	case int32(errorCode) < 0:
		emit(evPrintFailed, fmt.Sprintf("PrintToPdf failed: %s", syscall.Errno(errorCode)))
	case !ok:
		emit(evPrintFailed, "PrintToPdf did not write the file")
	default:
		emit(evPrinted, "")
	}
	return 0
}
