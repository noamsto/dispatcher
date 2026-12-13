package status

import (
	"context"
	"io"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// FlagKinds are the problem kinds `crew flag` accepts, in the order help names
// them.
var FlagKinds = []string{"missing-path", "credential", "tool-failure", "spec-problem", "other"}

// FlagDetailMax is the byte cap of a flag's detail: JSON escaping can grow a
// control byte sixfold, and this keeps the row inside one bus line.
const FlagDetailMax = 500

// FlagUsage is the grammar line a malformed call prints.
const FlagUsage = "usage: crew flag <agent-id> <kind> <detail>"

// FlagSink is the recipient of a flag row: a synthetic sink like retro: and
// metrics:, addressed to no agent, so a flag never wakes a watcher or a reader.
func FlagSink(crew string) string { return "flag:" + crew }

type flagBody struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// FlagRequest is `crew flag <from> <kind> <detail>`.
type FlagRequest struct{ From, Kind, Detail string }

// RunFlag records a problem on the bus as a msg row to the flag sink and
// returns. It posts no status row and expects no reply; the same kind and
// detail from the same sender is recorded once.
func RunFlag(ctx context.Context, req FlagRequest, paths bus.Paths, stderr io.Writer, o Options) int {
	o = o.withDefaults()
	from, kind, detail := req.From, req.Kind, req.Detail
	if from == "" || kind == "" || detail == "" {
		say(stderr, "crew: flag: %s\n", strings.TrimPrefix(FlagUsage, "usage: "))
		return exitFailure
	}
	if !slices.Contains(FlagKinds, kind) {
		say(stderr, "crew: flag: unknown kind '%s' (kinds: %s)\n", kind, strings.Join(FlagKinds, ", "))
		return exitFailure
	}
	if len(detail) > FlagDetailMax {
		say(stderr, "crew: flag: detail is %d bytes, over the %d-byte limit; shorten it\n", len(detail), FlagDetailMax)
		return exitFailure
	}
	c, ok := begin("flag", paths, stderr, o)
	if !ok {
		return exitFailure
	}
	crew := c.ID
	if refuseSender(ctx, "flag", from, crew, o, stderr) {
		return exitFailure
	}
	if strings.HasPrefix(from, "overseer:") {
		say(stderr, "crew: flag: refusing sender '%s' — the overseer posts only through crew overseer msg\n", from)
		return exitFailure
	}

	body := encodeLine(flagBody{Kind: kind, Detail: detail})
	to := FlagSink(crew)
	events, _ := bus.ReadEventsTolerant(c.Log)
	for _, ev := range events {
		if ev.Kind != bus.KindMsg || ev.From != from || ev.To != to {
			continue
		}
		if m, ok := ev.Doc.(map[string]any); ok && m["body"] == body {
			return 0
		}
	}
	ts := o.Clock.RealMS()
	return post("flag", c.Log, stderr, func(b string) string { return msgLine(ts, crew, from, to, b) }, body)
}
