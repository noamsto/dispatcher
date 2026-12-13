// Package ledger is the acceptance-ledger gate of `crew status <from> pr_open`
// for an implement task (adapters/core/crew.sh's status arm): the ledger's form,
// the empty-detail rule, the CI-evidence rule, the dispatcher-waiver rule and
// the coverage rule (every entry of the doc's list named in the ledger).
//
// The arm's form test and item scan are Oniguruma regexes with recursion
// (`\g<b>`) and look-ahead, which neither RE2 nor gojq can run, so the grammar
// is hand-parsed here; testdata/ holds the arm's three jq programs verbatim, the
// oracle the differential test runs. Refusing less often than the arm is a
// regression. Known differences, each refusing more or unreachable unless noted:
//   - Oniguruma's retry limit fails a pathological but well-formed ledger, which
//     the arm then refuses; the parser here has no limit.
//   - Oniguruma caps `\g<b>` call nesting at 20 levels: an evidence group (or,
//     under `waived(dispatcher`, a group inside it) holding parens nested deeper
//     than maxGroupDepth is no item, as in the arm. The count is the group's own
//     height, so `pass(` + 19 inner pairs conforms and 20 does not.
//   - an id run through `awk -v` that unescapes to invalid UTF-8 (`\xff`) is
//     compared as U+FFFD runes, and awk's warning about an unknown escape is not
//     printed.
//   - a ledger detail holding invalid UTF-8 is refused outright, where jq repairs
//     it to U+FFFD and may accept; a bus line or the crew or session argument
//     holding it stops the waiver from counting, where jq repairs it and may match.
//   - a matching row whose body text exceeds 1 MiB, or whose line does when Go
//     cannot stringify its body, and any unreadable line over 1 MiB stop any
//     waiver from counting, since jq can abort on them.
//   - [:alnum:] follows each engine's Unicode tables: glibc 2.42's (bash's =~)
//     are Unicode 16, Go's 15, and gawk's regex lags both. The CI test uses Go's
//     narrower class and the run-evidence boundary also counts every mark and
//     unassigned code point as alnum, so both refuse more (TestAlnumAgainstGlibc).
//     The id lookup's next-character test cannot know gawk's class, so an id
//     followed by a character outside the plain letters and digits both engines
//     share is read both ways: the item is CI if the entry or the number or
//     position fallback names CI, so the lookup refuses at least as often.
package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Input is what the arm reads for the gate.
type Input struct {
	From       string   // the worker session id ($from)
	Crew       string   // crew id
	Detail     string   // the pr_open detail ($3)
	TaskDoc    string   // WORKER_TASK.md content
	TaskDocErr bool     // WORKER_TASK.md exists but could not be read
	Log        []string // raw bus lines; nil when the log file does not exist
	Verified   []string // ids `crew verify` covers: exempt from coverage and the empty-detail rule
	Manual     []string // ids only a dispatcher waiver settles: a pass item naming one is refused
}

const hint = `every acceptance ledger item must read <id> pass(<evidence>) or <id> waived(dispatcher), e.g. "AC1 pass(bats 12/12); AC2 waived(dispatcher)", with any note inside those parentheses; pending, not run, skipped, n/a, partial, or a note after the parentheses is refused. An item you cannot run is not a pass: post blocked "acceptance: <item> — <why>" and await the dispatcher, who alone waives it.`

// Check returns the arm's stderr refusal line without its newline, or "" when
// the ledger passes. The arm's two jq-failure lines are unreachable here.
func Check(in Input) string {
	refuse := func(reason string) string { return "crew: refusing pr_open for " + in.From + " — " + reason }
	// An unreadable doc fails grep quietly, which reads as no list.
	hasList := !in.TaskDocErr && hasAcceptanceList(in.TaskDoc)
	if !utf8.ValidString(in.Detail) || !conforms(in.Detail) {
		if hasList {
			return refuse(hint)
		}
		return refuse(`this task doc has no acceptance list (no heading, bold, or line-start spelling of Acceptance), so an empty detail is the correct pr_open: crew status "$CREW_WORKER_ID" pr_open "" <url>. Do not invent a pass(...) item. (` + hint + ")")
	}
	if blank(in.Detail) && hasList && unverified(in) {
		return refuse("the task doc has an acceptance list, so the pr_open detail must carry its ledger: " + hint)
	}
	if in.TaskDocErr {
		return refuse("could not read the task doc's acceptance list")
	}
	entries := AcceptItems(in.TaskDoc)
	idx := 0
	var ids, waived []string
	for _, it := range items(in.Detail) {
		// The arm reads jq's `id<US>kind<US>ev` lines back with IFS=$'\x1f', so a
		// US inside the id shifts the fields.
		iid, ikind, iev := readFields(it.id + "\x1f" + it.kind + "\x1f" + it.ev)
		if ikind == "" {
			continue
		}
		iid = strings.TrimSuffix(iid, ":")
		idx++
		ids = append(ids, iid)
		if ikind == "pass" {
			if m, ok := manualFor(in.Manual, entries, iid, idx); ok {
				return refuse("acceptance item '" + m + "' is manual: it needs " + m + " waived(dispatcher) and a dispatcher waiver on the bus, not a self-reported pass")
			}
			isCI := ciRe.MatchString(iev) || slices.ContainsFunc(entriesFor(entries, iid, idx), ciRe.MatchString)
			if isCI && !runRe.MatchString(iev) {
				return refuse("acceptance item '" + orDefault(iid, "?") + "' is a CI item, so its pass(...) must carry a CI run id or an actions/runs/<id> URL (for the PR's current head); a local gate (pre-push, bats-affected, shellcheck, nix flake check) is never CI evidence. If CI has not finished, wait for it, or block and ask the dispatcher to waive the item.")
			}
			continue
		}
		if iid == "" {
			return refuse("a waived(dispatcher) item needs its acceptance id (e.g. AC3 waived(dispatcher)) so the dispatcher's waiver can name it.")
		}
		if in.Log != nil && Waived(in.Log, in.Crew, in.From, iid) {
			waived = append(waived, iid)
			continue
		}
		return refuse("waived(dispatcher) needs a dispatcher waiver on the bus: a crew reply to this session (" + in.From + ") that names the item ('" + iid + `') in a waive phrase, e.g. "waive ` + iid + `"; a negation ("will not waive") does not count (a reply sent to an earlier session does not carry over). Block and ask the dispatcher to waive the item; do not write the waiver yourself.`)
	}
	// Coverage below can excuse an unnamed entry (an id-less doc), so a manual
	// item is held to its own waiver here.
	for _, m := range in.Manual {
		if !inIDs(waived, m) {
			return refuse("acceptance item '" + m + "' is manual: it needs " + m + " waived(dispatcher) and a dispatcher waiver on the bus, not a self-reported pass")
		}
	}
	if hasList {
		missing := slices.DeleteFunc(missingEntries(entries, ids), func(id string) bool { return inIDs(in.Verified, id) })
		if len(missing) > 0 {
			q := make([]string, len(missing))
			for i, id := range missing {
				q[i] = "'" + id + "'"
			}
			return refuse("acceptance item(s) " + strings.Join(q, ", ") + " missing from the ledger: " + missingHint)
		}
	}
	return ""
}

