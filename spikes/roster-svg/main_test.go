package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var allowedAttrs = map[string]bool{
	"opacity": true, "stroke-dashoffset": true, "stroke-width": true,
	"stroke": true, "fill": true, "transform": true,
}

var forbidden = []string{"filter", "foreignObject", "script", "style"}

func loadFixture(t *testing.T, name string) *Snapshot {
	t.Helper()
	s, err := Load(filepath.Join("fixtures", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func eachRender(t *testing.T, fn func(t *testing.T, dir, fixture string, s *Snapshot, svg string)) {
	for _, d := range directionNames {
		for _, f := range fixtureNames {
			t.Run(d+"-"+f, func(t *testing.T) {
				s := loadFixture(t, f)
				svg, err := render(d, s)
				if err != nil {
					t.Fatal(err)
				}
				fn(t, d, f, s, svg)
			})
		}
	}
}

func TestFixturesLoad(t *testing.T) {
	want := map[string]int{"a": 3, "b": 10, "c": 20}
	for name, n := range want {
		if got := len(loadFixture(t, name).Workers); got != n {
			t.Errorf("fixture %s: %d workers, want %d", name, got, n)
		}
	}
}

func TestFixturesMatchGenerator(t *testing.T) {
	dir := t.TempDir()
	if err := writeFixtures(dir); err != nil {
		t.Fatal(err)
	}
	for _, n := range fixtureNames {
		gen, err := Load(filepath.Join(dir, n+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gen, loadFixture(t, n)) {
			t.Errorf("fixture %s drifted from the generator", n)
		}
	}
}

func TestValidXMLAndSafeElements(t *testing.T) {
	eachRender(t, func(t *testing.T, _, _ string, _ *Snapshot, svg string) {
		dec := xml.NewDecoder(strings.NewReader(svg))
		animated := 0
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("invalid XML: %v", err)
			}
			se, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			name := se.Name.Local
			for _, f := range forbidden {
				if strings.EqualFold(name, f) {
					t.Errorf("forbidden element <%s>", name)
				}
			}
			for _, a := range se.Attr {
				if a.Name.Local == "class" && strings.Contains(a.Value, "aeye-") {
					t.Errorf("aeye class %q", a.Value)
				}
			}
			if name != "animate" && name != "animateTransform" && name != "set" {
				continue
			}
			animated++
			for _, a := range se.Attr {
				if a.Name.Local == "attributeName" && !allowedAttrs[a.Value] {
					t.Errorf("<%s> animates %q", name, a.Value)
				}
			}
		}
		if animated == 0 {
			t.Error("no animation emitted")
		}
		if strings.Contains(svg, "@keyframes") {
			t.Error("css keyframes")
		}
	})
}

func TestEveryCodenameOnce(t *testing.T) {
	eachRender(t, func(t *testing.T, _, _ string, s *Snapshot, svg string) {
		texts := map[string]int{}
		dec := xml.NewDecoder(strings.NewReader(svg))
		inText := false
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch v := tok.(type) {
			case xml.StartElement:
				inText = v.Name.Local == "text"
			case xml.EndElement:
				inText = false
			case xml.CharData:
				if inText {
					texts[string(v)]++
				}
			}
		}
		for _, w := range s.Workers {
			if n := texts[w.Codename]; n != 1 {
				t.Errorf("codename %q appears %d times", w.Codename, n)
			}
		}
	})
}

func TestNoTrailingWhitespace(t *testing.T) {
	eachRender(t, func(t *testing.T, _, _ string, _ *Snapshot, svg string) {
		for i, l := range strings.Split(svg, "\n") {
			if strings.TrimRight(l, " \t") != l {
				t.Errorf("line %d has trailing whitespace", i+1)
			}
		}
	})
}

func TestRendersWithResvg(t *testing.T) {
	resvg, err := exec.LookPath("resvg")
	if err != nil {
		t.Skip("resvg not on PATH")
	}
	fonts := os.Getenv("AEYE_D2_FONT_DIR")
	if fonts == "" {
		t.Skip("AEYE_D2_FONT_DIR not set")
	}
	eachRender(t, func(t *testing.T, d, f string, _ *Snapshot, svg string) {
		dir := t.TempDir()
		in, out := filepath.Join(dir, "x.svg"), filepath.Join(dir, "x.png")
		if err := os.WriteFile(in, []byte(svg), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(resvg, "--skip-system-fonts", "--use-fonts-dir", fonts, "--font-family", "Source Sans 3",
			"--serif-family", "Source Sans 3", "--sans-serif-family", "Source Sans 3", in, out)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("resvg: %v\n%s", err, stderr.String())
		}
		if s := strings.TrimSpace(stderr.String()); s != "" {
			t.Errorf("resvg warned:\n%s", s)
		}
	})
}

func parseXML(t *testing.T, svg string) []xml.Token {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(svg))
	var toks []xml.Token
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return toks
		}
		if err != nil {
			t.Fatalf("invalid XML: %v", err)
		}
		toks = append(toks, xml.CopyToken(tok))
	}
}

func TestEmptySnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(path, []byte(`{"crew":"x","strip":[],"workers":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range directionNames {
		svg, err := render(d, s)
		if err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		parseXML(t, svg)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	good := `{"repo":"r","branch":"b","codename":"c","color":"#aabbcc","issue":"#1","title":"t","state":"working","tier":"standard","engine":"claude","model":"m","changed_ago_s":1`
	cases := map[string]string{
		"color": strings.Replace(good, "#aabbcc", `#"><x/>`, 1) + "}",
		"state": strings.Replace(good, `"working"`, `"asleep"`, 1) + "}",
		"ci":    good + `,"ci":"green"}`,
	}
	for name, w := range cases {
		path := filepath.Join(t.TempDir(), name+".json")
		if err := os.WriteFile(path, []byte(`{"crew":"x","strip":[],"workers":[`+w+`]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("%s: Load accepted bad value", name)
		}
	}
}

func TestEscapedTitleRoundTrips(t *testing.T) {
	const title = `a & <b> "c"`
	s := fixtureA()
	s.Workers[0].Title = title
	for _, d := range directionNames {
		svg, err := render(d, s)
		if err != nil {
			t.Fatal(err)
		}
		want := s.Workers[0].Issue + " " + title
		found, inText := false, false
		for _, tok := range parseXML(t, svg) {
			switch v := tok.(type) {
			case xml.StartElement:
				inText = v.Name.Local == "text"
			case xml.EndElement:
				inText = false
			case xml.CharData:
				if inText && string(v) == want {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s: decoded title %q not found", d, want)
		}
	}
}

func TestAnimationCounts(t *testing.T) {
	eachRender(t, func(t *testing.T, _, _ string, s *Snapshot, svg string) {
		got := map[string]int{}
		for _, tok := range parseXML(t, svg) {
			if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "animate" {
				for _, a := range se.Attr {
					if a.Name.Local == "attributeName" {
						got[a.Value]++
					}
				}
			}
		}
		flows, blocked, fresh := 0, 0, 0
		for _, r := range forest(s) {
			if r.wk.State == "working" {
				flows++
			}
		}
		for _, w := range s.Workers {
			if w.State == "blocked" {
				blocked++
			}
			if w.ChangedAgoS >= 0 && w.ChangedAgoS < 60 {
				fresh++
			}
		}
		for attr, want := range map[string]int{"stroke-dashoffset": flows, "stroke-width": blocked, "opacity": fresh} {
			if got[attr] != want {
				t.Errorf("%s animations = %d, want %d", attr, got[attr], want)
			}
		}
	})
}
