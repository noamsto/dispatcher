package sup

import (
	"context"
	"fmt"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/policy"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

// DefaultDenyReason is the reason DenyAll gives every request.
const DefaultDenyReason = "crew sup: default deny (no policy)"

// Outcome is a policy's answer to a request; see policy.Outcome.
type Outcome = policy.Outcome

// Policy decides engine requests. Recheck runs again at answer time, before an
// escalated request is settled with a human's decision.
type Policy interface {
	Decide(*event.Request) Outcome
	Recheck(*event.Request, event.Decision) error
}

// Observer is an optional Policy extension that sees every recorded event. It
// is called from several goroutines.
type Observer interface {
	Observe(event.Event)
}

// Granter is an optional Policy extension consulted after an allow is settled;
// it returns the verdict to report as applied.
type Granter interface {
	Grant(*event.Request, event.Verdict) event.Verdict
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

// Unattended is the headless tool policy: no human approves a permission
// request, so one the policy would escalate is denied with a reason that sends
// the worker to the dispatcher. Questions still escalate. The wrapped Decide
// keeps escalate, the contract the pane lane and the case table share.
type Unattended struct{ *policy.Policy }

func (u Unattended) Decide(r *event.Request) Outcome {
	out := u.Policy.Decide(r)
	if !out.Escalate || r == nil || r.Class != event.ClassPermission {
		return out
	}
	return Outcome{Verdict: "deny", Reason: unattendedDeny(r, out.Reason)}
}

// unattendedDeny names the line the worker posts to the bus, built as the
// supervisor's own blocked row is: only the tool and a summary no argument
// secret can reach.
func unattendedDeny(r *event.Request, reason string) string {
	return fmt.Sprintf("outside the unattended policy: %s — post blocked \"permission: %s\" and wait for the dispatcher",
		reason, permissionLine(&transcript.Scrubber{}, r))
}

// Poster writes a lead's status rows to the bus as the worker: exited when
// the supervisor ends, and the supervisor's own rows (source sup).
type Poster interface {
	Exited(ctx context.Context) error
	Status(ctx context.Context, state, detail string, restamp bool) error
	// NewestOwn is the state and source of the worker's newest status row.
	NewestOwn(ctx context.Context) (state, source string)
	// Msg sends text from the worker to dispatcher:<crew>.
	Msg(ctx context.Context, text string) error
	// Relaunch records a fresh-seam relaunch at stage on session sid.
	Relaunch(ctx context.Context, stage, sid string) error
}
