//go:build darwin

// The macOS print engine: a WKWebView the helper process owns, printed to a PDF file by AppKit
// with no dialog. Every call that touches AppKit or WebKit runs on the main queue.

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include "_cgo_export.h"

@interface WDXDriver : NSObject <WKNavigationDelegate, WKScriptMessageHandler>
@property(strong) NSWindow *window;
@property(strong) WKWebView *web;
@end

static WDXDriver *wdx;

static void wdxEmit(const char *kind, NSString *data) {
	wdxEvent((char *)kind, (char *)[(data ?: @"") UTF8String]);
}

@implementation WDXDriver
- (void)webView:(WKWebView *)w didFinishNavigation:(WKNavigation *)n {
	wdxEmit("loaded", nil);
}
- (void)webView:(WKWebView *)w didFailNavigation:(WKNavigation *)n withError:(NSError *)e {
	wdxEmit("loadfailed", e.localizedDescription);
}
- (void)webView:(WKWebView *)w didFailProvisionalNavigation:(WKNavigation *)n withError:(NSError *)e {
	wdxEmit("loadfailed", e.localizedDescription);
}
- (void)webViewWebContentProcessDidTerminate:(WKWebView *)w {
	wdxEmit("crashed", @"the web content process ended");
}
- (void)userContentController:(WKUserContentController *)c didReceiveScriptMessage:(WKScriptMessage *)m {
	NSString *s = [m.body isKindOfClass:[NSString class]] ? (NSString *)m.body : [m.body description];
	wdxEmit("message", s);
}
- (void)printOperationDidRun:(NSPrintOperation *)op success:(BOOL)ok contextInfo:(void *)info {
	if (ok) wdxEmit("printed", nil);
	else wdxEmit("printfailed", @"AppKit did not complete the print operation");
}
@end

void wdxInit(int w, int h) {
	[NSApplication sharedApplication];
	// No Dock icon, no menu bar, never the active app.
	[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];

	wdx = [WDXDriver new];
	WKWebViewConfiguration *c = [WKWebViewConfiguration new];
	// WebKit suspends timers and requestAnimationFrame in a view it considers inactive: mermaid
	// never draws and the viewer's print preparation never resolves. Keep it scheduling (the
	// window below is what matters most; this keeps it so where the API exists).
	if (@available(macOS 14.0, *)) c.preferences.inactiveSchedulingPolicy = WKInactiveSchedulingPolicyNone;
	// The light palette and the diagram ink are partly CSS backgrounds (printBackground: true in
	// the Chrome path).
	if (@available(macOS 13.3, *)) c.preferences.shouldPrintBackgrounds = YES;
	[c.userContentController addScriptMessageHandler:wdx name:@"wdx"];

	NSRect r = NSMakeRect(0, 0, w, h);
	wdx.web = [[WKWebView alloc] initWithFrame:r configuration:c];
	wdx.web.navigationDelegate = wdx;

	// WebKit stops timers and animation frames in a web view whose window is not on screen —
	// never ordered in, moved off every display, or occluded by other windows (each reproduced:
	// the print preparation then never finishes). So the window is on screen and on top of
	// ordinary windows on every Space, and invisible: borderless, alpha 0, no shadow, ignoring
	// the mouse, never key, out of the window cycle and Mission Control.
	wdx.window = [[NSWindow alloc] initWithContentRect:r
	                                         styleMask:NSWindowStyleMaskBorderless
	                                           backing:NSBackingStoreBuffered
	                                             defer:NO];
	wdx.window.releasedWhenClosed = NO;
	wdx.window.contentView = wdx.web;
	wdx.window.ignoresMouseEvents = YES;
	wdx.window.opaque = NO;
	wdx.window.hasShadow = NO;
	wdx.window.backgroundColor = [NSColor clearColor];
	wdx.window.alphaValue = 0.0;
	wdx.window.level = NSPopUpMenuWindowLevel;
	wdx.window.collectionBehavior = NSWindowCollectionBehaviorTransient | NSWindowCollectionBehaviorIgnoresCycle |
	                                NSWindowCollectionBehaviorStationary | NSWindowCollectionBehaviorCanJoinAllSpaces |
	                                NSWindowCollectionBehaviorFullScreenAuxiliary;
	[wdx.window setFrameOrigin:NSMakePoint(0, 0)];
	[wdx.window orderFrontRegardless];

	// Test hook (TestExportOccluded): cover the print window's area with an opaque window above
	// ordinary windows, the way a user's other windows would.
	if (getenv("WHYDIFF_PDF_TEST_OCCLUDE")) {
		static NSWindow *cover;
		cover = [[NSWindow alloc] initWithContentRect:NSMakeRect(-100, -100, w + 400, h + 400)
		                                    styleMask:NSWindowStyleMaskBorderless
		                                      backing:NSBackingStoreBuffered
		                                        defer:NO];
		cover.releasedWhenClosed = NO;
		cover.opaque = YES;
		cover.backgroundColor = [NSColor grayColor];
		cover.level = NSFloatingWindowLevel;
		cover.ignoresMouseEvents = YES;
		[cover orderFrontRegardless];
	}
}

void wdxRun(void) {
	[NSApp run];
}

void wdxLoad(const char *url) {
	NSString *s = [NSString stringWithUTF8String:url];
	dispatch_async(dispatch_get_main_queue(), ^{
		NSURL *u = [NSURL URLWithString:s];
		if (u.isFileURL) [wdx.web loadFileURL:u allowingReadAccessToURL:[u URLByDeletingLastPathComponent]];
		else [wdx.web loadRequest:[NSURLRequest requestWithURL:u]];
	});
}

void wdxEval(const char *js) {
	NSString *s = [NSString stringWithUTF8String:js];
	dispatch_async(dispatch_get_main_queue(), ^{
		[wdx.web evaluateJavaScript:s completionHandler:nil];
	});
}

// wdxPrint prints the page to path: A4 portrait, 0.4in margins, fit to the page width,
// paginated down. NSPrintOperation -runOperation (synchronous) produced a runaway PDF that grew
// past 1 GB; the window-modal run with the panels off and a save job disposition is the form
// that writes a normal file. The operation's view must be given the web view's bounds, or it
// prints nothing.
void wdxPrint(const char *path) {
	NSString *p = [NSString stringWithUTF8String:path];
	dispatch_async(dispatch_get_main_queue(), ^{
		NSPrintInfo *info = [[NSPrintInfo alloc] initWithDictionary:@{}];
		info.paperSize = NSMakeSize(595.28, 841.89); // A4, points
		info.topMargin = info.bottomMargin = info.leftMargin = info.rightMargin = 28.8; // 0.4in
		info.orientation = NSPaperOrientationPortrait;
		info.horizontalPagination = NSPrintingPaginationModeFit;
		info.verticalPagination = NSPrintingPaginationModeAutomatic;
		info.horizontallyCentered = NO;
		info.verticallyCentered = NO;
		info.jobDisposition = NSPrintSaveJob;
		info.dictionary[NSPrintJobSavingURL] = [NSURL fileURLWithPath:p];
		NSPrintOperation *op = [wdx.web printOperationWithPrintInfo:info];
		op.showsPrintPanel = NO;
		op.showsProgressPanel = NO;
		op.view.frame = wdx.web.bounds;
		[op runOperationModalForWindow:wdx.window
		                      delegate:wdx
		                didRunSelector:@selector(printOperationDidRun:success:contextInfo:)
		                   contextInfo:NULL];
	});
}
