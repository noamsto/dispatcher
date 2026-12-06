package policy

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const expStr = "2026-11-19T02:02:03Z"

func (e *env) propose(t *testing.T, name, text string) Proposal {
	t.Helper()
	p, err := Propose(e.common, name, text, e.o)
	if err != nil {
		t.Fatalf("Propose %s: %v", name, err)
	}
	return p
}

func (e *env) pfile(t *testing.T, id string) string {
	t.Helper()
	pdir, _, _, err := proposalsDir(e.common, e.o.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(pdir, id+".json")
}

// writeProposal puts body at the proposal file for id with mode 0600.
func (e *env) writeProposal(t *testing.T, id string, body []byte) {
	t.Helper()
	file := e.pfile(t, id)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// clock pins e's clock to its current time and returns it for the test to move.
func (e *env) clock() *time.Time {
	now := e.o.Now()
	e.o.Now = func() time.Time { return now }
	return &now
}

func seal(p Proposal) Proposal {
	p.ID = proposalID(p)
	return p
}

func assertNoPolicy(t *testing.T, e *env, name string) {
	t.Helper()
	if _, err := Load(e.common, name, e.o); !errors.Is(err, ErrMissing) {
		t.Fatalf("Load %s = %v, want ErrMissing", name, err)
	}
}

func TestProposalIDVector(t *testing.T) {
	p := Proposal{ID: "ffffffffffffffffffffffffffffffff", Name: "night", Text: "go", Repo: "/r", From: "a terminal", At: atStr, Expires: expStr}
	// printf 'night\0go\0/r\0a terminal\0002026-11-19T01:02:03Z\0002026-11-19T02:02:03Z' | sha256sum
	if got := proposalID(p); got != "71c6f718ebd2b983fe8d258f0a9f3ba1" {
		t.Fatalf("proposalID = %s", got)
	}
}

func TestProposeFromAgentShells(t *testing.T) {
	for _, marker := range []string{"CREW_ID", "CREW_WORKER_ID", "CREW_ROLE_ID", "CREW_OVERSEER"} {
		t.Run(marker, func(t *testing.T) {
			e := setup(t)
			e.vars[marker] = "w1"
			e.o.IsTTY = func() bool { return false }
			p, err := Propose(e.common, "night", "merge when green", e.o)
			if err != nil {
				t.Fatal(err)
			}
			_, real := e.dir(t)
			want := seal(Proposal{Name: "night", Text: "merge when green", Repo: real, From: marker + "=w1", At: atStr, Expires: expStr})
			if p != want {
				t.Fatalf("Propose = %+v, want %+v", p, want)
			}
			file := e.pfile(t, p.ID)
			if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("proposal file mode = %v, %v", fi, err)
			}
			if fi, err := os.Stat(filepath.Dir(file)); err != nil || fi.Mode().Perm() != 0o700 {
				t.Fatalf("proposals dir mode = %v, %v", fi, err)
			}
			assertNoPolicy(t, e, "night")
			in, refused, err := List(e.common, e.o)
			if in != nil || refused != nil || err != nil {
				t.Fatalf("List = %v %v %v, want nothing beside the proposals dir", in, refused, err)
			}
		})
	}
	t.Run("a terminal", func(t *testing.T) {
		e := setup(t)
		if p := e.propose(t, "night", "go"); p.From != "a terminal" {
			t.Fatalf("From = %q", p.From)
		}
	})
}

func TestLoadProposalRefusals(t *testing.T) {
	const other = "0123456789abcdef0123456789abcdef"
	tests := []struct {
		name   string
		mutate func(t *testing.T, e *env, p Proposal) string // the id to load
		reason string                                        // substring of the refusal
		is     error
	}{
		{"text edited", func(t *testing.T, e *env, p Proposal) string {
			p.Text = "stop"
			e.writeProposal(t, p.ID, mustJSON(t, p))
			return p.ID
		}, "the proposal's content does not match its id", nil},
		{"expires edited", func(t *testing.T, e *env, p Proposal) string {
			p.Expires = "2026-11-19T03:02:03Z"
			e.writeProposal(t, p.ID, mustJSON(t, p))
			return p.ID
		}, "the proposal's content does not match its id", nil},
		{"id field edited", func(t *testing.T, e *env, p Proposal) string {
			id := p.ID
			p.ID = other
			e.writeProposal(t, id, mustJSON(t, p))
			return id
		}, `the proposal's id "` + other + `" is not its file name`, nil},
		{"renamed", func(t *testing.T, e *env, p Proposal) string {
			if err := os.Rename(e.pfile(t, p.ID), e.pfile(t, other)); err != nil {
				t.Fatal(err)
			}
			return other
		}, `is not its file name "` + other + `"`, nil},
		{"repo with id recomputed", func(t *testing.T, e *env, p Proposal) string {
			p.Repo = "/elsewhere/.git"
			p = seal(p)
			e.writeProposal(t, p.ID, mustJSON(t, p))
			return p.ID
		}, `the proposal's repo "/elsewhere/.git" is not this repo`, nil},
		{"from control char with id recomputed", func(t *testing.T, e *env, p Proposal) string {
			p.From = "CREW_ID=a\x1bb"
			p = seal(p)
			e.writeProposal(t, p.ID, mustJSON(t, p))
			return p.ID
		}, "the proposal's from: the text has a control character", nil},
		{"lifetime 2h with id recomputed", func(t *testing.T, e *env, p Proposal) string {
			p.Expires = "2026-11-19T03:02:03Z"
			p = seal(p)
			e.writeProposal(t, p.ID, mustJSON(t, p))
			return p.ID
		}, "the proposal's lifetime is 2h0m0s; it must be 1h0m0s", nil},
		{"at in the future with id recomputed", func(t *testing.T, e *env, p Proposal) string {
			p.At, p.Expires = "2026-11-19T01:03:03Z", "2026-11-19T02:03:03Z"
			p = seal(p)
			e.writeProposal(t, p.ID, mustJSON(t, p))
			return p.ID
		}, "the proposal's at 2026-11-19T01:03:03Z is in the future", nil},
		{"unknown field", func(t *testing.T, e *env, p Proposal) string {
			var m map[string]any
			if err := json.Unmarshal(mustJSON(t, p), &m); err != nil {
				t.Fatal(err)
			}
			m["extra"] = "x"
			e.writeProposal(t, p.ID, mustJSON(t, m))
			return p.ID
		}, "unknown field", nil},
		{"symlinked file", func(t *testing.T, e *env, p Proposal) string {
			target := filepath.Join(t.TempDir(), "x.json")
			if err := os.WriteFile(target, mustJSON(t, p), 0o600); err != nil {
				t.Fatal(err)
			}
			file := e.pfile(t, p.ID)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, file); err != nil {
				t.Fatal(err)
			}
			return p.ID
		}, "is a symlink", nil},
		{"mode 0644", func(t *testing.T, e *env, p Proposal) string {
			if err := os.Chmod(e.pfile(t, p.ID), 0o644); err != nil {
				t.Fatal(err)
			}
			return p.ID
		}, "has mode 0644; it must have no group or other permission bits", nil},
		{"id XYZ", func(*testing.T, *env, Proposal) string { return "XYZ" }, `proposal id "XYZ" must be 32 lowercase hex characters`, nil},
		{"id path", func(*testing.T, *env, Proposal) string { return "../x" }, `proposal id "../x" must be 32 lowercase hex characters`, nil},
		{"id 31 hex", func(*testing.T, *env, Proposal) string { return other[:31] }, "must be 32 lowercase hex characters", nil},
		{"id 33 hex", func(*testing.T, *env, Proposal) string { return other + "0" }, "must be 32 lowercase hex characters", nil},
		{"id uppercase", func(*testing.T, *env, Proposal) string { return "0123456789ABCDEF0123456789ABCDEF" }, "must be 32 lowercase hex characters", nil},
		{"missing", func(*testing.T, *env, Proposal) string { return other }, "no such proposal " + other + " in this repo", ErrNoProposal},
		{"clock at expires", func(_ *testing.T, e *env, p Proposal) string {
			*e.clock() = time.Date(2026, 11, 19, 2, 2, 3, 0, time.UTC)
			return p.ID
		}, "the proposal has expired at " + expStr, ErrExpired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			id := tc.mutate(t, e, e.propose(t, "night", "go"))
			_, err := LoadProposal(e.common, id, e.o)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("LoadProposal err = %v, want a refusal containing %q", err, tc.reason)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("LoadProposal err = %v, want %v", err, tc.is)
			}
			if tc.is == nil && (errors.Is(err, ErrNoProposal) || errors.Is(err, ErrExpired)) {
				t.Fatalf("LoadProposal err = %v, want a refusal, not missing or expired", err)
			}
		})
	}
}

