package rosterrender

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestViewWindow(t *testing.T) {
	// A 1000x500 canvas in a 600x600 image: width fits, height is letterboxed.
	const gW, gH, pxW, pxH = 1000.0, 500.0, 600, 600
	s := min(pxW/gW, pxH/gH)
	legendW, legendH := pxW/s, pxH/s

	v := viewWindow(gW, gH, pxW, pxH, 1, 0.5, 0.5)
	if !near(v.w, legendW) || !near(v.h, legendH) || !near(v.x, (gW-legendW)/2) || !near(v.y, (gH-legendH)/2) {
		t.Errorf("zoom 1 window = %+v, want the legacy fit box %v x %v", v, legendW, legendH)
	}
	if !near(v.fx, 0.5) || !near(v.fy, 0.5) || !near(v.fw, 1) || !near(v.fh, legendH/gH) {
		t.Errorf("zoom 1 echo = %+v", v)
	}

	v = viewWindow(gW, gH, pxW, pxH, 2, 0.5, 0.5)
	if !near(v.w, legendW/2) || !near(v.h, legendH/2) {
		t.Errorf("zoom 2 window %v x %v, want half the fit box", v.w, v.h)
	}

	// A far corner centre clamps so the window stays inside the canvas.
	v = viewWindow(gW, gH, pxW, pxH, 2, 0, 0)
	if !near(v.x, 0) || !near(v.fx, v.fw/2) {
		t.Errorf("clamped at the top-left: %+v", v)
	}
	v = viewWindow(gW, gH, pxW, pxH, 2, 1, 1)
	if !near(v.x+v.w, gW) || !near(v.fx, 1-v.fw/2) {
		t.Errorf("clamped at the bottom-right: %+v", v)
	}

	// An axis whose window covers the canvas is pinned to the middle.
	v = viewWindow(gW, gH, pxW, pxH, 1.2, 0.1, 0.9)
	if v.fh < 1 && v.fh*1.2 < 1 {
		t.Fatalf("fixture: height window %v should cover the canvas", v.fh)
	}
	if v.fh >= 1 && !near(v.fy, 0.5) {
		t.Errorf("fy = %v, want pinned 0.5 where the window covers the axis", v.fy)
	}
}

func TestMapGeometryZoom(t *testing.T) {
	_, tr, g := treeFixtures[1].render(selection{})
	const pxW, pxH = 1200, 800
	legacy := mapGeometry(tr, g, pxW, pxH)

	v := viewWindow(g.W, g.H, pxW, pxH, 2, 0, 0)
	got := mapGeometryView(tr, g, pxW, v)
	if len(got) != len(legacy) {
		t.Fatalf("%d planets, want %d", len(got), len(legacy))
	}
	k := pxW / v.w
	var outside bool
	for i, p := range got {
		c := g.cards[i].r
		wantCx := (c.x + c.w/2 - v.x) * k
		if math.Abs(p.Cx-wantCx) > 0.01 {
			t.Errorf("planet %d cx = %v, want %v", i, p.Cx, wantCx)
		}
		if math.Abs(p.FX-(c.x+c.w/2)/g.W) > 0.001 || math.Abs(p.FY-(c.y+c.h/2)/g.H) > 0.001 {
			t.Errorf("planet %d fx,fy = %v,%v is view dependent", i, p.FX, p.FY)
		}
		if p.Cx < 0 || p.Cx > pxW || p.Cy < 0 || p.Cy > pxH {
			outside = true
		}
	}
	if !outside {
		t.Error("at zoom 2 in a corner some card should lie outside the image")
	}
	for i, p := range legacy {
		if p.FX == 0 || p.FY == 0 {
			t.Errorf("legacy planet %d lacks fx,fy", i)
		}
	}
}

