package policy

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

// gitRepo is a fresh git checkout under t.TempDir(), isolated from any
// enclosing repo and inherited git environment.
func gitRepo(t *testing.T) string {
	t.Helper()
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(repo))
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v\n%s", err, out)
	}
	return repo
}

func commonOf(repo string) string { return filepath.Join(repo, ".git") }

// batch is two git repos, each holding one pending proposal.
type batch struct {
	*env
	a, b   string // repo checkouts
	pa, pb Proposal
}

func emptyBatch(t *testing.T) *batch {
	t.Helper()
	e := setup(t)
	return &batch{env: e, a: gitRepo(t), b: gitRepo(t)}
}

func newBatch(t *testing.T) *batch {
	t.Helper()
	x := emptyBatch(t)
	x.pa = x.proposeIn(t, x.a, "night", "merge when green")
	x.pb = x.proposeIn(t, x.b, "day", "ask before merging")
	return x
}

func (x *batch) proposeIn(t *testing.T, repo, name, text string) Proposal {
	t.Helper()
	p, err := Propose(commonOf(repo), name, text, x.o)
	if err != nil {
		t.Fatalf("Propose %s in %s: %v", name, repo, err)
	}
	return p
}

func (x *batch) req() Request {
	return Request{Action: "accept", IDs: []string{x.pa.ID, x.pb.ID}, Repos: []string{x.a, x.b}}
}

// assertPending checks each proposal file is still on disk; unlike
// LoadProposal it holds for expired or tampered proposals too.
func (x *batch) assertPending(t *testing.T, repo string, ids ...string) {
	t.Helper()
	pdir, _, _, err := proposalsDir(commonOf(repo), x.o.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := os.Lstat(filepath.Join(pdir, id+".json")); err != nil {
			t.Fatalf("proposal %s in %s is no longer pending: %v", id, repo, err)
		}
	}
}

func (x *batch) assertNoRecord(t *testing.T, repo, name string) {
	t.Helper()
	if _, err := Load(commonOf(repo), name, x.o); !errors.Is(err, ErrMissing) {
		t.Fatalf("Load %s in %s = %v, want ErrMissing", name, repo, err)
	}
}

func (x *batch) assertUntouched(t *testing.T) {
	t.Helper()
	x.assertPending(t, x.a, x.pa.ID)
	x.assertPending(t, x.b, x.pb.ID)
	x.assertNoRecord(t, x.a, "night")
	x.assertNoRecord(t, x.b, "day")
}

