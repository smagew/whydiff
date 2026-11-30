//go:build windows

package main

import (
	"context"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// On Windows the Wails runtime switches the window theme itself.
func setAppearance(ctx context.Context, pref string) {
	if ctx == nil {
		return
	}
	switch pref {
	case "light":
		wruntime.WindowSetLightTheme(ctx)
	case "dark":
		wruntime.WindowSetDarkTheme(ctx)
	default:
		wruntime.WindowSetSystemDefaultTheme(ctx)
	}
}

func windowsOptions(pref string) *windows.Options {
	return &windows.Options{Theme: windowsTheme(pref)}
}

func windowsTheme(pref string) windows.Theme {
	switch pref {
	case "light":
		return windows.Light
	case "dark":
		return windows.Dark
	}
	return windows.SystemDefault
}

// resolvedDark reads AppsUseLightTheme for "system".
func resolvedDark(pref string) bool {
	switch pref {
	case "light":
		return false
	case "dark":
		return true
	}
	var key syscall.Handle
	path, _ := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`)
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, path, 0, syscall.KEY_READ, &key) != nil {
		return false
	}
	defer syscall.RegCloseKey(key)
	name, _ := syscall.UTF16PtrFromString("AppsUseLightTheme")
	var val, typ, size uint32 = 0, 0, 4
	if syscall.RegQueryValueEx(key, name, nil, &typ, (*byte)(unsafe.Pointer(&val)), &size) != nil {
		return false
	}
	return val == 0
}

func macAppearance(string) mac.AppearanceType { return mac.DefaultAppearance }

func activateApp() {}
