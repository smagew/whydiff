package desktop

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
)

// Remembering the window's size and position between launches. Two things matter and only one
// is obvious: saving the bounds, and refusing to restore bounds that no longer land on a screen
// — unplug the display the app was on and a naive restore puts the window where the user cannot
// reach it. The placement decision is a pure function over the saved bounds and the current
// work areas, so it is tested without a window.

// DefaultWidth and DefaultHeight are the size of a first launch.
const (
	DefaultWidth  = 1100
	DefaultHeight = 760
	MinWidth      = 720
	MinHeight     = 480
)

// Rect is a work area (or bounds) in screen points.
type Rect struct{ X, Y, Width, Height int }

// Bounds is a saved window. Pointers, because a corrupt or partial file must read as "nothing
// usable" rather than as zeros.
type Bounds struct {
	X         *float64 `json:"x"`
	Y         *float64 `json:"y"`
	Width     *float64 `json:"width"`
	Height    *float64 `json:"height"`
	Maximized bool     `json:"maximized"`
}

// Placement is where to open. HasPos false means "let the window centre itself".
type Placement struct {
	X, Y          int
	HasPos        bool
	Width, Height int
	Maximized     bool
}

func finite(p *float64) bool { return p != nil && !math.IsNaN(*p) && !math.IsInf(*p, 0) }

// PlaceWindow decides where to open given what was saved and the work areas that exist now: the
// saved bounds when usable, otherwise the saved size centred, otherwise the defaults. A window
// counts as reachable when a decent patch of it (80 px each way) overlaps some work area; a
// sliver hanging off an edge does not count.
func PlaceWindow(saved *Bounds, areas []Rect) Placement {
	if saved == nil || !finite(saved.Width) || !finite(saved.Height) {
		return Placement{Width: DefaultWidth, Height: DefaultHeight}
	}
	p := Placement{
		Width:     max(MinWidth, int(math.Round(*saved.Width))),
		Height:    max(MinHeight, int(math.Round(*saved.Height))),
		Maximized: saved.Maximized,
	}
	if !finite(saved.X) || !finite(saved.Y) {
		return p
	}
	x, y := int(math.Round(*saved.X)), int(math.Round(*saved.Y))
	const visible = 80
	for _, a := range areas {
		ox := min(x+p.Width, a.X+a.Width) - max(x, a.X)
		oy := min(y+p.Height, a.Y+a.Height) - max(y, a.Y)
		if ox >= visible && oy >= visible {
			p.X, p.Y, p.HasPos = x, y, true
			return p
		}
	}
	return p
}

// WindowState is the small JSON file behind it, next to the other user data.
type WindowState struct{ file string }

// OpenWindowState opens the state file (it need not exist).
func OpenWindowState(file string) *WindowState { return &WindowState{file: file} }

// Saved returns what was saved, or nil.
func (w *WindowState) Saved() *Bounds {
	b, err := os.ReadFile(w.file)
	if err != nil {
		return nil
	}
	var s Bounds
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	return &s
}

// Place is PlaceWindow over the saved state.
func (w *WindowState) Place(areas []Rect) Placement { return PlaceWindow(w.Saved(), areas) }

// Remember saves the window's normal (un-maximised) bounds and whether it is maximised. A
// window position is never worth an error, so failures are ignored.
func (w *WindowState) Remember(normal Rect, maximized bool) {
	f := func(n int) *float64 { v := float64(n); return &v }
	b, _ := json.MarshalIndent(Bounds{X: f(normal.X), Y: f(normal.Y), Width: f(normal.Width), Height: f(normal.Height), Maximized: maximized}, "", "  ")
	_ = os.MkdirAll(filepath.Dir(w.file), 0o755)
	_ = os.WriteFile(w.file, append(b, '\n'), 0o644)
}
