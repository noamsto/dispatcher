package rosterrender

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/ascii"
	"github.com/noamsto/dispatcher/crew/internal/queue"
)

// classQueued is the board's first column: holds and filed tasks, which have
// no worker yet.
const classQueued = "queued"

type cardKind int

const (
	kindPlanet cardKind = iota
	kindHold
	kindTask
)

func (p planet) key() planetKey { return planetKey{p.repo, p.branch} }

// refLabel is how a marker names a drawn worker: its PR number, else its
// branch's issue, else its codename.
func refLabel(p planet) string {
	if n := prNumber(p.prURL); n != "" {
		return "#" + n
	}
	if n := queue.BranchIssue(p.branch); n != "" {
		return "#" + n
	}
	return p.name
}

// afterRefs names each distinct drawn worker of the task's own repo that one of
// its after targets matches: a branch, a number that is the anchored issue of
// the worker's branch or the number its PR url ends in, or a Linear id the
// branch is named for. The raw targets are never drawn.
func afterRefs(byKey map[planetKey]planet, t queuedTask) []string {
	var keys []planetKey
	for k := range byKey {
		if k.repo == t.repo {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(x, y planetKey) int { return strings.Compare(x.branch, y.branch) })
	var out []string
	for _, k := range keys {
		p := byKey[k]
		pr, issue := prNumber(p.prURL), queue.BranchIssue(p.branch)
		for _, a := range t.after {
			n := strings.TrimPrefix(a, "#")
			if a == p.branch || (ascii.IsDigits(n) && (n == issue || n == pr)) || linearTarget(a, p.branch) {
				out = append(out, refLabel(p))
				break
			}
		}
	}
	return out
}

type rect struct{ x, y, w, h float64 }

const (
	// The waiting ring and the selection ring stand off the card's edge; both
	// stay inside half of cardGap so neighbouring cards' rings never touch.
	waitOut   = 3.0
	waitPen   = 1.5
	selectOut = 6.0
	selectPen = 1.5

	// dimOpacity fades a stale, done or failed card.
	dimOpacity = 0.55
)

// headerInfo is the header bar's text: the crew on the left, the budget strip
// (stripText) on the right.
type headerInfo struct {
	crew, strip string
}

// selection is the worker the --select ring marks; repo, when set, narrows it
// to that repo's label.
type selection struct {
	branch, repo string
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

func escText(s string) string { return xmlEscaper.Replace(s) }

// fmtNum writes a coordinate with at most two decimals.
func fmtNum(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

// svgText writes one text element; anchor and weight are optional.
func svgText(b *strings.Builder, x, y, size float64, fill, anchor, weight, s string) {
	fmt.Fprintf(b, `<text x="%s" y="%s" font-size="%s" fill="%s"`, fmtNum(x), fmtNum(y), fmtNum(size), fill)
	if anchor != "" {
		fmt.Fprintf(b, ` text-anchor="%s"`, anchor)
	}
	if weight != "" {
		fmt.Fprintf(b, ` font-weight="%s"`, weight)
	}
	b.WriteString(">" + escText(s) + "</text>\n")
}

func classColour(class string, failed bool) string {
	switch class {
	case classQueued:
		return colHolds
	case classWorking:
		return colWorking
	case classBlocked:
		return colBlocked
	case classPROpen:
		return colPROpen
	case classDone:
		if failed {
			return colFailed
		}
		return colDone
	}
	return colWorking
}

// ciStyle is how a CI state draws its badge; an unknown state has none.
func ciStyle(state string) (fill, stroke, glyph string, dashed, ok bool) {
	switch state {
	case "pass":
		return colWorking, "", "", false, true
	case "pending":
		return colBG, colSun, "", false, true
	case "fail":
		return colBlocked, "", "!", false, true
	case "none":
		return colBG, colDim, "", true, true
	}
	return "", "", "", false, false
}
