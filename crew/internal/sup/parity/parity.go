// Package parity checks that an answer given to a permission ask reached the
// engine's ask tool result.
package parity

import (
	"regexp"
	"strings"
)

// claudePair matches one "<question>"="<answer>" pair of the AskUserQuestion
// tool result.
var claudePair = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"="((?:[^"\\]|\\.)*)"`)

// AnswerMatches reports whether the ask tool result carries answer as the
// answered value, not merely as a substring of the question or option text.
func AnswerMatches(engine, result, answer string) bool {
	if engine == "claude" {
		for _, m := range claudePair.FindAllStringSubmatch(result, -1) {
			if strings.EqualFold(m[2], answer) {
				return true
			}
		}
		return false
	}
	return strings.EqualFold(strings.TrimSpace(result), answer)
}