func TestCropSVG(t *testing.T) {
	svg := `<svg xmlns="x" width="10" height="20" viewBox="0 0 10 20"><rect/></svg>`
	got := cropSVG(svg, viewState{x: 1.5, y: 2, w: 5, h: 6})
	if !strings.Contains(got, `viewBox="1.5 2 5 6"`) || strings.Contains(got, `viewBox="0 0 10 20"`) || !strings.HasSuffix(got, "<rect/></svg>") {
		t.Errorf("cropSVG = %q", got)
	}
}

func TestMapZoomJSONAndZ1Identity(t *testing.T) {
	l := newLoop(t)
	l.seedBus(t)
	var stdout bytes.Buffer
	l.opts.Stdout = &stdout
	var svgs []string
	l.opts.Probes.Resvg = func(_ context.Context, svg []byte, _, _ int) ([]byte, error) {
		svgs = append(svgs, string(svg))
		return []byte("PNG"), nil
	}
	out := filepath.Join(t.TempDir(), "m.png")
	run := func(extra func(*Request)) (m struct {
		View    map[string]float64
		Planets []map[string]any
	}) {
		t.Helper()
		stdout.Reset()
		req := Request{Crew: l.crew, Map: true, Px: "300x200", Out: out}
		if extra != nil {
			extra(&req)
		}
		if code := Run(context.Background(), req, l.paths, l.opts); code != exitOK {
			t.Fatalf("code %d: %s", code, l.opts.Stderr.(*bytes.Buffer))
		}
		if err := json.Unmarshal(stdout.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := run(nil)
	plain := svgs[0]
	if m.View["zoom"] != 1 || m.View["fx"] != 0.5 || m.View["fy"] != 0.5 || m.View["fw"] <= 0 || m.View["fh"] <= 0 {
		t.Errorf("zoom 1 view = %v", m.View)
	}
	if !strings.Contains(plain, `viewBox="0 0 `) {
		t.Error("zoom 1 must keep the whole-canvas viewBox")
	}
	m = run(func(r *Request) { r.Zoom, r.Center = "2", "0.3,0.4" })
	if m.View["zoom"] != 2 || m.View["fw"] >= 1 && m.View["fh"] >= 1 {
		t.Errorf("zoom 2 view = %v", m.View)
	}
	if strings.Contains(svgs[1], `viewBox="0 0 `) {
		t.Error("zoom 2 should crop the viewBox")
	}
	if _, ok := m.Planets[0]["fx"]; !ok {
		t.Error("planet lacks fx")
	}
}

func TestMapFrames(t *testing.T) {
	l := newLoop(t)
	l.seedBus(t)
	l.opts.Clock.Now = func() time.Time { return time.Unix(1791361230, 0) }
	var stdout bytes.Buffer
	l.opts.Stdout = &stdout
	var mu sync.Mutex
	var svgs []string
	l.opts.Probes.Resvg = func(_ context.Context, svg []byte, _, _ int) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		svgs = append(svgs, string(svg))
		return []byte("PNG"), nil
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "m.png")
	req := Request{Crew: l.crew, Map: true, Px: "300x200", Out: out, Frames: "8"}
	if code := Run(context.Background(), req, l.paths, l.opts); code != exitOK {
		t.Fatalf("code %d: %s", code, l.opts.Stderr.(*bytes.Buffer))
	}
	var got struct {
		Frames   []string
		PeriodMS int `json:"period_ms"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []string{out}
	for i := 1; i < 16; i++ {
		want = append(want, filepath.Join(dir, fmt.Sprintf("m.%d.png", i)))
	}
	if strings.Join(got.Frames, "|") != strings.Join(want, "|") || got.PeriodMS != 3600 {
		t.Errorf("frames %v period %d, want %v 3600", got.Frames, got.PeriodMS, want)
	}
	for _, f := range want {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("missing frame: %v", err)
		}
	}
	// Frame i is sampled at period*i/n, so the loop is seamless: no frame sits
	// at t=period. The 3600ms period over 16 frames samples every 225ms, which
	// lands on eight comet phases (1800ms loop) and eight glow phases (1800ms
	// loop). A comet's offset runs linearly from T-1 to T-R; T and R come from
	// the comet's own first layer, dasharray "0 0 T R+1". Renders run in
	// parallel, so compare the set of frames. The leading space anchors out
	// fill-opacity and stroke-opacity.
	dashRe := regexp.MustCompile(`id="comet-\d+"[^>]*\sstroke-dashoffset="([^"]*)">\s*<path[^>]*\sstroke-dasharray="0 0 ([^ "]*) ([^ "]*)"`)
	opRe := regexp.MustCompile(`\sopacity="([^"]*)"`)
	wantPhase := []string{"0", "1", "2", "3", "4", "5", "6", "7", "0", "1", "2", "3", "4", "5", "6", "7"}
	wantGlow := []string{
		"0.85", "0.675", "0.5", "0.325", "0.15", "0.325", "0.5", "0.675",
		"0.85", "0.675", "0.5", "0.325", "0.15", "0.325", "0.5", "0.675",
	}
	if len(svgs) != 16 {
		t.Fatalf("%d renders, want 16", len(svgs))
	}
	var gotFrames, wantFrames []string
	for i, sv := range svgs {
		if strings.Contains(sv, "<animate") {
			t.Errorf("render %d still carries an animation", i)
		}
		dashes := dashRe.FindAllStringSubmatch(sv, -1)
		if len(dashes) == 0 {
			t.Fatalf("render %d: no comet stroke-dashoffset", i)
		}
		// The comet phase u in [0,1) from each card's own offset, in eighths.
		phase := ""
		for _, m := range dashes {
			off, _ := strconv.ParseFloat(m[1], 64)
			tl, _ := strconv.ParseFloat(m[2], 64)
			r, _ := strconv.ParseFloat(m[3], 64)
			r-- // the dasharray's last value is R+1
			q := strconv.Itoa(int(math.Round((tl - 1 - off) / (r - 1) * 8)))
			if phase != "" && q != phase {
				t.Errorf("render %d: comets at eighth %s and %s differ", i, phase, q)
			}
			phase = q
		}
		var ops []string
		for _, m := range opRe.FindAllStringSubmatch(sv, -1) {
			ops = append(ops, m[1])
		}
		glow := ""
		for _, g := range wantGlow {
			if slices.Contains(ops, g) {
				glow = g
				break
			}
		}
		if glow == "" {
			t.Fatalf("render %d: opacity values %v hold no glow value", i, ops)
		}
		gotFrames = append(gotFrames, phase+"/"+glow)
		wantFrames = append(wantFrames, wantPhase[i]+"/"+wantGlow[i])
	}
	slices.Sort(gotFrames)
	slices.Sort(wantFrames)
	if !slices.Equal(gotFrames, wantFrames) {
		t.Errorf("frames (comet eighth/glow opacity) %v, want %v", gotFrames, wantFrames)
	}
}

