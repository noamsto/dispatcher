package status

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/jqrun"
	"github.com/noamsto/dispatcher/crew/internal/peer"
	"github.com/noamsto/dispatcher/crew/internal/remote"
	"github.com/noamsto/dispatcher/crew/internal/rereview"
	"github.com/noamsto/dispatcher/crew/internal/spill"
)

// MsgRequest is `crew msg <from> <to> <body>`.
type MsgRequest struct{ From, To, Body string }

// RunMsg posts a message.
func RunMsg(ctx context.Context, req MsgRequest, paths bus.Paths, stderr io.Writer, o Options) int {
	o = o.withDefaults()
	c, ok := begin("msg", paths, stderr, o)
	if !ok {
		return exitFailure
	}
	crew := c.ID
	from, to, body := req.From, req.To, req.Body
	ts := o.Clock.RealMS()
	if refuseSender(ctx, "msg", from, crew, o, stderr) {
		return exitFailure
	}
	if strings.HasPrefix(from, "overseer:") {
		say(stderr, "crew: msg: refusing sender '%s' — the overseer posts only through crew overseer msg, which picks the bus and checks the body\n", from)
		return exitFailure
	}

	// A caller that expanded an unset shell var into the recipient (e.g.
	// `dispatcher:$CREW_ID` with CREW_ID empty) silently lands a message nobody
	// reads. Fail loudly on any prefix left with no id.
	if strings.HasSuffix(to, ":") {
		say(stderr, "crew: msg recipient '%s' is missing an id after the colon\n", to)
		return exitFailure
	}
	// tmux reads a control byte as terminal input, so the role-watch types an
	// assignment only when its body is one line. Refused at send time for every
	// role: recipient, since a lead does not know its role's delivery mode.
	if strings.HasPrefix(to, "role:") && hasC0(body) {
		say(stderr, "crew: msg: refusing to send to '%s': a role assignment body must be one line, but this one contains a control character (newline/tab/…); re-send it as compact JSON, e.g. jq -c\n", to)
		return exitFailure
	}
	if host, isPeer := strings.CutPrefix(to, "peer:"); isPeer {
		if reason := peerRefusal(from, host, body, crew, ts, o); reason != "" {
			say(stderr, "crew: msg: refusing to send to '%s': %s\n", to, reason)
			return exitFailure
		}
	}
	if line := reviewSeamRefusal(ctx, from, to, body, c, o); line != "" {
		say(stderr, "%s\n", line)
		return exitFailure
	}

	build := func(b string) string { return msgLine(ts, crew, from, to, b) }
	// An overseer may read the bus from another host, where the file is not.
	if len(build(body)) > bus.LineMax && !strings.HasPrefix(to, "overseer:") {
		// The row keeps a head; a failed spill falls back to the elision.
		if rel, err := spill.Write(c.Dir, ts, body); err != nil {
			say(stderr, "crew: msg: cannot spill the long body (%v); it is elided on the bus line\n", err)
		} else {
			build = func(b string) string { return spillLine(ts, crew, from, to, b, rel) }
		}
	}
	return post("msg", c.Log, stderr, build, body)
}

// spillLine is a msg row whose body_file names the full body.
func spillLine(ts int64, crew, from, to, head, bodyFile string) string {
	return encodeLine(row[string]{TS: ts, CrewID: crew, From: from, To: to, Kind: bus.KindMsg, Body: head, BodyFile: bodyFile})
}

// msgLine is a msg row as written.
func msgLine(ts int64, crew, from, to, body string) string {
	return encodeLine(row[string]{TS: ts, CrewID: crew, From: from, To: to, Kind: bus.KindMsg, Body: body})
}

// peerRefusal is why a msg to peer:<host> cannot ride the peer sync, "" when it
// can. The row is an ordinary bus row that the next sync exports, so every
// refusal is at send time: a row that never leaves this host, or that the
// receiver would drop or find elided, must not look sent.
func peerRefusal(from, host, body, crew string, ts int64, o Options) string {
	if from != "dispatcher:"+crew {
		return "only a dispatcher can message a peer, a worker's rows never leave this host"
	}
	if !remote.HostNameRe.MatchString(host) {
		return fmt.Sprintf("invalid host name %q", host)
	}
	hosts, err := o.PeerHosts()
	if err != nil {
		return err.Error()
	}
	if !hosts[host].Peer {
		return fmt.Sprintf("%q is not a peer host (settings hosts.%s.peer)", host, host)
	}
	if len(body) > peer.MaxBody {
		return fmt.Sprintf("body is %d bytes, over the %d-byte peer limit", len(body), peer.MaxBody)
	}
	line := msgLine(ts, crew, from, "peer:"+host, body)
	if len(line) > bus.LineMax {
		return fmt.Sprintf("the encoded row is %d bytes, over the %d-byte bus line, so the body would be elided", len(line), bus.LineMax)
	}
	if reason := peer.ExportDrop(line, host, time.UnixMilli(ts)); reason != "" {
		return fmt.Sprintf("peers would drop this row as %s (the encoded row is %d bytes; the peer row limit is %d)", reason, len(line), peer.MaxRow)
	}
	return ""
}