// inIDs reports whether id is in set, ignoring case.
func inIDs(set []string, id string) bool {
	return slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(s, id) })
}

// manualFor is the manual id a pass item names, if any: the item's own id, or
// the name of an entry it resolves to the way coverage does — by entriesFor or
// by a run id spanning it.
func manualFor(manual, entries []string, iid string, idx int) (string, bool) {
	if len(manual) == 0 {
		return "", false
	}
	if inIDs(manual, iid) {
		return iid, true
	}
	for _, e := range entriesFor(entries, iid, idx) {
		if name := entryName(e); inIDs(manual, name) {
			return name, true
		}
	}
	run := idRunRe.FindStringSubmatch(awkUnescape(iid))
	if run == nil {
		return "", false
	}
	for _, e := range entries {
		if name := entryName(e); spanned(run, name) && inIDs(manual, name) {
			return name, true
		}
	}
	return "", false
}

func entryName(e string) string {
	return entryNameRe.FindString(strings.TrimLeft(checkboxRe.ReplaceAllString(e, ""), "*_"))
}

// checkboxRe is the `[ ]`/`[x]` a task-list entry may open with.
var checkboxRe = regexp.MustCompile(`^\s*\[[ xX]\]\s*`)

// unverified reports whether the list holds an entry crew verify does not
// cover. An empty list, or one with an id-less entry, counts as unverified.
func unverified(in Input) bool {
	if len(in.Verified) == 0 {
		return true
	}
	entries := AcceptItems(in.TaskDoc)
	if len(entries) == 0 {
		return true
	}
	return slices.ContainsFunc(entries, func(e string) bool {
		return !inIDs(in.Verified, entryName(e))
	})
}

const missingHint = `every acceptance item needs <id> pass(<evidence>) or <id> waived(dispatcher); an item you cannot run is not a pass — block and ask the dispatcher to waive it.`

// entryIDRe is an acceptance entry's id: the letters-then-digits run it starts
// with, which is the token a worker names it by in the ledger (`AC1`). An entry
// without one leaves the doc uncheckable.
var entryIDRe = regexp.MustCompile(`^[A-Za-z]+[0-9]+`)

// entryNameRe is that id plus any suffix run onto it (`AC5a`, `E2E`): the token
// a worker has to post, so it is the one a refusal quotes.
var entryNameRe = regexp.MustCompile(`^[A-Za-z]+[0-9]+[A-Za-z0-9_]*`)

// idRunRe splits a run id, the `AC1-3` spelling one item may stand in for a run
// of consecutive ids, into its letters and the two numbers it spans. idNumRe
// splits an acceptance id the same way.
var (
	idRunRe = regexp.MustCompile(`^([A-Za-z]+)([0-9]+)-([0-9]+)$`)
	idNumRe = regexp.MustCompile(`^([A-Za-z]+)([0-9]+)$`)
)

// spanned reports whether a run id names an entry id: the run's letters,
// ignoring case, and a number the run covers. A reversed or overflowing run
// names nothing.
func spanned(run []string, name string) bool {
	num := idNumRe.FindStringSubmatch(name)
	if num == nil || asciiLower(run[1]) != asciiLower(num[1]) {
		return false
	}
	lo, err := strconv.Atoi(run[2])
	if err != nil {
		return false
	}
	hi, err := strconv.Atoi(run[3])
	if err != nil {
		return false
	}
	at, err := strconv.Atoi(num[2])
	if err != nil {
		return false
	}
	return lo <= at && at <= hi
}

