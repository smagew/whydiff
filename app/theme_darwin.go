//go:build darwin

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa
#import <Cocoa/Cocoa.h>

// wdSetAppearance pins the app's appearance (1 light, 2 dark) or lets it follow the system (0)
// — what Electron's nativeTheme.themeSource does. WKWebView derives prefers-color-scheme from
// its window's effective appearance, so the renderer's stylesheet follows with no plumbing.
// Each window is set too: one created with an explicit appearance would ignore NSApp's.
static void wdSetAppearance(int mode) {
	if (@available(macOS 10.14, *)) {
		dispatch_async(dispatch_get_main_queue(), ^{
			NSAppearance *a = nil;
			if (mode == 1) a = [NSAppearance appearanceNamed:NSAppearanceNameAqua];
			if (mode == 2) a = [NSAppearance appearanceNamed:NSAppearanceNameDarkAqua];
			[NSApp setAppearance:a];
			for (NSWindow *w in [NSApp windows]) [w setAppearance:a];
		});
	}
}

// wdIsDark says whether the app currently resolves to a dark appearance.
static int wdIsDark(void) {
	__block int dark = 0;
	void (^q)(void) = ^{
		if (@available(macOS 10.14, *)) {
			NSAppearanceName n = [[NSApp effectiveAppearance] bestMatchFromAppearancesWithNames:@[NSAppearanceNameAqua, NSAppearanceNameDarkAqua]];
			dark = [n isEqualToString:NSAppearanceNameDarkAqua] ? 1 : 0;
		}
	};
	if ([NSThread isMainThread]) q(); else dispatch_sync(dispatch_get_main_queue(), q);
	return dark;
}

// wdActivate brings this app to the front (a map window opened from the main window's
// process is another process, which macOS would otherwise leave behind).
static void wdActivate(void) {
	dispatch_async(dispatch_get_main_queue(), ^{ [NSApp activateIgnoringOtherApps:YES]; });
}
*/
import "C"

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

func appearanceMode(pref string) C.int {
	switch pref {
	case "light":
		return 1
	case "dark":
		return 2
	}
	return 0
}

func setAppearance(_ context.Context, pref string) { C.wdSetAppearance(appearanceMode(pref)) }

func resolvedDark(pref string) bool {
	switch pref {
	case "light":
		return false
	case "dark":
		return true
	}
	return C.wdIsDark() == 1
}

// macAppearance is the window's appearance at creation, so it opens in the right colours.
func macAppearance(pref string) mac.AppearanceType {
	switch pref {
	case "light":
		return mac.NSAppearanceNameAqua
	case "dark":
		return mac.NSAppearanceNameDarkAqua
	}
	return mac.DefaultAppearance
}

func activateApp() { C.wdActivate() }

func windowsOptions(string) *windows.Options { return nil }
