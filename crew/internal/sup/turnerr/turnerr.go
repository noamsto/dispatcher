// Package turnerr classifies an engine fault into one supervisor action.
package turnerr

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// Kind is the action a fault asks the supervisor to take.
type Kind string

const (
	None  Kind = "none"
	Retry Kind = "retry"
	Quota Kind = "quota"
	Auth  Kind = "auth"
)

const (
	// DefaultBackoff is the continue delay when a retry has neither Reset nor Delay.
	DefaultBackoff = time.Second
	// MaxEpisodes is how many continue lines a retry may send before it
	// becomes a rate_limit quota hold.
	MaxEpisodes = 3

	reasonMax = 120
)

// Action is one classification. Class is the quota bus class.
// Wait is set only on a retry whose Reset is after now.
type Action struct {
	Kind   Kind
	Class  string
	Wait   time.Time
	Reason string
}

var authPhrases = []string{
	"authentication",
	"not logged in",
	"/login",
	"oauth",
	"invalid api key",
	"unauthorized",
}

// Earlier phrases win when a text contains more than one.
var quotaPhrases = []struct {
	phrase string
	class  string
}{
	{"credit balance", "credit"},
	{"session limit", "session"},
	{"usage limit", "usage"},
	{"plan limit", "usage"},
}

// Classify maps a fault to one action. Rules are auth, then quota text,
// then a rate-limit window, then a retry. The first hit wins.
func Classify(fault event.Fault, episodes int, now time.Time) Action {
	reason := oneLine(fault.Text)
	lower := strings.ToLower(fault.Text)

	if fault.Status == 401 || containsAny(lower, authPhrases) {
		return Action{Kind: Auth, Reason: reason}
	}
	if class, ok := quotaClass(lower); ok {
		return Action{Kind: Quota, Class: class, Reason: reason}
	}
	if fault.RateType != "" {
		return Action{Kind: Quota, Class: fault.RateType, Reason: reason}
	}
	if !retryable(fault) {
		return Action{Kind: None, Reason: reason}
	}
	if episodes >= MaxEpisodes {
		return Action{Kind: Quota, Class: "rate_limit", Reason: reason}
	}
	a := Action{Kind: Retry, Reason: reason}
	if fault.Reset.After(now) {
		a.Wait = fault.Reset
	}
	return a
}

// Detail formats a bus line from an already-scrubbed reason.
func Detail(engine string, a Action) string {
	switch a.Kind {
	case Quota:
		return fmt.Sprintf("quota: %s %s: %s", engine, a.Class, a.Reason)
	case Auth:
		return fmt.Sprintf("auth: %s: %s", engine, a.Reason)
	case None, Retry:
		return ""
	default:
		return ""
	}
}

func quotaClass(lower string) (string, bool) {
	for _, p := range quotaPhrases {
		if strings.Contains(lower, p.phrase) {
			return p.class, true
		}
	}
	return "", false
}

func retryable(fault event.Fault) bool {
	if fault.Status == 429 || (fault.Status >= 500 && fault.Status <= 599) {
		return true
	}
	// Text matches only a status-less fault, and only after quota phrases missed.
	if fault.Status != 0 {
		return false
	}
	if leadingRetryStatus(fault.Text) {
		return true
	}
	lower := strings.ToLower(fault.Text)
	return strings.Contains(lower, "rate_limit") || strings.Contains(lower, "overloaded")
}

// leadingRetryStatus reports a 429 or 500-599 that starts the text. The three
// digits are a prefix, then the end, a space, or a colon. A 429 later in the
// line does not match.
func leadingRetryStatus(text string) bool {
	if len(text) < 3 {
		return false
	}
	if len(text) > 3 && text[3] != ' ' && text[3] != ':' {
		return false
	}
	n, err := strconv.Atoi(text[:3])
	if err != nil {
		return false
	}
	return n == 429 || (n >= 500 && n <= 599)
}

func containsAny(lower string, phrases []string) bool {
	for _, p := range phrases {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func oneLine(text string) string {
	line := strings.Join(strings.Fields(text), " ")
	r := []rune(line)
	if len(r) <= reasonMax {
		return line
	}
	return string(r[:reasonMax])
}