func TestMapFramesOmittedWithoutAnimation(t *testing.T) {
	l := newLoop(t)
	l.seed(t, dispatchEvent("feat/2-b", 1791360060000, "atlas", "blue", "colour32", "Bravo task", "standard", "codex", "gpt-5"),
		statusEvent("worker:feat/2-b#s1", 1791362400000, "done", "", "", ""))
	var stdout bytes.Buffer
	l.opts.Stdout = &stdout
	calls := 0
	l.opts.Probes.Resvg = func(context.Context, []byte, int, int) ([]byte, error) { calls++; return []byte("PNG"), nil }
	out := filepath.Join(t.TempDir(), "m.png")
	if code := Run(context.Background(), Request{Crew: l.crew, Map: true, Px: "300x200", Out: out, Frames: "4"}, l.paths, l.opts); code != exitOK {
		t.Fatalf("code %d: %s", code, l.opts.Stderr.(*bytes.Buffer))
	}
	if calls != 1 || strings.Contains(stdout.String(), `"frames"`) || strings.Contains(stdout.String(), "period_ms") {
		t.Errorf("%d renders, stdout %s; want one render and no frames", calls, stdout.String())
	}
}

func TestMapFramesFailureIsAllOrNothing(t *testing.T) {
	l := newLoop(t)
	l.seedBus(t)
	var stdout bytes.Buffer
	l.opts.Stdout = &stdout
	var mu sync.Mutex
	n := 0
	l.opts.Probes.Resvg = func(context.Context, []byte, int, int) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n == 3 {
			return nil, os.ErrInvalid
		}
		return []byte("PNG"), nil
	}
	dir := t.TempDir()
	code := Run(context.Background(), Request{Crew: l.crew, Map: true, Px: "300x200", Out: filepath.Join(dir, "m.png"), Frames: "4"}, l.paths, l.opts)
	if code != exitFailure || stdout.Len() != 0 {
		t.Errorf("code %d, stdout %q", code, stdout.String())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("a failed render left %d files", len(ents))
	}
}

