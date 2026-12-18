package status

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/peer"
	"github.com/noamsto/dispatcher/crew/internal/remote"
	"github.com/noamsto/dispatcher/crew/internal/rereview"
	"github.com/noamsto/dispatcher/crew/internal/sender"
)

func msgWant(from, to, body string) string {
	return `{"ts":` + tsText + `,"crew_id":"c1","from":"` + from + `","to":"` + to + `","kind":"msg","body":` + jsonStr(body) + `}`
}

func TestMsgCrewIDUnset(t *testing.T) {
	f := newFixture(t)
	f.crew = ""
	code, stderr := f.msg("a", "b", "c")
	if code != 1 || stderr != "crew: CREW_ID unset and no WORKER_TASK.md crew_id\n" {
		t.Errorf("got %d %q", code, stderr)
	}
}

func TestMsgRow(t *testing.T) {
	f := newFixture(t)
	if code, stderr := f.msg(worker, "dispatcher:c1", "hello"); code != 0 || stderr != "" {
		t.Fatalf("%d %q", code, stderr)
	}
	f.wantRow(msgWant(worker, "dispatcher:c1", "hello"))
}

func TestMsgMissingArgs(t *testing.T) {
	f := newFixture(t)
	if code, _ := f.msg(); code != 0 {
		t.Fatal(code)
	}
	f.wantRow(msgWant("", "", ""))
}

func TestMsgJSONBodyStaysText(t *testing.T) {
	f := newFixture(t)
	const body = `{"seam":"review","review_mode":"full"}`
	f.msg(worker, "review:c1", body)
	f.wantRow(msgWant(worker, "review:c1", body))
}

func TestMsgEmptyIDRecipient(t *testing.T) {
	for _, to := range []string{"dispatcher:", "role:", "worker:", "review:"} {
		t.Run(to, func(t *testing.T) {
			f := newFixture(t)
			code, stderr := f.msg(worker, to, "x")
			if code != 1 || stderr != "crew: msg recipient '"+to+"' is missing an id after the colon\n" {
				t.Errorf("got %d %q", code, stderr)
			}
			f.wantNoRow()
		})
	}
}

func TestMsgRoleControlBytes(t *testing.T) {
	refusal := func(to string) string {
		return "crew: msg: refusing to send to '" + to + "': a role assignment body must be one line, but this one contains a control character (newline/tab/…); re-send it as compact JSON, e.g. jq -c\n"
	}
	cases := []struct {
		name, to, body string
		refused        bool
	}{
		{"newline", "role:a:impl", "a\nb", true},
		{"tab", "role:a:impl", "a\tb", true},
		{"escape", "role:a:impl", "a\x1bb", true},
		{"DEL", "role:a:impl", "a\x7fb", true},
		{"unit separator", "role:a:impl", "a\x1fb", true},
		{"e acute", "role:a:impl", "café", false},
		{"space and printable", "role:a:impl", `{"a": "b~"}`, false},
		{"newline to a non-role", "dispatcher:c1", "a\nb", false},
		{"newline to a worker", "worker:feat/x", "a\nb", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			code, stderr := f.msg(worker, tc.to, tc.body)
			if tc.refused {
				if code != 1 || stderr != refusal(tc.to) {
					t.Errorf("got %d %q", code, stderr)
				}
				f.wantNoRow()
				return
			}
			if code != 0 || stderr != "" {
				t.Fatalf("got %d %q", code, stderr)
			}
			f.wantRow(msgWant(worker, tc.to, tc.body))
		})
	}
}

func TestMsgLongBodyElided(t *testing.T) {
	for _, unit := range []string{"x", "é", "✓"} {
		t.Run(unit, func(t *testing.T) {
			f := newFixture(t)
			if code, _ := f.msg(worker, "dispatcher:c1", strings.Repeat(unit, 9000)); code != 0 {
				t.Fatal(code)
			}
			got := f.lines()
			if len(got) != 1 || len(got[0]) > bus.LineMax {
				t.Fatalf("rows %d, first len %d", len(got), len(got[0]))
			}
			if !strings.Contains(got[0], "…[elided]") {
				t.Errorf("no elision marker: %.80q", got[0])
			}
		})
	}
}

func TestMsgNeverPublishesPane(t *testing.T) {
	f := newFixture(t)
	f.env["TMUX_PANE"] = "%5"
	f.role = "lead"
	f.msg(worker, "dispatcher:c1", "hi")
	if got := f.tm.Calls(); len(got) != 0 {
		t.Errorf("tmux touched: %q", got)
	}
}

