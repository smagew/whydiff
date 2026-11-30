//go:build !darwin && !windows

package main

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

// On Linux WebKitGTK follows the GTK theme and Wails v2 offers no switch for it: the preference
// is stored, but the windows follow the desktop's theme. TODO: drive
// gtk-application-prefer-dark-theme for Light/Dark.
func setAppearance(context.Context, string) {}

func resolvedDark(pref string) bool { return pref == "dark" }

func macAppearance(string) mac.AppearanceType { return mac.DefaultAppearance }

func activateApp() {}

func windowsOptions(string) *windows.Options { return nil }