func TestAcceptAcrossRepos(t *testing.T) {
	x := newBatch(t)
	sub := filepath.Join(x.a, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := x.run(t, Request{
		Action: "accept", IDs: []string{x.pa.ID, x.pb.ID}, Repos: []string{x.a, sub, x.b},
	})
	if code != 0 || stderr != "" {
		t.Fatalf("accept = %d %q %q", code, stdout, stderr)
	}
	ia, ib := strings.Index(stdout, "in repo "+x.a+":"), strings.Index(stdout, "in repo "+x.b+":")
	if ia < 0 || ib < 0 || ia > ib {
		t.Fatalf("repo headers missing or out of order: %q", stdout)
	}
	for _, s := range []string{"merge when green", "ask before merging", "Activate 2 standing policies in 2 repos?"} {
		if !strings.Contains(stdout, s) {
			t.Fatalf("stdout lacks %q: %q", s, stdout)
		}
	}
	if n := strings.Count(stdout, "Type yes to confirm"); n != 1 {
		t.Fatalf("%d confirmations, want 1: %q", n, stdout)
	}
	for _, c := range []struct {
		repo, name string
		p          Proposal
	}{{x.a, "night", x.pa}, {x.b, "day", x.pb}} {
		r, err := Load(commonOf(c.repo), c.name, x.o)
		if err != nil || r.Channel != ChannelAccept || r.Proposal != c.p.ID {
			t.Fatalf("Load %s = %+v, %v", c.name, r, err)
		}
		if !strings.Contains(stdout, "via crew policy accept of proposal "+c.p.ID) {
			t.Fatalf("no provenance line for %s: %q", c.p.ID, stdout)
		}
		if _, err := LoadProposal(commonOf(c.repo), c.p.ID, x.o); !errors.Is(err, ErrNoProposal) {
			t.Fatalf("accepted proposal %s kept: %v", c.p.ID, err)
		}
	}
}

func TestAcceptSeveralIDsInCwdRepo(t *testing.T) {
	e := setup(t)
	now := e.clock()
	p1 := e.propose(t, "night", "merge when green")
	*now = now.Add(time.Second)
	p2 := e.propose(t, "day", "merge by day")
	code, stdout, stderr := e.run(t, Request{Action: "accept", IDs: []string{p1.ID, p2.ID}})
	if code != 0 || stderr != "" {
		t.Fatalf("accept = %d %q %q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "Activate 2 standing policies in 1 repo? Type yes to confirm: ") {
		t.Fatalf("stdout lacks batch prompt: %q", stdout)
	}
	if n := strings.Count(stdout, "Type yes to confirm"); n != 1 {
		t.Fatalf("%d confirmations, want 1: %q", n, stdout)
	}
	for _, c := range []struct {
		name string
		p    Proposal
	}{{"night", p1}, {"day", p2}} {
		r, err := Load(e.common, c.name, e.o)
		if err != nil || r.Channel != ChannelAccept || r.Proposal != c.p.ID {
			t.Fatalf("Load %s = %+v, %v", c.name, r, err)
		}
		if _, err := os.Lstat(e.pfile(t, c.p.ID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("accepted proposal %s kept: %v", c.p.ID, err)
		}
	}
}

func TestAcceptBatchRefusals(t *testing.T) {
	type tc struct {
		name   string
		mutate func(t *testing.T, x *batch) Request
		want   string // %PB% expands to B's proposal id
		not    string
	}
	cases := []tc{
		{name: "not a terminal", want: "stdin is not a terminal", mutate: func(t *testing.T, x *batch) Request {
			x.o.IsTTY = func() bool { return false }
			return x.req()
		}},
		{name: "stamped crew pane", want: "this is a crew pane", mutate: func(t *testing.T, x *batch) Request {
			x.o.Sender.Tmux = &tmuxtest.Fake{Out: map[string]string{"list-panes": "100\x1ffeat/x\x1flead\x1fc1\x1f@1\x1f%1\n"}}
			return x.req()
		}},
		{name: "expired proposal", want: "has expired", mutate: func(t *testing.T, x *batch) Request {
			now := x.clock()
			*now = now.Add(ProposalTTL)
			return x.req()
		}},
		{name: "proposal outside the requested set", want: "no proposal %PB% in the requested repos", mutate: func(t *testing.T, x *batch) Request {
			r := x.req()
			r.Repos = []string{x.a}
			return r
		}},
		{name: "repo is not a git repo", want: "is not in a git repo", mutate: func(t *testing.T, x *batch) Request {
			r := x.req()
			r.Repos = append(r.Repos, t.TempDir())
			return r
		}},
		{name: "id named twice", want: "is named twice", mutate: func(t *testing.T, x *batch) Request {
			r := x.req()
			r.IDs = append(r.IDs, x.pa.ID)
			return r
		}},
		{name: "non-hex id in batch form", want: "must be 32 lowercase hex characters", mutate: func(t *testing.T, x *batch) Request {
			r := x.req()
			r.IDs = append(r.IDs, "../etc")
			return r
		}},
		{name: "two proposals for one name in a repo", want: "both set standing policy night", mutate: func(t *testing.T, x *batch) Request {
			now := x.clock()
			*now = now.Add(time.Second)
			p := x.proposeIn(t, x.a, "night", "something else")
			r := x.req()
			r.IDs = append(r.IDs, p.ID)
			return r
		}},
		{name: "tampered proposal in B", want: "cannot accept proposal %PB%", mutate: func(t *testing.T, x *batch) Request {
			pdir, _, _, err := proposalsDir(commonOf(x.b), x.o.Getenv)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(pdir, x.pb.ID+".json")
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			edited := strings.Replace(string(body), "ask before merging", "abort everything now", 1)
			if edited == string(body) {
				t.Fatal("tamper edit did not apply")
			}
			if err := os.WriteFile(file, []byte(edited), 0o600); err != nil {
				t.Fatal(err)
			}
			return x.req()
		}},
		{name: "owner marker beats bad repo", want: "CREW_WORKER_ID is set", not: "is not in a git repo", mutate: func(t *testing.T, x *batch) Request {
			x.vars["CREW_WORKER_ID"] = "w1"
			r := x.req()
			r.Repos = append(r.Repos, t.TempDir())
			return r
		}},
	}
	for _, m := range ownerMarkers {
		cases = append(cases, tc{name: "marker " + m.name, want: m.name + " is set", mutate: func(t *testing.T, x *batch) Request {
			x.vars[m.name] = "1"
			return x.req()
		}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newBatch(t)
			req := c.mutate(t, x)
			want := strings.ReplaceAll(c.want, "%PB%", x.pb.ID)
			code, stdout, stderr := x.run(t, req)
			if code != 1 || !strings.Contains(stderr, want) {
				t.Fatalf("accept = %d %q, want exit 1 with %q", code, stderr, want)
			}
			if c.not != "" && strings.Contains(stderr, c.not) {
				t.Fatalf("stderr %q contains %q", stderr, c.not)
			}
			if strings.Contains(stdout, "Type yes") {
				t.Fatalf("prompted before refusing: %q", stdout)
			}
			x.assertUntouched(t)
		})
	}
}

func TestAcceptBatchDeclined(t *testing.T) {
	x := newBatch(t)
	x.o.Stdin = strings.NewReader("no\n")
	code, _, stderr := x.run(t, x.req())
	if code != 1 || !strings.Contains(stderr, "not activated — proposals stay pending:") ||
		!strings.Contains(stderr, x.pa.ID) || !strings.Contains(stderr, x.pb.ID) {
		t.Fatalf("accept = %d %q", code, stderr)
	}
	x.assertUntouched(t)
}

func TestAcceptBatchExpiredDuringPrompt(t *testing.T) {
	x := emptyBatch(t)
	now := x.clock()
	x.pa = x.proposeIn(t, x.a, "night", "merge when green")
	*now = now.Add(time.Minute)
	x.pb = x.proposeIn(t, x.b, "day", "ask before merging")
	x.o.Stdin = &hookReader{r: strings.NewReader("yes\n"), hook: func() {
		*now = now.Add(ProposalTTL - time.Minute)
	}}
	code, _, stderr := x.run(t, x.req())
	if code != 1 || !strings.Contains(stderr, "nothing activated") {
		t.Fatalf("accept = %d %q", code, stderr)
	}
	x.assertNoRecord(t, x.a, "night")
	x.assertNoRecord(t, x.b, "day")
	x.assertPending(t, x.a, x.pa.ID)
	x.assertPending(t, x.b, x.pb.ID)
}

func TestAcceptBatchStampFailure(t *testing.T) {
	x := newBatch(t)
	x.o.Hostname = func() (string, error) { return "", errors.New("no hostname") }
	code, _, stderr := x.run(t, x.req())
	if code != 1 || !strings.Contains(stderr, "nothing activated") {
		t.Fatalf("accept = %d %q", code, stderr)
	}
	x.assertUntouched(t)
}

func TestAcceptBatchWriteFailure(t *testing.T) {
	x := newBatch(t)
	dirB, _, err := Dir(commonOf(x.b), x.o.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dirB, "day.json")
	if err := os.MkdirAll(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocker, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := x.run(t, Request{Action: "accept", IDs: []string{x.pa.ID, x.pb.ID}, Repos: []string{x.a, x.b}})
	want := "activated " + x.pa.ID + "; not activated, still pending: " + x.pb.ID + " — "
	if code != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("accept = %d %q, want %q", code, stderr, want)
	}
	r, err := Load(commonOf(x.a), "night", x.o)
	if err != nil || r.Channel != ChannelAccept || r.Proposal != x.pa.ID {
		t.Fatalf("Load night = %+v, %v", r, err)
	}
	if _, err := LoadProposal(commonOf(x.a), x.pa.ID, x.o); !errors.Is(err, ErrNoProposal) {
		t.Fatalf("A's proposal kept: %v", err)
	}
	x.assertPending(t, x.b, x.pb.ID)
}
