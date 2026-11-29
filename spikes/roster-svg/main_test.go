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