// missingEntries are the doc entries no item names, in doc order with the doc's
// own spelling. An item names an entry through entriesFor, the same lookup the
// CI rule uses — by id, by the number in the id, or, for an id-less item, by its
// position — plus the run id that lookup does not know. A doc with an entry that
// carries no id has no id a worker could name it by, so nothing is missing.
func missingEntries(entries, ids []string) []string {
	names := make([]string, len(entries))
	indexes := make(map[string][]int, len(entries))
	for i, e := range entries {
		text := strings.TrimLeft(checkboxRe.ReplaceAllString(e, ""), "*_")
		if !entryIDRe.MatchString(text) {
			return nil
		}
		names[i] = entryNameRe.FindString(text)
		indexes[e] = append(indexes[e], i)
	}
	covered := make([]bool, len(entries))
	for j, id := range ids {
		for _, e := range entriesFor(entries, id, j+1) {
			for _, i := range indexes[e] {
				covered[i] = true
			}
		}
		if run := idRunRe.FindStringSubmatch(awkUnescape(id)); run != nil {
			for i, name := range names {
				if spanned(run, name) {
					covered[i] = true
				}
			}
		}
	}
	var missing []string
	for i, name := range names {
		if !covered[i] {
			missing = append(missing, name)
		}
	}
	return missing
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// readFields is `IFS=$'\x1f' read -r iid ikind iev`: the last variable takes the
// rest of the line less one trailing separator.
func readFields(line string) (string, string, string) {
	f := strings.SplitN(line, "\x1f", 3)
	for len(f) < 3 {
		f = append(f, "")
	}
	return f[0], f[1], strings.TrimSuffix(f[2], "\x1f")
}

// posixClasses maps the arm's POSIX classes onto glibc's C.UTF-8 (the arm's
// runtime); RE2's own classes are ASCII only. [:unassigned:] is no POSIX class:
// it names the code points Go's Unicode tables leave unassigned.
var posixClasses = strings.NewReplacer(
	"[:space:]", `\t\n\v\f\r \x{1680}\x{2000}-\x{2006}\x{2008}-\x{200A}\x{2028}\x{2029}\x{205F}\x{3000}`,
	"[:alnum:]", `\p{L}\p{Nd}\p{Nl}`+classBody(spansOf(unicode.Other_Alphabetic)),
	// Go's unicode.C takes the unassigned code points too, so the C subcategories are named.
	"[:unassigned:]", classBody(complement(spansOf(unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs))),
)

// glibcAlnum is glibc's [:alnum:], Unicode's Alphabetic plus Nd, as far as Go's
// Unicode 15 tables know it. glibc 2.42 is Unicode 16, so its class is wider:
// later-assigned letters and marks made Alphabetic since. A regex that would
// accept more on a wider class (runRe's boundary) adds every mark and
// unassigned code point instead, so each side refuses at least as often.
func glibcAlnum(r rune) bool {
	return unicode.In(r, unicode.L, unicode.Nd, unicode.Nl, unicode.Other_Alphabetic)
}

type span struct{ lo, hi rune }

// spansOf is the tables' code points as sorted, merged ranges.
func spansOf(tables ...*unicode.RangeTable) []span {
	var all []span
	add := func(lo, hi, stride rune) {
		if stride == 1 {
			all = append(all, span{lo, hi})
			return
		}
		for r := lo; r <= hi; r += stride {
			all = append(all, span{r, r})
		}
	}
	for _, t := range tables {
		for _, r := range t.R16 {
			add(rune(r.Lo), rune(r.Hi), rune(r.Stride))
		}
		for _, r := range t.R32 {
			add(rune(r.Lo), rune(r.Hi), rune(r.Stride))
		}
	}
	slices.SortFunc(all, func(a, b span) int { return int(a.lo - b.lo) })
	var out []span
	for _, s := range all {
		if n := len(out); n > 0 && s.lo <= out[n-1].hi+1 {
			out[n-1].hi = max(out[n-1].hi, s.hi)
			continue
		}
		out = append(out, s)
	}
	return out
}

// complement is every code point outside the sorted, merged spans.
func complement(spans []span) []span {
	var out []span
	next := rune(0)
	for _, s := range spans {
		if s.lo > next {
			out = append(out, span{next, s.lo - 1})
		}
		next = s.hi + 1
	}
	if next <= unicode.MaxRune {
		out = append(out, span{next, unicode.MaxRune})
	}
	return out
}

func classBody(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		fmt.Fprintf(&b, `\x{%X}`, s.lo)
		if s.hi > s.lo {
			fmt.Fprintf(&b, `-\x{%X}`, s.hi)
		}
	}
	return b.String()
}

func posix(pattern string) *regexp.Regexp {
	return regexp.MustCompile(posixClasses.Replace(pattern))
}

var (
	// grep -Eqi's acceptance_re; none of its letters has a non-ASCII fold.
	acceptanceRe = posix(`(?i)^[[:space:]]*(#{2,}[[:space:]]+[*_]{0,2}acceptance|[*_]{1,2}acceptance|acceptance:)`)

	// The accept_items awk program's patterns; the tolower ones run on
	// strings.ToLower text, since (?i) would also fold ſ into the s of "scope".
	awkFence   = posix("^[[:space:]]*(```|~~~)")
	awkOn      = posix(`^[[:space:]]*(##+[[:space:]]+[*_]*acceptance|[*_][*_]?acceptance|acceptance:)`)
	awkHeading = posix(`^[[:space:]]*#+[[:space:]]`)
	awkOff     = posix(`^[[:space:]]*[*_]+out[ -]of[ -]scope`)
	awkItem    = posix(`^([-*+]|[0-9]+[.)])[[:space:]]+`)

	ciRe  = posix(`(^|[^-[:alnum:]_])CI([^[:alnum:]_]|$)`)
	runRe = posix(`actions/runs/[0-9]+|(^|[^[:alnum:]\p{M}[:unassigned:]_-])[Rr]un([ _-]?[Ii][Dd])?[ :#=]*[0-9]{6,}`)
	numRe = regexp.MustCompile(`^([Aa][Cc][-_]?)?0*([1-9][0-9]*)$`)
)

