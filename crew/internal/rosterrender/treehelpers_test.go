package rosterrender

import (
	"encoding/xml"
	"strconv"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/queue"
)

// worker is a drawn planet of class's state, in repo "r".
func worker(branch, state string) planet {
	class, failed := classify(state)
	return planet{branch: branch, name: branch, state: state, class: class, failed: failed, repo: "r", repoLabel: "r"}
}

func inRepo(p planet, repo string) planet {
	p.repo, p.repoLabel = repo, repo+"-label"
	return p
}

const eps = 1e-6

func (r rect) inside(w, h float64) bool {
	return r.x >= -eps && r.y >= -eps && r.x+r.w <= w+eps && r.y+r.h <= h+eps && r.w > 0 && r.h > 0
}

func (r rect) overlaps(o rect) bool {
	return r.x+eps < o.x+o.w && o.x+eps < r.x+r.w && r.y+eps < o.y+o.h && o.y+eps < r.y+r.h
}

// crewWorker is a fully described worker for the SVG fixtures.
func crewWorker(branch, name, state string, ts float64) planet {
	p := worker(branch, state)
	p.name, p.issue, p.ts = name, queue.BranchIssue(branch), ts
	p.tier, p.engine, p.model = "standard", "claude", "opus"
	p.title = "Roster diagram: state board that fills the pane"
	p.detail = "editing boardsvg.go"
	return p
}

// xnode is a generic SVG element.
type xnode struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []xnode    `xml:",any"`
	Text    string     `xml:",chardata"`
}

func (n xnode) attr(name string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (n xnode) num(t *testing.T, name string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(n.attr(name), 64)
	if err != nil {
		t.Fatalf("<%s %s=%q>: %v", n.XMLName.Local, name, n.attr(name), err)
	}
	return v
}

func (n xnode) walk(f func(xnode)) {
	f(n)
	for _, c := range n.Nodes {
		c.walk(f)
	}
}

// paths is the node's direct path children.
func (n xnode) paths() []xnode {
	var out []xnode
	for _, c := range n.Nodes {
		if c.XMLName.Local == "path" {
			out = append(out, c)
		}
	}
	return out
}

func decodeSVG(t *testing.T, svg string) xnode {
	t.Helper()
	var root xnode
	if err := xml.Unmarshal([]byte(svg), &root); err != nil {
		t.Fatalf("svg is not well-formed XML: %v\n%s", err, svg)
	}
	return root
}

// cardGroups maps each card group's id to the group.
func cardGroups(root xnode) map[string]xnode {
	out := map[string]xnode{}
	root.walk(func(n xnode) {
		if id := n.attr("id"); n.XMLName.Local == "g" && strings.HasPrefix(id, "card-") {
			out[id] = n
		}
	})
	return out
}