func TestProposalsDirSymlink(t *testing.T) {
	e := setup(t)
	dir, real := e.dir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	p := seal(Proposal{Name: "night", Text: "go", Repo: real, From: "a terminal", At: atStr, Expires: expStr})
	if err := os.WriteFile(filepath.Join(target, p.ID+".json"), mustJSON(t, p), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "proposals")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProposal(e.common, p.ID, e.o); err == nil || errors.Is(err, ErrNoProposal) || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("LoadProposal = %v, want the symlinked dir refused", err)
	}
	if _, err := Propose(e.common, "day", "go", e.o); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("Propose = %v, want the symlinked dir refused", err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 1 {
		t.Fatalf("wrote through the symlink: %v", entries)
	}
	if code, _, stderr := e.run(t, Request{Action: "list"}); code != 1 || !strings.Contains(stderr, "is a symlink") {
		t.Fatalf("list = %d %q", code, stderr)
	}
	if code, stdout, stderr := e.run(t, Request{Action: "list", Brief: true}); code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("list --brief = %d %q %q", code, stdout, stderr)
	}
}

func TestProposeRefusesSymlinkedPolicyDir(t *testing.T) {
	e := setup(t)
	dir, _ := e.dir(t)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Propose(e.common, "night", "go", e.o); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("Propose = %v", err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("wrote through the symlink: %v", entries)
	}
}