func hasAcceptanceList(doc string) bool {
	for line := range strings.SplitSeq(doc, "\n") {
		if acceptanceRe.MatchString(line) {
			return true
		}
	}
	return false
}

// blank is `[ -z "${d//[[:space:]]/}" ]`: glibc's space class, so a lone NBSP
// (Oniguruma \s, hence a conforming ledger) is not blank.
func blank(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return !GlibcSpace(r) }) < 0
}

// GlibcSpace is glibc's [:space:] in C.UTF-8, the multibyte class GNU sed and
// bash match: Unicode White_Space less the no-break spaces (U+00A0, U+2007,
// U+202F) and U+0085.
func GlibcSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r == ' ', r == 0x1680, r >= 0x2000 && r <= 0x2006,
		r >= 0x2008 && r <= 0x200A, r == 0x2028, r == 0x2029, r == 0x205F, r == 0x3000:
		return true
	}
	return false
}

// AcceptItems is the arm's awk program: the list items under the acceptance
// heading, outside fenced code, until the next heading or an out-of-scope line,
// with the list marker stripped.
func AcceptItems(doc string) []string {
	out, _ := acceptEntries(doc)
	return out
}

// AcceptContinued reports, per AcceptItems entry, whether a non-blank line that
// is not itself an item (a wrapped line, an indented sub-bullet, a fence
// opener) follows it before the next item or heading: text the entry's first
// line omits. After a blank line only an indented line continues the entry; an
// unindented one closes it.
func AcceptContinued(doc string) []bool {
	_, cont := acceptEntries(doc)
	return cont
}

func acceptEntries(doc string) (items []string, cont []bool) {
	fence, on, open, gap := false, false, false, false
	// continues marks the open entry continued by a non-item line, or closes
	// it when an unindented line follows a blank one.
	continues := func(line string) {
		if gap && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			open = false
			return
		}
		cont[len(cont)-1], gap = true, false
	}
	for line := range strings.SplitSeq(doc, "\n") {
		if awkFence.MatchString(line) {
			if !fence && on && open {
				continues(line)
			}
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		lower := strings.ToLower(line)
		if awkOn.MatchString(lower) {
			on, open = true, false
			continue
		}
		if on && awkHeading.MatchString(line) {
			on = false
		}
		if on && awkOff.MatchString(lower) {
			on = false
		}
		if !on {
			open = false
			continue
		}
		if loc := awkItem.FindStringIndex(line); loc != nil {
			items, cont, open, gap = append(items, line[loc[1]:]), append(cont, false), true, false
			continue
		}
		if !open {
			continue
		}
		if blank(line) {
			gap = true
			continue
		}
		continues(line)
	}
	return items, cont
}

// IsCI reports whether an acceptance text names CI, the test the CI-evidence
// rule applies.
func IsCI(s string) bool { return ciRe.MatchString(s) }

// entriesFor is the task-doc entries a pass item may name: by id, else by the
// id's number, else by ledger position — the number and position lookups only
// for an empty id or one shaped like `AC-02`.
func entriesFor(entries []string, iid string, idx int) []string {
	var cands []string
	if iid != "" {
		var found bool
		if cands, found = entryByID(entries, awkUnescape(iid)); found {
			return cands
		}
	}
	n := idx
	if iid != "" {
		m := numRe.FindStringSubmatch(iid)
		if m == nil {
			return cands
		}
		var err error
		if n, err = strconv.Atoi(m[2]); err != nil {
			return cands
		}
	}
	if n < 1 || n > len(entries) {
		return cands
	}
	return append(cands, entries[n-1])
}

// entryByID is the lookup awk: the first entry whose text, less leading `*`/`_`,
// starts with the id case-insensitively and is not followed by [[:alnum:]_.].
// gawk's [:alnum:] lags Go's tables, so an entry whose next character is alnum
// to Go but not surely to gawk may be awk's match or be skipped: each such entry
// is a candidate along with the search past it, found reporting whether that
// search ended on an entry.
func entryByID(entries []string, id string) (cands []string, found bool) {
	idr := lowerRunes(id)
	for _, e := range entries {
		t := []rune(strings.TrimLeft(e, "*_"))
		if len(t) < len(idr) || !slices.Equal(lowerRunes(string(t[:len(idr)])), idr) {
			continue
		}
		if len(t) == len(idr) {
			return append(cands, e), true
		}
		next := t[len(idr)]
		switch {
		case next == '_' || next == '.' || gawkAlnum(next):
		case glibcAlnum(next):
			cands = append(cands, e)
		default:
			return append(cands, e), true
		}
	}
	return cands, false
}

// gawkAlnum is the part of glibcAlnum that gawk's [:alnum:] surely takes: the
// Basic Multilingual Plane's letters and digits. The marks Other_Alphabetic adds
// and the supplementary planes are where gawk's older tables leave gaps.
func gawkAlnum(r rune) bool {
	return r <= 0xFFFF && unicode.In(r, unicode.L, unicode.Nd, unicode.Nl)
}

func lowerRunes(s string) []rune {
	rs := []rune(s)
	for i, r := range rs {
		rs[i] = unicode.ToLower(r)
	}
	return rs
}