func TestMsgRefusesDispatcherFromWorkerOrRoleEnv(t *testing.T) {
	for key, val := range map[string]string{"CREW_WORKER_ID": worker, "CREW_ROLE_ID": rev} {
		t.Run(key, func(t *testing.T) {
			f := newFixture(t)
			f.env[key] = val
			code, stderr := f.msg("dispatcher:c1", worker, "stop")
			want := "crew: msg: refusing sender 'dispatcher:c1' — " + sender.Check(t.Context(), "dispatcher:c1", crewID, f.opts().Sender) + "\n"
			if code != 1 || stderr != want {
				t.Errorf("got %d %q", code, stderr)
			}
			f.wantNoRow()
		})
	}
}

func TestMsgStampedLeadPanePostsOnlyAsLead(t *testing.T) {
	f := newFixture(t)
	f.anchored(leadPane)
	code, stderr := f.msg(rev, "dispatcher:c1", "hi")
	if code != 1 || !strings.HasPrefix(stderr, "crew: msg: refusing sender '"+rev+"' — ") {
		t.Errorf("got %d %q", code, stderr)
	}
	f.wantNoRow()

	if code, stderr := f.msg(worker, "dispatcher:c1", "hi"); code != 0 || stderr != "" {
		t.Fatalf("%d %q", code, stderr)
	}
	f.wantRow(msgWant(worker, "dispatcher:c1", "hi"))
}

func TestMsgRefusesAMarkedOverseerSessionAsAnyoneElse(t *testing.T) {
	f := newFixture(t)
	f.env["CREW_OVERSEER"] = "h1"
	code, stderr := f.msg(worker, "dispatcher:c1", "hi")
	want := "crew: msg: refusing sender '" + worker + "' — " + sender.Check(t.Context(), worker, crewID, f.opts().Sender) + "\n"
	if code != 1 || stderr != want {
		t.Errorf("got %d %q", code, stderr)
	}
	f.wantNoRow()
}

func TestMsgRefusesTheOverseerSender(t *testing.T) {
	t.Run("overseer session", func(t *testing.T) {
		f := newFixture(t)
		f.overseer("h1")
		code, stderr := f.msg("overseer:h1", "dispatcher:c1", "hi")
		want := "crew: msg: refusing sender 'overseer:h1' — the overseer posts only through crew overseer msg, which picks the bus and checks the body\n"
		if code != 1 || stderr != want {
			t.Errorf("got %d %q", code, stderr)
		}
		f.wantNoRow()
	})
	t.Run("other session gets the identity refusal", func(t *testing.T) {
		f := newFixture(t)
		code, stderr := f.msg("overseer:h1", "dispatcher:c1", "hi")
		want := "crew: msg: refusing sender 'overseer:h1' — " + sender.Check(t.Context(), "overseer:h1", crewID, f.opts().Sender) + "\n"
		if code != 1 || stderr != want {
			t.Errorf("got %d %q", code, stderr)
		}
		f.wantNoRow()
	})
}

// noPlanMsg is the review-seam refusal `crew msg` posts under `plan: required`
// when the branch has no plan seam: the same hint the pr_open/done gate gives.
const noPlanMsg = "crew: msg: refusing the review seam for standard session " + worker +
	` — plan: required but no plan seam on the bus for this branch; run the plan critic (spec-plan-critic, or the plan-critic role pane), ingest its first verdict, then crew msg "$CREW_WORKER_ID" "review:c1" '{"seam":"plan","plan_critic_first_pass":"accept"}' (or revise/reject: the critic's first verdict) and retry. A plan phase you skipped or could not run is reported, not papered over: post crew status blocked naming why and await the dispatcher (it can re-dispatch with plan: provided); never post the seam without a critic verdict` + "\n"