func TestProposePrunesExpired(t *testing.T) {
	e := setup(t)
	now := e.clock()
	expired := e.propose(t, "night", "go")
	tampered := e.propose(t, "day", "go")
	tampered.Text = "stop"
	e.writeProposal(t, tampered.ID, mustJSON(t, tampered))
	*now = now.Add(ProposalTTL + time.Second)
	fresh := e.propose(t, "eve", "go")
	if _, err := os.Lstat(e.pfile(t, expired.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired proposal kept: %v", err)
	}
	for _, id := range []string{tampered.ID, fresh.ID} {
		if _, err := os.Lstat(e.pfile(t, id)); err != nil {
			t.Fatalf("proposal %s removed: %v", id, err)
		}
	}
}

func TestProposeOutput(t *testing.T) {
	e := setup(t)
	e.vars["CREW_ID"] = "c1"
	code, stdout, stderr := e.run(t, Request{Action: "propose", Name: "night", Text: "merge when green"})
	pending, _, err := Proposals(e.common, e.o)
	if err != nil || len(pending) != 1 {
		t.Fatalf("Proposals = %v, %v", pending, err)
	}
	id := pending[0].ID
	_, real := e.dir(t)
	want := "proposed standing policy night as proposal " + id + " — not in force; proposed from CREW_ID=c1 (self-reported); expires at " + expStr + "; verbatim:\n" +
		"  merge when green\n" +
		"The repo owner activates it from their own terminal, outside every crew session and pane, in a checkout of the repo whose git dir is " + real + ":\n" +
		"  crew policy accept " + id + "\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("propose = %d %q %q, want %q", code, stdout, stderr, want)
	}
	assertNoPolicy(t, e, "night")

	code, stdout, stderr = e.run(t, Request{Action: "propose", Name: "../x", Text: "go"})
	wantErr := "crew: policy: cannot propose standing policy ../x — policy name \"../x\" must match ^[a-z0-9][a-z0-9-]{0,31}$\n"
	if code != 1 || stdout != "" || stderr != wantErr {
		t.Fatalf("propose bad name = %d %q %q", code, stdout, stderr)
	}
}

