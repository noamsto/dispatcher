package sup

import (
	"context"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// DefaultDenyReason is the reason DenyAll gives every request.
const DefaultDenyReason = "crew sup: default deny (no policy)"

// Outcome is a policy's answer to a request. When Escalate is false, Verdict
// is allow_once, allow_session or deny; when true, a human answers via respond.
type Outcome struct {
	Verdict  event.Verdict
	Escalate bool
	Reason   string
}

// Policy decides engine requests. Recheck runs again at answer time, before an
// escalated request is settled with a human's decision.
type Policy interface {
	Decide(*event.Request) Outcome
	Recheck(*event.Request, event.Decision) error
}

// DenyAll denies every request; `crew sup run` wires it until a policy exists.
type DenyAll struct{}

func (DenyAll) Decide(*event.Request) Outcome {
	return Outcome{
		Verdict: event.Verdict("deny"),
		Reason:  DefaultDenyReason,
	}
}

func (DenyAll) Recheck(*event.Request, event.Decision) error { return nil }

// Poster posts the lead-only exited row when the supervisor ends.
type Poster interface {
	Exited(ctx context.Context) error
}