func TestMsgReviewSeamPlanGate(t *testing.T) {
	const review = `{"seam":"review","review_mode":"full"}`
	const deslop = `{"seam":"deslop"}`
	const plan = `{"seam":"plan","plan_critic_first_pass":"accept"}`
	planRow := msgRow(worker, "review:c1", plan)

	cases := []struct {
		name, doc, to, body string
		rows                []string
		code                int
	}{
		// AC1: plan: required with no plan seam refuses the review seam.
		{"required: no seam", planDoc, "review:c1", review, nil, 1},
		{"required: rows, none a plan seam", planDoc, "review:c1", review,
			[]string{msgRow(worker, "review:c1", deslop), statusRow(worker, `{"state":"working"}`)}, 1},
		{"required: plan seam for another branch", planDoc, "review:c1", review,
			[]string{msgRow("worker:feat/y#s1-1", "review:c1", plan)}, 1},
		{"required: plan seam for another crew", planDoc, "review:c1", review,
			[]string{otherCrewMsg(worker, "review:c2", plan)}, 1},
		{"required: plan seam before the latest dispatch", planDoc, "review:c1", review,
			[]string{planRow, dispatchRow}, 1},
		{"required: seam-shaped body that is not a plan seam", planDoc, "review:c1", review,
			[]string{msgRow(worker, "review:c1", `{"seam":"plan"}`)}, 1},
		{"required: tagged plan seam", planDoc, "review:c1", review,
			[]string{msgRow(worker, "review:c1", `{"seam":"plan","plan_critic_first_pass":"accept","tag":"note"}`)}, 1},
		{"required: plan seam to dispatcher", planDoc, "review:c1", review,
			[]string{msgRow(worker, "dispatcher:c1", plan)}, 1},
		// seam.jq reads a body through `_jqfromjson`, which skips a leading byte
		// order mark: the same body is a review seam to both gates.
		{"required: BOM-prefixed review seam", planDoc, "review:c1", "\ufeff" + review, nil, 1},
		{"required: BOM-prefixed review seam, plan seam posted", planDoc, "review:c1", "\ufeff" + review,
			[]string{planRow}, 0},
		// And one parser: `_jqfromjson` keeps a number outside float64's range as
		// a json.Number, where encoding/json would have rejected the body.
		{"required: out-of-range number in the body", planDoc, "review:c1", `{"seam":"review","n":1e400}`, nil, 1},
		{"required: out-of-range number, plan seam posted", planDoc, "review:c1", `{"seam":"review","n":1e400}`,
			[]string{planRow}, 0},

		// AC2: a plan seam on an earlier session of the branch counts.
		{"required: plan seam this session", planDoc, "review:c1", review, []string{planRow}, 0},
		{"required: plan seam earlier session", planDoc, "review:c1", review,
			[]string{msgRow("worker:feat/x#s0-9", "review:c1", plan)}, 0},
		{"required: plan seam after this dispatch", planDoc, "review:c1", review,
			[]string{dispatchRow, planRow}, 0},
		{"required: resume of the branch", planDoc, "review:c1", review,
			[]string{dispatchRow, resumeRow}, 0},
		{"required: resume true in the doc", planDoc + "resume: true\n", "review:c1", review, nil, 0},

		// AC3: everything else posts as before.
		{"provided", standardDoc + "plan: provided\n", "review:c1", review, nil, 0},
		{"plan absent", standardDoc, "review:c1", review, nil, 0},
		{"required: deslop seam unaffected", planDoc, "review:c1", deslop, nil, 0},
		{"required: plan seam unaffected", planDoc, "review:c1", plan, nil, 0},
		{"required: plain msg unaffected", planDoc, "dispatcher:c1", "plan critic said accept", nil, 0},
		{"required: body not JSON unaffected", planDoc, "review:c1", "review done", nil, 0},
		{"required: body is an array unaffected", planDoc, "review:c1", `[1,2]`, nil, 0},
		{"required: another seam unaffected", planDoc, "review:c1", `{"seam":"other"}`, nil, 0},
		{"required: review seam to another recipient unaffected", planDoc, "review:c2", review, nil, 0},
		{"required: trivial tier exempt", "tier: trivial\nkind: implement\nengine: claude\nplan: required\n", "review:c1", review, nil, 0},
		{"required: review kind exempt", "tier: standard\nkind: review\nengine: claude\nplan: required\n", "review:c1", review, nil, 0},
		{"required: no task doc", "", "review:c1", review, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.doc != "" {
				f.doc(tc.doc)
			}
			f.log(tc.rows...)
			before := len(f.lines())

			code, stderr := f.msg(worker, tc.to, tc.body)
			want := ""
			if tc.code != 0 {
				want = noPlanMsg
			}
			if code != tc.code || stderr != want {
				t.Errorf("got %d %q\nwant %d %q", code, stderr, tc.code, want)
			}
			if tc.code == 0 {
				if tc.doc == "" {
					f.wantRow(msgWant(worker, tc.to, tc.body))
					return
				}
				got := f.lines()
				if len(got) != before+1 {
					t.Errorf("row not appended: %d rows, want %d", len(got), before+1)
				}
				return
			}
			if got := f.lines(); len(got) != before {
				t.Errorf("refused call appended a row: %q", got[before:])
			}
		})
	}
}