// hasC0 is `_has_c0`: any byte `[[:cntrl:]]` matches under LC_ALL=C, the C0
// range and DEL.
func hasC0(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// reviewSeamRefusal is the plan gate's early check on a review seam: a branch
// gated on `plan: required` cannot post one until it has its plan seam, so a
// worker that skipped the plan phase meets it when it records that seam instead
// of only after it has pushed. Only a review seam body sent to review:<crew> by
// a worker session is checked; every other msg, and every session the status
// gate exempts, posts as before. The check is the status gate's own — same
// task-doc condition, same plan.jq fold — and it fails closed. It also refuses
// a seam that would open a review round past the cap (rereview.Cap), so that
// round cannot be recorded or shipped without a dispatcher waiver; the
// protocol, not this check, stops the round before its reviewers run.
func reviewSeamRefusal(ctx context.Context, from, to, body string, c bus.Crew, o Options) string {
	crew := c.ID
	if !strings.HasPrefix(from, "worker:") || to != "review:"+crew || !isReviewSeam(body) {
		return ""
	}
	doc, ok, trusted, err := loadTaskDoc(ctx, c, from, o)
	if err != nil {
		return fmt.Sprintf("crew: msg: refusing the review seam for %s — cannot read the dispatched task record: %v", from, err)
	}
	if !ok || !reviewGated(doc) {
		return ""
	}
	logFile := readLog(c.Log)
	if logFile.err != nil {
		gate := "the review round cap"
		if planGated(doc, "") {
			gate = "the plan seam"
		}
		return fmt.Sprintf("crew: msg: refusing the review seam for %s session %s — could not read the crew log for %s (jq exit %d); the gate fails closed: retry, and if it keeps failing post crew status blocked naming why", doc.tier, from, gate, jqUnreadable)
	}
	if line := planSeamRefusal(o, crew, from, doc, trusted, logFile); line != "" {
		return line
	}
	if text := rereview.Cap(logFile.lines, crew, from, body); text != "" {
		return fmt.Sprintf("crew: msg: refusing the review seam for %s session %s — %s", doc.tier, from, text)
	}
	return ""
}

// planSeamRefusal is the plan gate's half of reviewSeamRefusal.
func planSeamRefusal(o Options, crew, from string, doc taskDoc, trusted bool, logFile logFile) string {
	if !planGated(doc, "") {
		return ""
	}
	trustedText := ""
	if trusted {
		trustedText = doc.text
	}
	proto := Protocol(logFile.lines, crew, from, trustedText)
	if !planGated(doc, proto) {
		return ""
	}
	posted, err := foldSeam(o, planProg, logFile, seamVars(crew, from, doc))
	switch {
	case err == nil && posted:
		return ""
	case err != nil:
		code := jqRuntime
		if errors.Is(err, errLogUnreadable) {
			code = jqUnreadable
		}
		return fmt.Sprintf("crew: msg: refusing the review seam for %s session %s — could not read the crew log for the plan seam (jq exit %d); the plan gate fails closed: retry, and if it keeps failing post crew status blocked naming why", doc.tier, from, code)
	default:
		return fmt.Sprintf("crew: msg: refusing the review seam for %s session %s — %s", doc.tier, from, fmt.Sprintf(planHint, crew))
	}
}

// isReviewSeam reports whether a msg body is a review seam: a JSON object whose
// "seam" is exactly "review", the shape seam.jq counts. The body is parsed with
// the fold's own FromJSON, so the two gates cannot read one differently.
func isReviewSeam(body string) bool {
	v, err := jqrun.FromJSON(body)
	if err != nil {
		return false
	}
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	s, ok := m["seam"].(string)
	return ok && s == "review"
}
