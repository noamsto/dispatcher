// Package acceptance reads the notation of a task doc's acceptance list: an
// item that names a command and its outcome is one `crew verify` can run, and
// an item marked `(manual: <reason>)` is one only a dispatcher waiver settles.
package acceptance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/ledger"
)

// Kind is how an acceptance item is settled.
type Kind int

const (
	KindFree     Kind = iota // judged by the worker's own ledger entry
	KindRunnable             // checked by running Cmd
	KindManual               // settled by a dispatcher waiver
)

func (k Kind) String() string {
	switch k {
	case KindRunnable:
		return "runnable"
	case KindManual:
		return "manual"
	case KindFree:
		return "free"
	}
	return "free"
}

// Expect is what a runnable item's command must do. A nil Exit accepts any
// exit status.
type Expect struct {
	Exit  *int
	Empty bool
}

func (e Expect) String() string {
	var parts []string
	if e.Empty {
		parts = append(parts, "empty")
	}
	if e.Exit != nil {
		parts = append(parts, "exit "+strconv.Itoa(*e.Exit))
	}
	return strings.Join(parts, ", ")
}

// Item is one acceptance list entry. Text is the entry after its list marker.
// Extra marks a runnable item whose text asks for more than its command's
// outcome, so a verify pass alone does not settle it.
type Item struct {
	ID, Text string
	Kind     Kind
	Cmd      string
	Expect   Expect
	Reason   string
	Extra    bool
}

var (
	checkboxRe = regexp.MustCompile(`^\s*\[[ xX]\]\s*`)
	idRe       = regexp.MustCompile(`^[*_]*([A-Za-z]+[0-9]+(?:[A-Za-z0-9_]*[A-Za-z0-9])?)[*_]*:?`)
	manualRe   = regexp.MustCompile(`^\s*\(manual:([^)]*)\)`)
	spanRe     = regexp.MustCompile("^\\s*`([^`]+)`")
	verbRe     = regexp.MustCompile(`(?i)^\s*(?:(passes|succeeds|is clean)\b|exits\s+([0-9]+)\b|(prints nothing)(?:\s*\(exit\s+([0-9]+)\)|\b))`)
	tailRe     = regexp.MustCompile(`^[\s.,;:]*$`)
)

// Parse classifies every item of the doc's acceptance list, in list order.
func Parse(doc string) []Item {
	var out []Item
	cont := ledger.AcceptContinued(doc)
	for i, text := range ledger.AcceptItems(doc) {
		it := parseItem(text)
		if it.Kind == KindRunnable && cont[i] {
			it.Extra = true
		}
		out = append(out, it)
	}
	return out
}

func parseItem(text string) Item {
	it := Item{Text: text}
	rest := checkboxRe.ReplaceAllString(text, "")
	m := idRe.FindStringSubmatch(rest)
	if m == nil {
		return it
	}
	it.ID = m[1]
	rest = rest[len(m[0]):]
	if mm := manualRe.FindStringSubmatch(rest); mm != nil {
		if reason := strings.TrimSpace(mm[1]); reason != "" {
			it.Kind, it.Reason = KindManual, reason
		}
		return it
	}
	if ledger.IsCI(text) {
		return it
	}
	sp := spanRe.FindStringSubmatch(rest)
	if sp == nil {
		return it
	}
	cmd := strings.TrimSpace(sp[1])
	v := verbRe.FindStringSubmatch(rest[len(sp[0]):])
	if cmd == "" || v == nil {
		return it
	}
	extra := !tailRe.MatchString(rest[len(sp[0])+len(v[0]):])
	exit := 0
	switch {
	case v[2] != "":
		n, err := strconv.Atoi(v[2])
		if err != nil {
			return it
		}
		exit = n
	case v[3] != "":
		it.Expect.Empty = true
		if v[4] == "" {
			it.Kind, it.Cmd, it.Extra = KindRunnable, cmd, extra
			return it
		}
		n, err := strconv.Atoi(v[4])
		if err != nil {
			return it
		}
		exit = n
	}
	it.Kind, it.Cmd, it.Extra = KindRunnable, cmd, extra
	it.Expect.Exit = &exit
	return it
}

// Runnable are the items `crew verify` runs, in list order.
func Runnable(items []Item) []Item { return only(items, KindRunnable) }

// Manual are the items a dispatcher waiver settles, in list order.
func Manual(items []Item) []Item { return only(items, KindManual) }

func only(items []Item, k Kind) []Item {
	var out []Item
	for _, it := range items {
		if it.Kind == k {
			out = append(out, it)
		}
	}
	return out
}

// VerifiedIDs are the ids a passing `crew verify` run settles on its own: those
// of runnable items without Extra, less any id another item also carries, since
// the ledger cannot tell which of the two an entry names.
func VerifiedIDs(items []Item) []string {
	settled := func(it Item) bool { return it.Kind == KindRunnable && !it.Extra }
	var out []string
	for _, it := range items {
		if !settled(it) || slices.ContainsFunc(items, func(o Item) bool { return !settled(o) && strings.EqualFold(o.ID, it.ID) }) {
			continue
		}
		out = append(out, it.ID)
	}
	return out
}

// ItemsHash fingerprints the runnable and manual items, so edits to the rest of
// the doc leave it unchanged. Extra joins the fingerprint only when set, so a
// doc without it keeps the hash it had before Extra existed.
func ItemsHash(items []Item) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, it := range items {
		if it.Kind == KindFree {
			continue
		}
		if it.Extra {
			_ = enc.Encode(struct {
				ID, Kind, Cmd, Expect string
				Extra                 bool
			}{it.ID, it.Kind.String(), it.Cmd, it.Expect.String(), true})
			continue
		}
		_ = enc.Encode(struct{ ID, Kind, Cmd, Expect string }{it.ID, it.Kind.String(), it.Cmd, it.Expect.String()})
	}
	return hex.EncodeToString(h.Sum(nil))
}