// TestMsgReviewSeamUnreadableLogFailsClosed pins that a crew log the fold cannot
// read refuses the review seam rather than waving it through.
func TestMsgReviewSeamUnreadableLogFailsClosed(t *testing.T) {
	skipIfRoot(t)
	f := newFixture(t)
	f.doc(planDoc)
	f.log(msgRow(worker, "review:c1", `{"seam":"plan","plan_critic_first_pass":"accept"}`))
	if err := os.Chmod(f.paths.Log, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.paths.Log, 0o644) })

	code, stderr := f.msg(worker, "review:c1", `{"seam":"review"}`)
	if code != 1 || !strings.HasPrefix(stderr, "crew: msg: refusing the review seam for standard session "+worker+" — could not read the crew log for the plan seam") {
		t.Fatalf("got %d %q", code, stderr)
	}
}

// peerMsg runs `crew msg` with PeerHosts stubbed; calls counts its invocations.
func (f *fixture) peerMsg(hosts func() (map[string]remote.Host, error), from, to, body string) (code int, stderr string, calls int) {
	o := f.opts()
	o.PeerHosts = func() (map[string]remote.Host, error) {
		calls++
		return hosts()
	}
	var buf bytes.Buffer
	code = RunMsg(f.t.Context(), MsgRequest{From: from, To: to, Body: body}, f.paths, &buf, o)
	return code, buf.String(), calls
}

func peerHosts() (map[string]remote.Host, error) {
	return map[string]remote.Host{"halo": {Peer: true}, "mini": {}}, nil
}

func TestMsgToPeerPostsAnOrdinaryRow(t *testing.T) {
	f := newFixture(t)
	code, stderr, calls := f.peerMsg(peerHosts, "dispatcher:c1", "peer:halo", "hello")
	if code != 0 || stderr != "" || calls != 1 {
		t.Fatalf("got %d %q, %d settings reads", code, stderr, calls)
	}
	f.wantRow(msgWant("dispatcher:c1", "peer:halo", "hello"))
}

func TestMsgToPeerRefusals(t *testing.T) {
	const dispatcher = "dispatcher:c1"
	cases := []struct {
		name, from, to, body string
		hosts                func() (map[string]remote.Host, error)
		want                 string
	}{
		{"worker sender", worker, "peer:halo", "x", peerHosts, "only a dispatcher can message a peer"},
		{"role sender", rev, "peer:halo", "x", peerHosts, "only a dispatcher can message a peer"},
		{"another crew's dispatcher", "dispatcher:c2", "peer:halo", "x", peerHosts, "only a dispatcher can message a peer"},
		{"not a peer host", dispatcher, "peer:mini", "x", peerHosts, "settings hosts.mini.peer"},
		{"unknown host", dispatcher, "peer:nope", "x", peerHosts, "settings hosts.nope.peer"},
		{"bad host name", dispatcher, "peer:bad/name", "x", peerHosts, "invalid host name"},
		{"host starts with a dash", dispatcher, "peer:-halo", "x", peerHosts, "invalid host name"},
		{"settings error", dispatcher, "peer:halo", "x",
			func() (map[string]remote.Host, error) { return nil, errors.New("dispatch-config exploded") },
			"dispatch-config exploded"},
		{"body over MaxBody", dispatcher, "peer:halo", strings.Repeat("x", peer.MaxBody+1), peerHosts, "body is"},
		// Each control byte encodes as six characters, so a body under MaxBody
		// still overflows the bus line and would be elided in transit.
		{"encoded row over LineMax", dispatcher, "peer:halo", strings.Repeat("\x01", 3400), peerHosts, "bus line"},
		// Each quote encodes as two bytes: under MaxBody, yet over the peer row
		// limit, so the peer would drop it as oversize.
		{"row over the peer row limit", dispatcher, "peer:halo", strings.Repeat(`"`, 1950), peerHosts, "as oversize"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			code, stderr, _ := f.peerMsg(tc.hosts, tc.from, tc.to, tc.body)
			if code != 1 || !strings.HasPrefix(stderr, "crew: msg: ") || strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, tc.want) {
				t.Errorf("got %d %q, want a one-line refusal containing %q", code, stderr, tc.want)
			}
			f.wantNoRow()
		})
	}
}

func TestMsgToPeerAtMaxBodyPosts(t *testing.T) {
	f := newFixture(t)
	body := strings.Repeat("<", peer.MaxBody)
	if code, stderr, _ := f.peerMsg(peerHosts, "dispatcher:c1", "peer:halo", body); code != 0 || stderr != "" {
		t.Fatalf("got %d %q", code, stderr)
	}
	f.wantRow(msgWant("dispatcher:c1", "peer:halo", body))
}