// awkUnescape is gawk's processing of a `-v id=…` value: string-literal
// escapes, octal up to three digits and hex up to two, and an unknown escape
// drops its backslash.
func awkUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 == len(s) {
			b = append(b, c)
			continue
		}
		i++
		c = s[i]
		switch c {
		case 'a':
			b = append(b, '\a')
		case 'b':
			b = append(b, '\b')
		case 'f':
			b = append(b, '\f')
		case 'n':
			b = append(b, '\n')
		case 'r':
			b = append(b, '\r')
		case 't':
			b = append(b, '\t')
		case 'v':
			b = append(b, '\v')
		case '0', '1', '2', '3', '4', '5', '6', '7':
			v := 0
			j := i
			for ; j < len(s) && j < i+3 && s[j] >= '0' && s[j] <= '7'; j++ {
				v = v*8 + int(s[j]-'0')
			}
			b = append(b, byte(v))
			i = j - 1
		case 'x':
			v, j := 0, i+1
			for ; j < len(s) && j < i+3; j++ {
				d, ok := hexDigit(s[j])
				if !ok {
					break
				}
				v = v*16 + d
			}
			if j == i+1 {
				b = append(b, 'x')
				continue
			}
			b = append(b, byte(v))
			i = j - 1
		default:
			b = append(b, c)
		}
	}
	return string(b)
}

func hexDigit(c byte) (int, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0'), true
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10, true
	}
	return 0, false
}

// item is one ledger item as the arm's items jq program emits it: the raw id
// (trailing colon kept), the kind, and the evidence group with \n \r \x1f
// turned to spaces. A waived item's ev is the last `\g<b>` call's capture.
type item struct{ id, kind, ev string }

// text is a detail with the tables the grammar needs to stay linear: every
// position's matching paren, id-run end, whitespace-run end and the position
// where `(?:[^()]|\g<b>)*` stops.
type text struct {
	rs    []rune
	close []int // index of the ')' matching each '(', -1 when none
	idEnd []int // end of the [^\s;,()]+ run starting at i
	wsEnd []int // end of the \s* run starting at i
	stop  []int // first ')' or unmatched '(' at or after i, skipping balanced groups
	depth []int // height of the group opening at each matched '(' (1 for a leaf)
}

// maxGroupDepth is how deep Oniguruma lets `\g<b>` nest: a group of height 21
// fails to match.
const maxGroupDepth = 20

// scan reads d as jq's --arg does, except that invalid UTF-8 becomes one U+FFFD
// per byte where jq folds a truncated sequence into one, which Check never lets
// reach it; Oniguruma's \s is Unicode White_Space, which is unicode.IsSpace.
func scan(d string) *text {
	rs := []rune(d)
	n := len(rs)
	t := &text{rs: rs, close: make([]int, n), idEnd: make([]int, n+1), wsEnd: make([]int, n+1), stop: make([]int, n+1), depth: make([]int, n)}
	var open, kids []int // kids[k]: tallest group closed directly inside open[k]
	for i, r := range rs {
		t.close[i] = -1
		switch r {
		case '(':
			open = append(open, i)
			kids = append(kids, 0)
		case ')':
			if len(open) > 0 {
				o, h := open[len(open)-1], kids[len(kids)-1]+1
				t.close[o], t.depth[o] = i, h
				open, kids = open[:len(open)-1], kids[:len(kids)-1]
				if len(kids) > 0 {
					kids[len(kids)-1] = max(kids[len(kids)-1], h)
				}
			}
		}
	}
	t.idEnd[n], t.wsEnd[n], t.stop[n] = n, n, n
	for i := n - 1; i >= 0; i-- {
		r := rs[i]
		t.idEnd[i], t.wsEnd[i] = i, i
		if unicode.IsSpace(r) {
			t.wsEnd[i] = t.wsEnd[i+1]
		} else if r != ';' && r != ',' && r != '(' && r != ')' {
			t.idEnd[i] = t.idEnd[i+1]
		}
		switch {
		case r == ')', r == '(' && t.close[i] < 0:
			t.stop[i] = i
		case r == '(':
			t.stop[i] = t.stop[t.close[i]+1]
		default:
			t.stop[i] = t.stop[i+1]
		}
	}
	return t
}

// atEnd is Oniguruma's `$`: end of text, or before a final newline.
func (t *text) atEnd(p int) bool {
	n := len(t.rs)
	return p == n || p == n-1 && t.rs[p] == '\n'
}

// item matches ITEM at i: `(?:[^\s;,()]+\s+)?(?:pass…|waived…)`. The optional id
// is tried first and can only be the whole run (a shorter one is not followed by
// \s), and an id followed by \s leaves no keyword at i, so at most one of the
// two succeeds and the match end is unique.
func (t *text) item(i int) (item, int, bool) {
	if j := t.idEnd[i]; j > i && j < len(t.rs) && unicode.IsSpace(t.rs[j]) {
		if it, end, ok := t.keyword(t.wsEnd[j]); ok {
			it.id = string(t.rs[i:j])
			return it, end, true
		}
	}
	return t.keyword(i)
}

