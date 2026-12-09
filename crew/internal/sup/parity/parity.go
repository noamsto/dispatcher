// Package parity checks that an answer given to a permission ask reached the
// engine's ask tool result.
package parity

import (
	"regexp"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
)

// claudePair matches one "<question>"="<answer>" pair of the AskUserQuestion
// tool result.
var claudePair = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"="((?:[^"\\]|\\.)*)"`)

// AnswerMatches reports whether the ask tool result carries answer as the
// answered value, not merely as a substring of the question or option text.
// An unregistered engine takes the plain comparison.
func AnswerMatches(engine, result, answer string) bool {
	caps, ok := capability.Lookup(engine)
	if !ok {
		return plainMatches(result, answer)
	}
	switch caps.AskResult {
	case capability.AskQuotedPairs:
		for _, m := range claudePair.FindAllStringSubmatch(result, -1) {
			if strings.EqualFold(m[2], answer) {
				return true
			}
		}
		return false
	case capability.AskPlain:
	}
	return plainMatches(result, answer)
}

func plainMatches(result, answer string) bool {
	return strings.EqualFold(strings.TrimSpace(result), answer)
}
