package mapgeom

import "fmt"

var zoomLadder = [...]float64{1, 1.5, 2, 3, 4, 6, 8}

// panStep is the share of the window one pan moves the centre by.
const panStep = 0.25

// Viewport is the map's zoom and centre (canvas fractions) that dash asks the
// renderer for. fw and fh are the window size of the last View the renderer
// returned; zero means none yet, and 1/Zoom stands in.
type Viewport struct {
	Zoom, FX, FY float64
	fw, fh       float64
}

// NewViewport is the whole canvas.
func NewViewport() Viewport { return Viewport{Zoom: 1, FX: 0.5, FY: 0.5} }

// Reset returns to the whole canvas.
func (v *Viewport) Reset() { *v = NewViewport() }

// ZoomIn steps up the zoom ladder and reports whether it moved.
func (v *Viewport) ZoomIn() bool {
	for _, z := range zoomLadder {
		if z > v.Zoom {
			v.setZoom(z)
			return true
		}
	}
	return false
}

// ZoomOut steps down the zoom ladder and reports whether it moved.
func (v *Viewport) ZoomOut() bool {
	for i := len(zoomLadder) - 1; i >= 0; i-- {
		if zoomLadder[i] < v.Zoom {
			v.setZoom(zoomLadder[i])
			return true
		}
	}
	return false
}

func (v *Viewport) setZoom(z float64) {
	v.Zoom = z
	v.fw, v.fh = 0, 0
	v.FX, v.FY = v.clampCentre(v.FX, v.FY)
}

// Pan moves the centre by a quarter window per step; dx and dy are direction
// steps (-1, 0, 1). An axis that already shows the whole canvas does not move.
func (v *Viewport) Pan(dx, dy int) {
	fw, fh := v.window()
	x, y := v.FX, v.FY
	if fw < 1 {
		x += float64(dx) * panStep * fw
	}
	if fh < 1 {
		y += float64(dy) * panStep * fh
	}
	v.FX, v.FY = v.clampCentre(x, y)
}

// CenterOn moves the centre toward (fx, fy), on the axes that can move.
func (v *Viewport) CenterOn(fx, fy float64) {
	fw, fh := v.window()
	x, y := v.FX, v.FY
	if fw < 1 {
		x = fx
	}
	if fh < 1 {
		y = fy
	}
	v.FX, v.FY = v.clampCentre(x, y)
}

// Adopt takes the centre and window the renderer actually used.
func (v *Viewport) Adopt(w View) {
	v.FX, v.FY, v.fw, v.fh = w.FX, w.FY, w.FW, w.FH
}

// Args returns the crew flags for this view; none at zoom 1, which is the
// renderer's default whole-canvas path.
func (v Viewport) Args() []string {
	if v.Zoom <= 1 {
		return nil
	}
	return []string{"--zoom", fmt.Sprintf("%g", v.Zoom), "--center", fmt.Sprintf("%.4f,%.4f", v.FX, v.FY)}
}

func (v Viewport) window() (fw, fh float64) {
	fw, fh = v.fw, v.fh
	if fw == 0 || fh == 0 {
		fw, fh = 1/v.Zoom, 1/v.Zoom
	}
	return min(fw, 1), min(fh, 1)
}

// clampCentre keeps the window inside the canvas; an axis showing all of it
// stays centred.
func (v Viewport) clampCentre(x, y float64) (float64, float64) {
	fw, fh := v.window()
	return clampAxis(x, fw), clampAxis(y, fh)
}

func clampAxis(c, f float64) float64 {
	if f >= 1 {
		return 0.5
	}
	return clamp(c, f/2, 1-f/2)
}
