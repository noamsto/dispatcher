package mapgeom

import (
	"math"
	"slices"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestZoomLadder(t *testing.T) {
	v := NewViewport()
	want := []float64{1, 1.5, 2, 3, 4, 6, 8}
	for i, z := range want {
		if v.Zoom != z {
			t.Fatalf("step %d: zoom = %v, want %v", i, v.Zoom, z)
		}
		v.ZoomIn()
	}
	if v.Zoom != 8 {
		t.Errorf("ZoomIn past the end: zoom = %v, want 8", v.Zoom)
	}
	for i := len(want) - 1; i >= 0; i-- {
		if v.Zoom != want[i] {
			t.Fatalf("out step %d: zoom = %v, want %v", i, v.Zoom, want[i])
		}
		v.ZoomOut()
	}
	if v.Zoom != 1 {
		t.Errorf("ZoomOut past the start: zoom = %v, want 1", v.Zoom)
	}
}

func TestZoomReportsChange(t *testing.T) {
	v := NewViewport()
	if v.ZoomOut() {
		t.Error("ZoomOut at 1 reported a change")
	}
	if !v.ZoomIn() {
		t.Error("ZoomIn at 1 reported no change")
	}
	v.Zoom = 8
	if v.ZoomIn() {
		t.Error("ZoomIn at 8 reported a change")
	}
}

func TestReset(t *testing.T) {
	v := Viewport{Zoom: 4, FX: 0.2, FY: 0.8}
	v.Reset()
	if v != NewViewport() {
		t.Errorf("Reset = %+v, want %+v", v, NewViewport())
	}
}

func TestPanMovesQuarterWindowAndClamps(t *testing.T) {
	v := NewViewport()
	v.Zoom = 2
	v.Adopt(View{Zoom: 2, FX: 0.5, FY: 0.5, FW: 0.5, FH: 0.5})

	v.Pan(1, 0)
	if !near(v.FX, 0.625) || !near(v.FY, 0.5) {
		t.Fatalf("pan right: %+v", v)
	}
	v.Pan(0, -1)
	if !near(v.FY, 0.375) {
		t.Fatalf("pan up: %+v", v)
	}
	// Clamp half a window in from the canvas edge (0.25 .. 0.75 at fw=0.5).
	for range 10 {
		v.Pan(1, 1)
	}
	if !near(v.FX, 0.75) || !near(v.FY, 0.75) {
		t.Errorf("clamp high: %+v", v)
	}
	for range 10 {
		v.Pan(-1, -1)
	}
	if !near(v.FX, 0.25) || !near(v.FY, 0.25) {
		t.Errorf("clamp low: %+v", v)
	}
}

func TestPanNoMovementAtZoomOne(t *testing.T) {
	v := NewViewport()
	v.Adopt(View{Zoom: 1, FX: 0.5, FY: 0.5, FW: 1, FH: 1})
	v.Pan(1, 1)
	v.Pan(-1, 0)
	if v != (Viewport{Zoom: 1, FX: 0.5, FY: 0.5, fw: 1, fh: 1}) {
		t.Errorf("moved at zoom 1: %+v", v)
	}
}

func TestPanOnlyOnPannableAxis(t *testing.T) {
	// A wide canvas in a tall pane at Z=2: the window spans the whole width
	// (fw=1) but half the height.
	v := NewViewport()
	v.Zoom = 2
	v.Adopt(View{Zoom: 2, FX: 0.5, FY: 0.5, FW: 1, FH: 0.5})
	v.Pan(1, 1)
	if !near(v.FX, 0.5) {
		t.Errorf("panned the pinned axis: FX = %v", v.FX)
	}
	if !near(v.FY, 0.625) {
		t.Errorf("did not pan the free axis: FY = %v", v.FY)
	}
}

func TestAdoptTakesReturnedCentre(t *testing.T) {
	v := NewViewport()
	v.Zoom = 3
	v.Adopt(View{Zoom: 3, FX: 0.4, FY: 0.6, FW: 1.0 / 3, FH: 1.0 / 3})
	if v.FX != 0.4 || v.FY != 0.6 || v.Zoom != 3 {
		t.Errorf("Adopt: %+v", v)
	}
	v.Pan(1, 0)
	if !near(v.FX, 0.4+1.0/12) {
		t.Errorf("pan after adopt uses the returned window: FX = %v", v.FX)
	}
}

func TestCenterOn(t *testing.T) {
	v := NewViewport()
	v.Zoom = 2
	v.Adopt(View{Zoom: 2, FX: 0.5, FY: 0.5, FW: 0.5, FH: 0.5})
	v.CenterOn(0.9, 0.1)
	if !near(v.FX, 0.75) || !near(v.FY, 0.25) {
		t.Errorf("clamped CenterOn: %+v", v)
	}
	v.CenterOn(0.4, 0.6)
	if !near(v.FX, 0.4) || !near(v.FY, 0.6) {
		t.Errorf("CenterOn: %+v", v)
	}
	v.Adopt(View{Zoom: 2, FX: 0.5, FY: 0.5, FW: 1, FH: 0.5})
	v.CenterOn(0.9, 0.9)
	if !near(v.FX, 0.5) || !near(v.FY, 0.75) {
		t.Errorf("CenterOn on a pinned axis: %+v", v)
	}
}

func TestArgs(t *testing.T) {
	v := NewViewport()
	if got := v.Args(); len(got) != 0 {
		t.Errorf("zoom 1 args = %v, want none", got)
	}
	v.FX, v.FY = 0.3, 0.4 // an off-centre zoom 1 is still the legacy path
	if got := v.Args(); len(got) != 0 {
		t.Errorf("zoom 1 off-centre args = %v, want none", got)
	}
	v.Zoom = 1.5
	if got, want := v.Args(), []string{"--zoom", "1.5", "--center", "0.3000,0.4000"}; !slices.Equal(got, want) {
		t.Errorf("args = %v, want %v", got, want)
	}
	v.Zoom = 8
	if got, want := v.Args(), []string{"--zoom", "8", "--center", "0.3000,0.4000"}; !slices.Equal(got, want) {
		t.Errorf("args = %v, want %v", got, want)
	}
}
