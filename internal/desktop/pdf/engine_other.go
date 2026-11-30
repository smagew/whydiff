//go:build !darwin && !linux && !windows

package pdf

import (
	"errors"
	"runtime"
)

func newEngine(int, int) (engine, error) {
	return nil, errors.New("PDF export has no system WebView to print with on " + runtime.GOOS)
}