func TestMsgSettingsReadOnlyForPeerRecipients(t *testing.T) {
	f := newFixture(t)
	code, _, calls := f.peerMsg(peerHosts, "dispatcher:c1", "dispatcher:c1", "hi")
	if code != 0 || calls != 0 {
		t.Errorf("got %d, %d settings reads", code, calls)
	}
}

// TestMsgReviewSeamRoundCap pins rereview.Cap at send time: a review seam that
// would open a third round is refused for a standard/deep implement session,
// whatever its plan:, and anything that is not a counting round posts.
func TestMsgReviewSeamRoundCap(t *testing.T) {
	r1 := msgRow(worker, "review:c1", `{"seam":"review","review_mode":"full","head":"aaa"}`)
	r2Body := `{"seam":"review","review_mode":"full","rereview":true,"head":"bbb"}`
	r2 := msgRow(worker, "review:c1", r2Body)
	third := `{"seam":"review","review_mode":"full","rereview":true,"head":"ccc"}`
	waiver := msgRow("dispatcher:c1", worker, "waive review-cap")
	two := []string{r1, r2}

	cases := []struct {
		name, doc, body string
		rows            []string
		refused         bool
	}{
		{"second round", standardDoc, r2Body, []string{r1}, false},
		{"third round", standardDoc, third, two, true},
		{"third round, deep", "tier: deep\nkind: implement\nengine: claude\n", third, two, true},
		{"third round, plan required and posted", planDoc, third,
			append([]string{msgRow(worker, "review:c1", `{"seam":"plan","plan_critic_first_pass":"accept"}`)}, two...), true},
		{"third round at the round-2 head, new body", standardDoc, `{"seam":"review","rereview":true,"head":"bbb","review_high":1}`, two, true},
		{"identical re-post", standardDoc, r2Body, two, false},
		{"waived", standardDoc, third, append(two, waiver), false},
		{"after a dispatch", standardDoc, third, append(two, dispatchRow), false},
		{"tagged note", standardDoc, `{"seam":"review","tag":"note"}`, two, false},
		{"unavailable seam", standardDoc, `{"seam":"review","review_mode":"unavailable"}`, two, false},
		{"trivial tier exempt", "tier: trivial\nkind: implement\nengine: claude\n", third, two, false},
		{"review kind exempt", "tier: standard\nkind: review\nengine: claude\n", third, two, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.doc(tc.doc)
			f.log(tc.rows...)
			before := len(f.lines())

			code, stderr := f.msg(worker, "review:c1", tc.body)
			if !tc.refused {
				if code != 0 || stderr != "" || len(f.lines()) != before+1 {
					t.Fatalf("got %d %q, %d rows; want the seam posted", code, stderr, len(f.lines()))
				}
				return
			}
			tier := strings.TrimPrefix(strings.SplitN(tc.doc, "\n", 2)[0], "tier: ")
			want := "crew: msg: refusing the review seam for " + tier +
				" session " + worker + " — " + rereview.Cap(tc.rows, "c1", worker, tc.body) + "\n"
			if code != 1 || stderr != want {
				t.Errorf("got %d %q\nwant 1 %q", code, stderr, want)
			}
			if got := f.lines(); len(got) != before {
				t.Errorf("refused call appended a row: %q", got[before:])
			}
		})
	}
}

// TestMsgReviewSeamRoundCapUnreadableLogFailsClosed pins the cap's own read of
// the crew log: a session with no plan gate still refuses on an unreadable log.
func TestMsgReviewSeamRoundCapUnreadableLogFailsClosed(t *testing.T) {
	skipIfRoot(t)
	f := newFixture(t)
	f.doc(standardDoc)
	f.log(msgRow(worker, "review:c1", `{"seam":"review","head":"aaa"}`))
	if err := os.Chmod(f.paths.Log, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.paths.Log, 0o644) })

	code, stderr := f.msg(worker, "review:c1", `{"seam":"review","head":"bbb"}`)
	if code != 1 || !strings.HasPrefix(stderr, "crew: msg: refusing the review seam for standard session "+worker+" — could not read the crew log for the review round cap") {
		t.Fatalf("got %d %q", code, stderr)
	}
	_ = os.Chmod(f.paths.Log, 0o644)
	if got := f.lines(); len(got) != 1 {
		t.Errorf("refused call appended a row: %q", got)
	}
}
