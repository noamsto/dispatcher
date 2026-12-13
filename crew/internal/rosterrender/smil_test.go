package rosterrender

import (
	"strings"
	"testing"
)

func anim(attr, values, dur string) string {
	return `<animate attributeName="` + attr + `" values="` + values + `" dur="` + dur + `" repeatCount="indefinite"/>`
}

func TestSampleSMILLeavesSelfClosingSiblingAlone(t *testing.T) {
	svg := `<svg><rect x="1"/>
<animate attributeName="opacity" values="0;1" dur="1s" repeatCount="indefinite"/>
<path d="M0,0"/></svg>`
	if got := sampleSMIL(svg, 500); !strings.Contains(got, `<rect x="1"/>`) {
		t.Errorf("self-closing rect was rewritten: %s", got)
	}
}

func TestSampleSMIL(t *testing.T) {
	for _, tc := range []struct {
		name string
		svg  string
		t    float64
		want string
	}{
		{"absent attribute", `<path d="M0,0">` + anim("stroke-dashoffset", "0;-12", "0.9s") + `</path>`, 450,
			`<path d="M0,0" stroke-dashoffset="-6"></path>`},
		{"wraps at dur", `<path d="M0,0">` + anim("stroke-dashoffset", "0;-12", "0.9s") + `</path>`, 900,
			`<path d="M0,0" stroke-dashoffset="0"></path>`},
		{"present attribute replaced", `<path stroke-width="3">` + anim("stroke-width", "3;5;3", "3s") + `</path>`, 1500,
			`<path stroke-width="5"></path>`},
		{"three values midpoint of first half", `<rect opacity="1">` + anim("opacity", "0.85;0.15;0.85", "1800ms") + `</rect>`, 450,
			`<rect opacity="0.5"></rect>`},
		{"unparseable values freeze at first", `<rect fill="#000">` + anim("fill", "#111;#222", "1s") + `</rect>`, 500,
			`<rect fill="#111"></rect>`},
		{"unparseable dur freezes at first", `<rect>` + anim("opacity", "0.2;0.9", "fast") + `</rect>`, 500,
			`<rect opacity="0.2"></rect>`},
		{"multi-number freezes", `<rect>` + anim("transform", "0 0;1 1", "1s") + `</rect>`, 500,
			`<rect transform="0 0"></rect>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.ReplaceAll(sampleSMIL(tc.svg, tc.t), "\n", "")
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestSmilPeriodMS(t *testing.T) {
	wrap := func(a ...string) string { return "<path>" + strings.Join(a, "") + "</path>" }
	flow, glow, pulse := anim("stroke-dashoffset", "0;-12", "0.9s"), anim("opacity", "1;0", "1.8s"), anim("stroke-width", "3;5;3", "3s")
	for _, tc := range []struct {
		name string
		svg  string
		want int
	}{
		{"none", "<path/>", 0},
		{"flow and glow", wrap(flow, glow), 1800},
		{"pulse frozen", wrap(flow, glow, pulse), 1800},
		{"pulse alone", wrap(pulse), 3000},
		{"over cap alone", wrap(anim("opacity", "0;1", "5s")), 0},
		{"unparseable ignored", wrap(anim("fill", "#1;#2", "1s")), 0},
	} {
		if got := smilPeriodMS(tc.svg); got != tc.want {
			t.Errorf("%s: period %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestSampleSMILFreezesOverCap(t *testing.T) {
	svg := `<path>` + anim("stroke-dashoffset", "0;-12", "0.9s") + anim("opacity", "1;0", "1.8s") + anim("stroke-width", "3;5;3", "3s") + `</path>`
	got := sampleSMIL(svg, 900)
	for _, w := range []string{`stroke-dashoffset="0"`, `opacity="0.5"`, `stroke-width="3"`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s in %s", w, got)
		}
	}
	if strings.Contains(got, "<animate") {
		t.Error("animate left behind")
	}
}

func TestSampledFramesGrowWithThePeriod(t *testing.T) {
	for _, tc := range []struct{ requested, period, want int }{
		{12, 1800, 12},
		{12, 3600, 24},
		{12, 900, 12},
		{16, 4000, maxSampledFrames},
		{8, 3600, 16},
	} {
		if got := framesFor(tc.requested, tc.period); got != tc.want {
			t.Errorf("framesFor(%d, %d) = %d, want %d", tc.requested, tc.period, got, tc.want)
		}
	}
	prev := framesFor(12, 900)
	for p := 900; p <= 4000; p += 100 {
		got := framesFor(12, p)
		if got < prev {
			t.Errorf("framesFor(12, %d) = %d drops below %d", p, got, prev)
		}
		prev = got
	}
}

func TestSampleKeepsAGroupsOtherChildren(t *testing.T) {
	svg := `<svg><g id="comet-0" stroke-dashoffset="10">
<animate attributeName="stroke-dashoffset" values="10;0" dur="1s" repeatCount="indefinite"/>
<path d="M0,0 L10,0"/>
</g></svg>`
	got := sampleSMIL(svg, 500)
	for _, w := range []string{`<g id="comet-0" stroke-dashoffset="5">`, `<path d="M0,0 L10,0"/>`, `</g>`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s in %s", w, got)
		}
	}
	if strings.Contains(got, "<animate") {
		t.Error("animate left behind")
	}
	if p := smilPeriodMS(svg); p != 1000 {
		t.Errorf("smilPeriodMS = %d, want 1000", p)
	}
}

func TestSMILUnsampleableLeavesBaseUntouched(t *testing.T) {
	flow := anim("stroke-dashoffset", "0;-12", "0.9s")
	for _, tc := range []struct {
		name string
		tag  string
	}{
		{"from to", `<animate attributeName="opacity" from="0.85" to="0.15" dur="1s" repeatCount="indefinite"/>`},
		{"keyTimes", `<animate attributeName="opacity" values="0.2;0.9" keyTimes="0;1" dur="1s" repeatCount="indefinite"/>`},
		{"calcMode", `<animate attributeName="opacity" values="0.2;0.9" calcMode="discrete" dur="1s" repeatCount="indefinite"/>`},
		{"begin", `<animate attributeName="opacity" values="0.2;0.9" begin="0.5s" dur="1s" repeatCount="indefinite"/>`},
		{"by", `<animate attributeName="opacity" values="0.2;0.9" by="0.1" dur="1s" repeatCount="indefinite"/>`},
		{"additive", `<animate attributeName="opacity" values="0.2;0.9" additive="sum" dur="1s" repeatCount="indefinite"/>`},
		{"accumulate", `<animate attributeName="opacity" values="0.2;0.9" accumulate="sum" dur="1s" repeatCount="indefinite"/>`},
		{"end", `<animate attributeName="opacity" values="0.2;0.9" end="2s" dur="1s" repeatCount="indefinite"/>`},
		{"repeatDur", `<animate attributeName="opacity" values="0.2;0.9" repeatDur="4s" dur="1s" repeatCount="indefinite"/>`},
		{"finite repeatCount", `<animate attributeName="opacity" values="0.2;0.9" dur="1s" repeatCount="3"/>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svg := `<rect opacity="0.7">` + tc.tag + `</rect>`
			if got := sampleSMIL(svg, 500); got != `<rect opacity="0.7"/>` {
				t.Errorf("got %s", got)
			}
			if p := smilPeriodMS(svg); p != 0 {
				t.Errorf("period %d, want 0", p)
			}
			// 0.6 s would stretch the loop to 1800 ms if it were counted.
			with := `<path>` + flow + `</path><rect opacity="0.7">` + strings.Replace(tc.tag, `dur="1s"`, `dur="0.6s"`, 1) + `</rect>`
			if p := smilPeriodMS(with); p != 900 {
				t.Errorf("period with sibling %d, want 900", p)
			}
		})
	}
}

func TestSMILFiniteFlashSamplesAsStatic(t *testing.T) {
	static := `<rect x="1" opacity="0.7"/>`
	flash := `<rect x="1" opacity="0.7">` + `<animate attributeName="opacity" values="0;1;0" dur="0.4s" repeatCount="3"/>` + `</rect>`
	if p := smilPeriodMS(flash); p != 0 {
		t.Errorf("period %d, want 0", p)
	}
	for _, tMS := range []float64{0, 150, 400, 1000} {
		if got := sampleSMIL(flash, tMS); got != static {
			t.Errorf("t=%v: got %s, want %s", tMS, got, static)
		}
	}
}

func TestSampleSMILRowKeepsIndexAlignment(t *testing.T) {
	svg := `<path d="M0,0">` + anim("stroke-dashoffset", "0;-12", "0.9s") + `</path>` +
		`<rect x="1">` + anim("opacity", "0.85;0.15;0.85", "1800ms") + `</rect>`
	want := `<path d="M0,0" stroke-dashoffset="-6"></path><rect x="1" opacity="0.5"></rect>`
	if got := strings.ReplaceAll(sampleSMIL(svg, 450), "\n", ""); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
