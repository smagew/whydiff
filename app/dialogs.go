package main

import (
	"context"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// dialogs are the native dialogs the app opens. The release build uses Wails' own; the
// self-test build (selftest_darwin.go, build tag selftest) answers them from a script so the
// whole app can be driven without a person at the keyboard.
type dialogs interface {
	Message(ctx context.Context, o wruntime.MessageDialogOptions) (string, error)
	SaveFile(ctx context.Context, o wruntime.SaveDialogOptions) (string, error)
	OpenDir(ctx context.Context, o wruntime.OpenDialogOptions) (string, error)
}

type wailsDialogs struct{}

func (wailsDialogs) Message(ctx context.Context, o wruntime.MessageDialogOptions) (string, error) {
	return wruntime.MessageDialog(ctx, o)
}

func (wailsDialogs) SaveFile(ctx context.Context, o wruntime.SaveDialogOptions) (string, error) {
	return wruntime.SaveFileDialog(ctx, o)
}

func (wailsDialogs) OpenDir(ctx context.Context, o wruntime.OpenDialogOptions) (string, error) {
	return wruntime.OpenDirectoryDialog(ctx, o)
}

var ui dialogs = wailsDialogs{}

// Self-test hooks: nil and empty in a release build.
var (
	selftestStart func(ctx context.Context, who string) // called on each window's startup
	selftestBinds []any                                 // extra bindings for the self-test driver
)

func startSelftest(ctx context.Context, who string) {
	if selftestStart != nil {
		selftestStart(ctx, who)
	}
}