func (t *text) keyword(i int) (item, int, bool) {
	rs, n := t.rs, len(t.rs)
	if j, ok := t.fold(i, "pass"); ok && j < n && rs[j] == '(' {
		// (?=\(\s*[^\s)]) then the balanced group.
		if k := t.wsEnd[j+1]; k == n || rs[k] == ')' || t.close[j] < 0 || t.depth[j] > maxGroupDepth {
			return item{}, 0, false
		}
		end := t.close[j] + 1
		return item{kind: "pass", ev: evidence(rs[j:end])}, end, true
	}
	j, ok := t.fold(i, "waived")
	if !ok || j == n || rs[j] != '(' {
		return item{}, 0, false
	}
	k, ok := t.fold(j+1, "dispatcher")
	switch {
	case !ok || k == n:
		return item{}, 0, false
	case rs[k] == ')':
		return item{kind: "waived"}, k + 1, true
	case rs[k] != ':' && rs[k] != ';' && rs[k] != ',' && !unicode.IsSpace(rs[k]):
		return item{}, 0, false
	}
	s := t.stop[k+1]
	if s == n || rs[s] != ')' {
		return item{}, 0, false
	}
	it := item{kind: "waived"}
	for p := k + 1; p < s; p++ {
		if rs[p] == '(' {
			if t.depth[p] > maxGroupDepth {
				return item{}, 0, false
			}
			it.ev = evidence(rs[p : t.close[p]+1])
			p = t.close[p]
		}
	}
	return it, s + 1, true
}

func evidence(rs []rune) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\x1f' {
			return ' '
		}
		return r
	}, string(rs))
}

// fold matches an ASCII keyword at i under Oniguruma's "i" flag: each rune's
// simple case-fold orbit (so ſ is an s), plus the one multi-rune fold a keyword
// can spell, ß/ẞ for "ss".
func (t *text) fold(i int, kw string) (int, bool) {
	for j := 0; j < len(kw); {
		if i == len(t.rs) {
			return 0, false
		}
		r := t.rs[i]
		if strings.HasPrefix(kw[j:], "ss") && (r == 'ß' || r == 'ẞ') {
			i, j = i+1, j+2
			continue
		}
		if !foldEq(r, rune(kw[j])) {
			return 0, false
		}
		i, j = i+1, j+1
	}
	return i, true
}

func foldEq(r, k rune) bool {
	for f := k; ; {
		if f == r {
			return true
		}
		if f = unicode.SimpleFold(f); f == k {
			return false
		}
	}
}

// conforms is the form test `^\s*(?:ITEM(?:\s*[;,]\s*|\s+|\s*[;.]?\s*$))*$`
// (case-insensitive). Every separator ends either inside whitespace, where no
// item starts, or at its longest end, so following only the longest end of the
// one live separator is exact and the walk is linear.
func conforms(d string) bool {
	t := scan(d)
	n := len(t.rs)
	p := t.wsEnd[0]
	for !t.atEnd(p) {
		_, e, ok := t.item(p)
		if !ok {
			return false
		}
		q := t.wsEnd[e]
		if t.atEnd(q) || q < n && (t.rs[q] == ';' || t.rs[q] == '.') && t.atEnd(t.wsEnd[q+1]) {
			return true
		}
		switch {
		case q < n && (t.rs[q] == ';' || t.rs[q] == ','):
			p = t.wsEnd[q+1]
		case q > e:
			p = q
		default:
			return false
		}
	}
	return true
}

// items is `match(ITEM; "gi")`: a leftmost, non-overlapping scan.
func items(d string) []item {
	t := scan(d)
	var out []item
	for i := 0; i < len(t.rs); {
		it, end, ok := t.item(i)
		if !ok {
			i++
			continue
		}
		out = append(out, it)
		i = end
	}
	return out
}

// maxBody bounds a matching row's body text, and any line Go cannot read or
// stringify: Oniguruma's retry limit aborts the whole jq program on a long
// enough clause (about 10M chars), and 1 MiB stays below that even after
// tostring grows a line up to 6x (DEL prints as \u007f).
const maxBody = 1 << 20

// Waived is the arm's waiver jq program: a `msg` from dispatcher:<crew> to this
// exact session whose body (ASCII-lowercased, split into clauses) has a clause
// with a waive word, the id as a token, and no negation before a waive word.
// An argument holding invalid UTF-8 never waives: jq repairs it, folding a
// truncated sequence into one U+FFFD, and refusing is the fail-safe side.
func Waived(log []string, crew, from, id string) bool {
	if !utf8.ValidString(crew) || !utf8.ValidString(from) || !utf8.ValidString(id) {
		return false
	}
	ide := []rune(asciiLower(id))
	// jq can abort on an oversize row after an earlier waiver, so no early return.
	found := false
	for _, line := range log {
		row, ok := decodeRow(line)
		if !ok {
			if len(line) > maxBody {
				return false
			}
			continue
		}
		if !field(row, "crew_id", crew) || !field(row, "kind", "msg") || !field(row, "from", "dispatcher:"+crew) || !field(row, "to", from) {
			continue
		}
		text, ok := body(row)
		if !ok && len(line) > maxBody || len(text) > maxBody {
			return false
		}
		for _, c := range clauses([]rune(asciiLower(text))) {
			if waiveWord(c) && !negated(c) && hasToken(c, ide) {
				found = true
			}
		}
	}
	return found
}

// decodeRow is a log line holding exactly one JSON object, as jq reads it
// (last duplicate key wins, a leading BOM skipped); a line holding invalid UTF-8
// is refused, as jq would repair it.
func decodeRow(line string) (map[string]json.RawMessage, bool) {
	line = strings.TrimPrefix(line, "\xef\xbb\xbf")
	if !utf8.ValidString(line) || jqRefuses(line) {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(line))
	var row map[string]json.RawMessage
	if dec.Decode(&row) != nil || row == nil {
		return nil, false
	}
	return row, dec.Decode(new(json.RawMessage)) == io.EOF
}

