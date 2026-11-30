package rosterrender

import (
	"flag"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the testdata goldens")

// modelNow is the wall clock a hand-built model is read at.
const modelNow = 1_800_000_000.0

// emit draws a model as the pass would, with no slots yet.
func emit(m map[string]any) (string, tree, legend) {
	ps, lg := buildPlanets(m, modelNow)
	t, _ := buildTree(ps, buildHolds(m), buildQueued(m), newSlotState(), lg, modelNow)
	return renderTreeSVG(t, layoutTree(t), headerInfo{crew: "c", strip: stripText(lg)}, selection{}, nil), t, lg
}

// cardCount is how many cards a drawn svg holds, holds and queued tasks included.
func cardCount(svg string) int {
	return strings.Count(svg, `<g id="card-`) + strings.Count(svg, `<g id="wait-`)
}

// text is every text under n, in drawing order, joined by " | ".
func (n xnode) text() string {
	var parts []string
	n.walk(func(c xnode) {
		if c.XMLName.Local == "text" {
			parts = append(parts, c.Text)
		}
	})
	return strings.Join(parts, " | ")
}

// animates counts the animate elements of attr at or under n.
func (n xnode) animates(attr string) int {
	count := 0
	n.walk(func(c xnode) {
		if c.XMLName.Local == "animate" && c.attr("attributeName") == attr {
			count++
		}
	})
	return count
}

// cardWith is the one worker or waiting card of a drawn svg whose text holds s,
// and its id.
func cardWith(t *testing.T, svg, s string) (string, xnode) {
	t.Helper()
	var id string
	var card xnode
	n := 0
	root := decodeSVG(t, svg)
	groups := cardGroups(root)
	root.walk(func(g xnode) {
		if id := g.attr("id"); g.XMLName.Local == "g" && strings.HasPrefix(id, "wait-") {
			groups[id] = g
		}
	})
	for k, g := range groups {
		if strings.Contains(g.text(), s) {
			id, card = k, g
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d cards hold %q, want 1:\n%s", n, s, svg)
	}
	return id, card
}

// pulses reports whether the card holding s pulses its border.
func pulses(t *testing.T, svg, s string) bool {
	t.Helper()
	_, card := cardWith(t, svg, s)
	return card.animates("stroke-width") > 0
}