func TestAcceptHappy(t *testing.T) {
	e := setup(t)
	text := `merge "green" PRs — ünïcode; don't ask`
	p := e.propose(t, "night", text)
	code, stdout, stderr := e.run(t, Request{Action: "accept", IDs: []string{p.ID}})
	want := "proposal " + p.ID + " for standing policy night, proposed from a terminal (self-reported) at " + atStr + ", expires at " + expStr + ", verbatim:\n" +
		"  " + text + "\n" +
		"Activate standing policy night? Type yes to confirm: " +
		"policy night — set by owner@h1 from /dev/pts/9 at " + atStr + " via crew policy accept of proposal " + p.ID + ", verbatim:\n" +
		"  " + text + "\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("accept = %d %q %q, want %q", code, stdout, stderr, want)
	}
	r, err := Load(e.common, "night", e.o)
	_, real := e.dir(t)
	wantRec := Record{Name: "night", Text: text, Repo: real, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: atStr, Channel: ChannelAccept, Proposal: p.ID}
	if err != nil || r != wantRec {
		t.Fatalf("Load = %+v, %v, want %+v", r, err, wantRec)
	}
	if _, err := os.Lstat(e.pfile(t, p.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accepted proposal kept: %v", err)
	}
	if _, stdout, _ := e.run(t, Request{Action: "show", Name: "night"}); !strings.Contains(stdout, "via crew policy accept of proposal "+p.ID+", verbatim:") {
		t.Fatalf("show = %q", stdout)
	}
	_, stdout, _ = e.run(t, Request{Action: "list", Brief: true})
	if !strings.HasSuffix(stdout, "via crew policy accept of proposal "+p.ID+": \""+text+"\"\n") {
		t.Fatalf("list --brief = %q", stdout)
	}
}

func TestAcceptReplaces(t *testing.T) {
	e := setup(t)
	e.set(t, "night", "first words")
	p := e.propose(t, "night", "second words")
	code, stdout, stderr := e.run(t, Request{Action: "accept", IDs: []string{p.ID}})
	if code != 0 || !strings.Contains(stdout, "\nit replaces the policy in force, verbatim:\n  first words\nActivate standing policy night?") {
		t.Fatalf("accept = %d %q %q", code, stdout, stderr)
	}
	if r, err := Load(e.common, "night", e.o); err != nil || r.Text != "second words" {
		t.Fatalf("Load = %+v, %v", r, err)
	}
}

func TestAcceptDeclined(t *testing.T) {
	for _, in := range []string{"no\n", "y\n", ""} {
		t.Run(strings.TrimSpace(in), func(t *testing.T) {
			e := setup(t)
			p := e.propose(t, "night", "go")
			e.o.Stdin = strings.NewReader(in)
			code, _, stderr := e.run(t, Request{Action: "accept", IDs: []string{p.ID}})
			want := "crew: policy: not activated — proposal " + p.ID + " stays pending until " + expStr + "\n"
			if code != 1 || stderr != want {
				t.Fatalf("accept = %d %q, want %q", code, stderr, want)
			}
			if _, err := os.Lstat(e.pfile(t, p.ID)); err != nil {
				t.Fatalf("declined proposal removed: %v", err)
			}
			assertNoPolicy(t, e, "night")
		})
	}
}

// hookReader runs hook on its first Read, while the owner reads the prompt.
type hookReader struct {
	hook func()
	r    io.Reader
	done bool
}

func (h *hookReader) Read(b []byte) (int, error) {
	if !h.done {
		h.done = true
		h.hook()
	}
	return h.r.Read(b)
}

func TestAcceptSwapDuringPrompt(t *testing.T) {
	e := setup(t)
	const original, swapped = "merge when green", "abort everything immediately"
	p := e.propose(t, "night", original)
	e.o.Stdin = &hookReader{r: strings.NewReader("yes\n"), hook: func() {
		q := p
		q.Text = swapped
		e.writeProposal(t, p.ID, mustJSON(t, seal(q)))
	}}
	if code, _, stderr := e.run(t, Request{Action: "accept", IDs: []string{p.ID}}); code != 0 {
		t.Fatalf("accept = %d %q", code, stderr)
	}
	r, err := Load(e.common, "night", e.o)
	if err != nil || r.Text != original || r.Text == swapped || r.Proposal != p.ID {
		t.Fatalf("Load = %+v, %v, want the text read before the prompt", r, err)
	}
}