// jqRefuses is what jq's parser rejects that encoding/json accepts: a high
// surrogate escape not followed by a low one, and nesting past jq's 10000 stack
// slots (an array takes one, an object two).
func jqRefuses(line string) bool {
	const maxDepth = 10000
	var stack []int
	depth := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '[', '{':
			if depth >= maxDepth {
				return true
			}
			cost := 1
			if line[i] == '{' {
				cost = 2
			}
			stack = append(stack, cost)
			depth += cost
		case ']', '}':
			if len(stack) == 0 {
				return false
			}
			depth -= stack[len(stack)-1]
			stack = stack[:len(stack)-1]
		case '"':
			for i++; i < len(line) && line[i] != '"'; i++ {
				if line[i] != '\\' {
					continue
				}
				i++
				if i >= len(line) || line[i] != 'u' {
					continue
				}
				hi, ok := hex4(line, i+1)
				if !ok || hi < 0xd800 || hi > 0xdbff {
					continue
				}
				lo, ok := hex4(line, i+7)
				if !ok || line[i+5] != '\\' || line[i+6] != 'u' || lo < 0xdc00 || lo > 0xdfff {
					return true
				}
			}
		}
	}
	return false
}

func hex4(s string, at int) (int, bool) {
	if at+4 > len(s) {
		return 0, false
	}
	n, err := strconv.ParseUint(s[at:at+4], 16, 16)
	return int(n), err == nil
}

func field(row map[string]json.RawMessage, key, want string) bool {
	raw := row[key]
	var s string
	return len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil && s == want
}

