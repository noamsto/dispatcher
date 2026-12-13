package frame

import (
	"regexp"
	"strings"
)

var (
	reAgyMarker  = posix(`^[[:space:]]*>`)
	reAgyVimMode = posix(`--[[:space:]]+([^-[:space:]][^-]*?)[[:space:]]+--`)
	reAgySpinner = posix(`^[[:space:]]*[\x{2800}-\x{28FF}]`)
	reAgyQuota   = regexp.MustCompile(`(?i)RESOURCE_EXHAUSTED|resource has been exhausted|exhausted your quota|exceeded your current quota|quota exceeded`)
)

const agyDim = "\x1b[90m"

// agyBox is scanBox narrowed to agy's input box (agy 1.5.30): a first row
// starting with `>` between the last two `─` rules. above holds the up to 7
// rows over the upper rule and footer the rows under the lower one, all
// CSI-stripped.
func agyBox(text string) (raw, plain, above, footer []string, a, b int, ok bool) {
	raw, plain, a, b, off, ok := scanBox(text)
	if !ok || b-a == 1 || !reAgyMarker.MatchString(plain[a+1]) {
		return nil, nil, nil, nil, 0, 0, false
	}
	return raw, plain, plain[max(a-7, off):a], plain[b+1:], a, b, true
}

// AgyIdleBox reports agy's input box ready for keys (agy 1.5.30): the footer
// under the box carries no `esc to cancel` (a live turn) and its only vim
// mode marker, if any, is `-- INSERT --`, since in `-- NORMAL --` typed keys
// run editor commands. A turn's braille spinner row (`⡿  Running command...`)
// sits above the box. The box may hold text; AgyBoxText reads it. Typed text
// drops `? for shortcuts` from the footer, so that hint is not required.
func AgyIdleBox(plain, colored string) bool {
	_, _, above, footer, _, _, ok := agyBox(plain)
	if !ok || anyContains(footer, "esc to cancel") || anyMatch(above, reAgySpinner) {
		return false
	}
	for _, l := range footer {
		for _, m := range reAgyVimMode.FindAllStringSubmatch(l, -1) {
			if m[1] != "INSERT" {
				return false
			}
		}
	}
	return !AgyDialog(plain)
}

// AgyBoxText is the text typed into agy's input box after the `>` marker,
// every row joined with all whitespace dropped, as BoxText does; "" with no
// box. An empty box shows a dim (SGR 90) placeholder right after the marker
// in the same words a human could type (agy 1.5.30), so only the colored
// capture tells it from input. With no colored capture, or no box in it, the
// plain text is returned and a placeholder reads as input.
func AgyBoxText(plain, colored string) string {
	_, rows, _, _, a, b, ok := agyBox(plain)
	if !ok {
		return ""
	}
	s := reAgyMarker.ReplaceAllLiteralString(strings.Join(rows[a+1:b], ""), "")
	if colored != "" {
		if raw, crows, _, _, ca, cb, cok := agyBox(colored); cok {
			s = agyTyped(raw[ca+1]) + strings.Join(crows[ca+2:cb], "")
		}
	}
	return strings.Map(func(r rune) rune {
		if isPosixSpace(r) || r == '\u00a0' {
			return -1
		}
		return r
	}, s)
}

// agyTyped is a colored box row's text after the `>` marker, CSI stripped,
// less an SGR 90 run that opens before any other text: the placeholder.
func agyTyped(row string) string {
	rest := row[strings.Index(row, ">")+1:]
	for {
		rest = strings.TrimLeftFunc(rest, func(r rune) bool { return isPosixSpace(r) || r == '\u00a0' })
		if strings.HasPrefix(rest, agyDim) {
			rest = rest[len(agyDim):]
			if loc := reCSI.FindStringIndex(rest); loc != nil {
				rest = rest[loc[0]:]
			} else {
				rest = ""
			}
			break
		}
		loc := reCSI.FindStringIndex(rest)
		if loc == nil || loc[0] != 0 {
			break
		}
		rest = rest[loc[1]:]
	}
	return reCSI.ReplaceAllLiteralString(rest, "")
}

// AgyLiveTurn reports a turn in flight (agy 1.5.30): the footer under the
// input box reads `esc to cancel`, or a braille spinner row sits above it.
func AgyLiveTurn(plain string) bool {
	_, _, above, footer, _, _, ok := agyBox(plain)
	return ok && (anyContains(footer, "esc to cancel") || anyMatch(above, reAgySpinner))
}

// AgyDialog reports an agy selection dialog (agy 1.5.30), such as workspace
// trust or a tool permission: a `↑/↓ Navigate` hint row (the permission
// footer has no `Confirm`), or the trust question. The words are matched
// apart because a colored capture splits them with SGR.
func AgyDialog(plain string) bool {
	for _, l := range Tail(plain, 7) {
		if strings.Contains(l, "Navigate") && strings.Contains(l, "Confirm") ||
			strings.Contains(l, "↑/↓") && strings.Contains(l, "Navigate") ||
			strings.Contains(l, "Do you trust the contents of this project?") {
			return true
		}
	}
	return false
}

// AgyQuotaFrame reports a quota error in the transcript just above agy's
// input box. The wordings matched (`RESOURCE_EXHAUSTED`, `exhausted your
// quota`, `quota exceeded`, ...) are assumed from the Gemini API's quota
// errors, not observed in agy 1.5.30.
func AgyQuotaFrame(plain string) bool {
	_, _, above, _, _, _, ok := agyBox(plain)
	return ok && anyMatch(above, reAgyQuota)
}