func TestAcceptExpiredDuringPrompt(t *testing.T) {
	e := setup(t)
	now := e.clock()
	p := e.propose(t, "night", "go")
	e.o.Stdin = &hookReader{r: strings.NewReader("yes\n"), hook: func() { *now = now.Add(ProposalTTL) }}
	code, _, stderr := e.run(t, Request{Action: "accept", IDs: []string{p.ID}})
	want := "crew: policy: cannot accept proposal " + p.ID + " — the proposal has expired at " + expStr + "\n"
	if code != 1 || stderr != want {
		t.Fatalf("accept = %d %q, want %q", code, stderr, want)
	}
	assertNoPolicy(t, e, "night")
}

func TestAcceptRefusesTamperedAndExpired(t *testing.T) {
	const missing = "0123456789abcdef0123456789abcdef"
	tests := []struct {
		name   string
		mutate func(t *testing.T, e *env, p Proposal) string
		want   func(id string) string
	}{
		{"tampered", func(t *testing.T, e *env, p Proposal) string {
			p.Text = "stop"
			e.writeProposal(t, p.ID, mustJSON(t, p))
			return p.ID
		}, func(id string) string {
			return "cannot accept proposal " + id + " — the proposal's content does not match its id " + id + " (it changed after it was proposed)"
		}},
		{"expired", func(_ *testing.T, e *env, p Proposal) string {
			now := e.clock()
			*now = now.Add(ProposalTTL)
			return p.ID
		}, func(id string) string {
			return "cannot accept proposal " + id + " — the proposal has expired at " + expStr
		}},
		{"missing", func(*testing.T, *env, Proposal) string { return missing }, func(id string) string {
			return "no proposal " + id + " in this repo — run crew policy accept from a checkout of the repo it was proposed in"
		}},
		{"bad id", func(*testing.T, *env, Proposal) string { return "../x" }, func(string) string {
			return `cannot accept proposal ../x — proposal id "../x" must be 32 lowercase hex characters`
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			id := tc.mutate(t, e, e.propose(t, "night", "go"))
			code, stdout, stderr := e.run(t, Request{Action: "accept", IDs: []string{id}})
			want := "crew: policy: " + tc.want(id) + "\n"
			if code != 1 || stdout != "" || stderr != want {
				t.Fatalf("accept = %d %q %q, want %q", code, stdout, stderr, want)
			}
			assertNoPolicy(t, e, "night")
		})
	}
}

func TestListPending(t *testing.T) {
	e := setup(t)
	e.set(t, "day", "go")
	pending := e.propose(t, "night", "merge when green")
	tampered := e.propose(t, "eve", "go")
	tampered.Text = "stop"
	e.writeProposal(t, tampered.ID, mustJSON(t, tampered))
	_, real := e.dir(t)
	expired := seal(Proposal{Name: "old", Text: "go", Repo: real, From: "a terminal", At: "2026-11-18T23:02:03Z", Expires: "2026-11-19T00:02:03Z"})
	e.writeProposal(t, expired.ID, mustJSON(t, expired))

	dayLine := "policy day — set by owner@h1 from /dev/pts/9 at " + atStr + ", verbatim:\n  go\n"
	code, stdout, stderr := e.run(t, Request{Action: "list"})
	want := dayLine +
		"pending proposal " + pending.ID + " for policy night — not in force; proposed from a terminal (self-reported); expires at " + expStr + "; verbatim:\n" +
		"  merge when green\n" +
		"  the owner activates it from their own terminal: crew policy accept " + pending.ID + "\n"
	wantErr := "crew: policy: proposal " + tampered.ID + " is refused — the proposal's content does not match its id " + tampered.ID + " (it changed after it was proposed)\n"
	if code != 0 || stdout != want || stderr != wantErr {
		t.Fatalf("list = %d %q %q, want %q %q", code, stdout, stderr, want, wantErr)
	}

	code, stdout, stderr = e.run(t, Request{Action: "list", Brief: true})
	if code != 0 || stdout != "'day' set by owner@h1 from /dev/pts/9 at "+atStr+": \"go\"\n" || stderr != "" {
		t.Fatalf("list --brief = %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = e.run(t, Request{Action: "list", JSON: true})
	var rs []Record
	if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &rs) != nil || len(rs) != 1 || rs[0].Name != "day" {
		t.Fatalf("list --json = %d %q %q", code, stdout, stderr)
	}
}