// body is `(.body // "") | tostring`: a non-string is its compact JSON text;
// false when tostring fails, where jq's text is unknown.
func body(row map[string]json.RawMessage) (string, bool) {
	raw := row["body"]
	if s := string(raw); s == "" || s == "null" || s == "false" {
		return "", true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	text, err := tostring(raw)
	return text, err == nil
}

// tostring is jq's compact text of a decoded value: key order and number
// literals in decNumber form, strings re-encoded the way jq prints them.
func tostring(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out strings.Builder
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case json.Delim:
			if t == '[' {
				out.WriteByte('[')
				for first := true; dec.More(); first = false {
					if !first {
						out.WriteByte(',')
					}
					if err := walk(); err != nil {
						return err
					}
				}
				out.WriteByte(']')
				_, err := dec.Token()
				return err
			}
			// A repeated key keeps its first position and takes the last value.
			var keys []string
			vals := map[string]string{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				var sb strings.Builder
				quote(&sb, key.(string))
				k := sb.String()
				outer := out
				out = strings.Builder{}
				err = walk()
				v := out.String()
				out = outer
				if err != nil {
					return err
				}
				if _, seen := vals[k]; !seen {
					keys = append(keys, k)
				}
				vals[k] = v
			}
			out.WriteByte('{')
			for i, k := range keys {
				if i > 0 {
					out.WriteByte(',')
				}
				out.WriteString(k + ":" + vals[k])
			}
			out.WriteByte('}')
			_, err := dec.Token()
			return err
		case string:
			quote(&out, t)
		case json.Number:
			n, ok := jqNumber(t.String())
			if !ok {
				return errors.New("number outside decNumber's range")
			}
			out.WriteString(n)
		case bool:
			out.WriteString(strconv.FormatBool(t))
		case nil:
			out.WriteString("null")
		}
		return nil
	}
	if err := walk(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// jqNumber is decNumber's to-scientific-string of a JSON number literal, which
// is what jq prints for a literal it has not done arithmetic on; a literal past
// decNumber's Emax is the double jq prints for infinity.
func jqNumber(lit string) (string, bool) {
	neg := strings.HasPrefix(lit, "-")
	lit = strings.TrimPrefix(lit, "-")
	mant, expText, hasExp := strings.Cut(strings.ToLower(lit), "e")
	e := 0
	if hasExp {
		var err error
		if e, err = strconv.Atoi(expText); err != nil {
			e = max(min(e, 1<<40), -(1 << 40))
		}
	}
	ip, frac, _ := strings.Cut(mant, ".")
	digits := strings.TrimLeft(ip+frac, "0")
	if digits == "" {
		digits = "0"
	}
	e -= len(frac)
	if e < -1_000_000_000 {
		return "", false // jq underflows these to a different exponent
	}
	if digits == "0" {
		e = min(e, 999999999)
	}
	adjusted := e + len(digits) - 1
	sign := ""
	if neg {
		sign = "-"
	}
	n := len(digits)
	switch {
	case digits != "0" && adjusted > 999999999:
		return sign + "1.7976931348623157e+308", true
	case e == 0:
		return sign + digits, true
	case e < 0 && adjusted >= -6:
		if n > -e {
			return sign + digits[:n+e] + "." + digits[n+e:], true
		}
		return sign + "0." + strings.Repeat("0", -e-n) + digits, true
	}
	out := sign + digits[:1]
	if n > 1 {
		out += "." + digits[1:]
	}
	if adjusted >= 0 {
		return out + "E+" + strconv.Itoa(adjusted), true
	}
	return out + "E" + strconv.Itoa(adjusted), true
}

// quote writes s as a jq string literal: only the quote, backslash, control
// characters and DEL are escaped.
func quote(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// clauses is `split("(?:[.;!?](?=\\s|$)|\\n|\\bbut\\b)"; "g")`.
func clauses(s []rune) [][]rune {
	var out [][]rune
	start := 0
	for i := 0; i < len(s); {
		l := 0
		switch {
		case strings.ContainsRune(".;!?", s[i]) && (i+1 == len(s) || unicode.IsSpace(s[i+1])), s[i] == '\n':
			l = 1
		case wordAt(s, i, "but"):
			l = 3
		}
		if l == 0 {
			i++
			continue
		}
		out = append(out, s[start:i])
		i += l
		start = i
	}
	return append(out, s[start:])
}

// waiveWord is `\bwaiv(?:e|es|ed|ing|er)\b`.
func waiveWord(c []rune) bool {
	for i := range c {
		if !boundaryBefore(c, i) || !hasPrefix(c[i:], "waiv") {
			continue
		}
		for _, suf := range []string{"e", "es", "ed", "ing", "er"} {
			if wordAt(c, i, "waiv"+suf) {
				return true
			}
		}
	}
	return false
}

// negated is `(?:\b(?:not|never|no|cannot|without)\b|n(?:'|’)t\b)[^\n]*\bwaiv`;
// a clause holds no newline, so it is a negation ending at or before a `\bwaiv`.
func negated(c []rune) bool {
	first := -1
	for i := 0; i < len(c) && first < 0; i++ {
		for _, w := range []string{"not", "never", "no", "cannot", "without"} {
			if wordAt(c, i, w) {
				first = i + len([]rune(w))
				break
			}
		}
		if first < 0 && i+2 < len(c) && c[i] == 'n' && (c[i+1] == '\'' || c[i+1] == '’') && c[i+2] == 't' && boundaryBefore(c, i+3) {
			first = i + 3
		}
	}
	if first < 0 {
		return false
	}
	for j := first; j < len(c); j++ {
		if boundaryBefore(c, j) && hasPrefix(c[j:], "waiv") {
			return true
		}
	}
	return false
}

// hasToken is `(?:^|[^a-z0-9_.-])` + the id as a literal + `(?:$|[^a-z0-9_.-])`.
func hasToken(c, id []rune) bool {
	for i := 0; i+len(id) <= len(c); i++ {
		if string(c[i:i+len(id)]) != string(id) {
			continue
		}
		if (i == 0 || !tokenRune(c[i-1])) && (i+len(id) == len(c) || !tokenRune(c[i+len(id)])) {
			return true
		}
	}
	return false
}

func tokenRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-'
}

func hasPrefix(s []rune, p string) bool {
	return len(s) >= len(p) && string(s[:len(p)]) == p
}

// wordAt is `\b<w>\b` at i, for an ASCII word w.
func wordAt(s []rune, i int, w string) bool {
	return boundaryBefore(s, i) && hasPrefix(s[i:], w) && boundaryBefore(s, i+len(w))
}

// boundaryBefore reports a word boundary at i between a word rune and the
// non-word rune (or text edge) beside it; callers test it next to a word rune.
func boundaryBefore(s []rune, i int) bool {
	before := i > 0 && isWord(s[i-1])
	after := i < len(s) && isWord(s[i])
	return before != after
}

// isWord is Oniguruma's Unicode \w, which the arm's \b tests: RE2's \b is ASCII,
// so `éwaive` would read as a waive word. Go's tables (Unicode 15) miss
// onigWordExtra.
func isWord(r rune) bool {
	return unicode.In(r, unicode.L, unicode.M, unicode.Nd, unicode.Nl, unicode.Pc, unicode.Other_Alphabetic) ||
		unicode.Is(onigWordExtra, r)
}

// onigWordExtra is jq 1.8.2's Oniguruma \w beyond isWord's categories: the
// Latin-1 superscripts and fractions it takes from its ISO-8859-1 table, and
// the Unicode 16 additions. The differential test regenerates the full class.
var onigWordExtra = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0xB2, 0xB3, 1}, {0xB9, 0xB9, 1}, {0xBC, 0xBE, 1}, {0x897, 0x897, 1}, {0x1C89, 0x1C8A, 1},
		{0xA7CB, 0xA7CD, 1}, {0xA7DA, 0xA7DC, 1},
	},
	R32: []unicode.Range32{
		{0x105C0, 0x105F3, 1}, {0x10D40, 0x10D65, 1}, {0x10D69, 0x10D6D, 1}, {0x10D6F, 0x10D85, 1},
		{0x10EC2, 0x10EC4, 1}, {0x10EFC, 0x10EFC, 1}, {0x11380, 0x11389, 1}, {0x1138B, 0x1138B, 1},
		{0x1138E, 0x1138E, 1}, {0x11390, 0x113B5, 1}, {0x113B7, 0x113C0, 1}, {0x113C2, 0x113C2, 1},
		{0x113C5, 0x113C5, 1}, {0x113C7, 0x113CA, 1}, {0x113CC, 0x113D3, 1}, {0x113E1, 0x113E2, 1},
		{0x116D0, 0x116E3, 1}, {0x11BC0, 0x11BE0, 1}, {0x11BF0, 0x11BF9, 1}, {0x11F5A, 0x11F5A, 1},
		{0x13460, 0x143FA, 1}, {0x16100, 0x16139, 1}, {0x16D40, 0x16D6C, 1}, {0x16D70, 0x16D79, 1},
		{0x18CFF, 0x18CFF, 1}, {0x1CCF0, 0x1CCF9, 1}, {0x1E5D0, 0x1E5FA, 1}, {0x2EBF0, 0x2EE5D, 1},
	},
	LatinOffset: 3,
}

var headerSpaceRe = regexp.MustCompile(`[ \t\n\v\f\r]+`)

// HeaderField is the value of the first line of a task doc that starts with
// `name:`, with all ASCII whitespace removed. An empty value still counts as
// that first match, so a later body line of the same name never overrides it.
func HeaderField(doc, name string) string {
	for line := range strings.SplitSeq(doc, "\n") {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return headerSpaceRe.ReplaceAllString(strings.TrimLeftFunc(v, GlibcSpace), "")
		}
	}
	return ""
}