func TestMapViewFlagRefusals(t *testing.T) {
	ok := Request{Crew: "c1", Map: true, Px: "640x480", Out: "/tmp/x.png"}
	for _, tc := range []struct {
		name string
		f    func(*Request)
		want string
	}{
		{"zoom low", func(r *Request) { r.Zoom = "0.5" }, errMapZoom},
		{"zoom high", func(r *Request) { r.Zoom = "17" }, errMapZoom},
		{"zoom nan", func(r *Request) { r.Zoom = "NaN" }, errMapZoom},
		{"zoom text", func(r *Request) { r.Zoom = "x" }, errMapZoom},
		{"center range", func(r *Request) { r.Center = "2,0" }, errMapCenter},
		{"center text", func(r *Request) { r.Center = "x" }, errMapCenter},
		{"center one", func(r *Request) { r.Center = "0.5" }, errMapCenter},
		{"frames low", func(r *Request) { r.Frames = "1" }, errMapFrames},
		{"frames high", func(r *Request) { r.Frames = "17" }, errMapFrames},
		{"frames text", func(r *Request) { r.Frames = "x" }, errMapFrames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ok
			tc.f(&r)
			if _, msg, code := check(r); msg != tc.want || code != exitUsage {
				t.Errorf("got %q %d, want %q", msg, code, tc.want)
			}
		})
	}
	for _, f := range []func(*Request){
		func(r *Request) { r.Zoom = "2" }, func(r *Request) { r.Center = "0.1,0.2" }, func(r *Request) { r.Frames = "4" },
	} {
		r := Request{Crew: "c1"}
		f(&r)
		if _, msg, code := check(r); msg != errMapOnly || code != exitUsage {
			t.Errorf("without --map got %q %d", msg, code)
		}
	}
	r := ok
	r.Zoom, r.Center, r.Frames = "16", "0,1", "16"
	if c, msg, _ := check(r); msg != "" || c.zoom != 16 || c.fx != 0 || c.fy != 1 || c.frames != 16 {
		t.Errorf("valid view refused: %q %+v", msg, c)
	}
}

func TestMapEmitsNoOneShot(t *testing.T) {
	l := newLoop(t)
	atMS := int64(1791361230000)
	l.seedReply(t, atMS, 300)
	l.opts.Clock.Now = func() time.Time { return time.UnixMilli(atMS) }
	var mu sync.Mutex
	var svgs []string
	l.opts.Probes.Resvg = func(_ context.Context, svg []byte, _, _ int) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		svgs = append(svgs, string(svg))
		return []byte("PNG"), nil
	}
	l.opts.Stdout = &bytes.Buffer{}
	req := Request{Crew: l.crew, Map: true, Px: "300x200", Out: filepath.Join(t.TempDir(), "m.png")}
	if code := Run(context.Background(), req, l.paths, l.opts); code != exitOK {
		t.Fatalf("code %d: %s", code, l.opts.Stderr.(*bytes.Buffer))
	}
	if len(svgs) != 1 || strings.Contains(svgs[0], "begin=") {
		t.Errorf("the map rendered %d svgs, want one with no one-shot", len(svgs))
	}
}
