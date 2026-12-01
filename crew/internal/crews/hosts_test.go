package crews

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/repos"
)

// gitCommon is a resolved `<dir>/<name>/.git` with an empty bus log, so it
// passes repos.IndexProblem.
func gitCommon(t *testing.T, dir, name string) bus.Paths {
	t.Helper()
	p := bus.PathsFor(filepath.Join(dir, name, ".git"))
	writeLog(t, p, "")
	return p
}

func TestRunLegacyAllRepos(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	a, b, c := gitCommon(t, dir, "a"), gitCommon(t, dir, "b"), gitCommon(t, dir, "c")
	crewDir(t, a, "c1", "4321\n")
	crewDir(t, a, "c2", "8888\n")
	crewDir(t, b, "c3", "4321\n")
	crewDir(t, b, "c-l2", "4321\n")
	home := b.Common
	m := bus.Meta{ID: "c-l2", HomeRepo: &home, HomeHost: "h", CreatedBy: "register"}
	if err := bus.CreateMeta(state, m); err != nil {
		t.Fatal(err)
	}
	crewDir(t, c, "c4", "4321\n")
	notGit := filepath.Join(dir, "plain")
	if err := os.MkdirAll(notGit, 0o755); err != nil {
		t.Fatal(err)
	}

	found := []repos.Repo{
		{Common: b.Common, Status: repos.StatusOK},
		{Common: a.Common, Status: repos.StatusNoBus},
		{Common: filepath.Join(dir, "gone", ".git"), Status: repos.StatusGone},
	}
	// a is found and indexed; c and the junk entries are index-only.
	indexed := []string{a.Common, c.Common, "rel/.git", notGit}
	o := opts(map[int]bool{4321: true}, nil)
	o.State = state
	var out, errB bytes.Buffer
	code := RunLegacyAllRepos(found, indexed, nil, &out, &errB, o)
	want := a.Common + "\tc1\n" + b.Common + "\tc3\n" + c.Common + "\tc4\n"
	if code != 1 || out.String() != want {
		t.Errorf("code %d, stdout %q; want 1, %q", code, out.String(), want)
	}
	wantErr := "crew: crews --legacy: rel/.git: skipped (not an absolute path)\n" +
		"crew: crews --legacy: " + notGit + ": skipped (not a .git dir)\n"
	if errB.String() != wantErr {
		t.Errorf("stderr %q, want %q", errB.String(), wantErr)
	}

	// A gone index entry is a repo that no longer exists: nothing to look at.
	out.Reset()
	errB.Reset()
	gone := filepath.Join(dir, "vanished", ".git")
	if code := RunLegacyAllRepos(nil, []string{gone}, nil, &out, &errB, o); code != 0 || out.Len() != 0 {
		t.Errorf("gone entry: code %d, stdout %q; want 0, empty", code, out.String())
	}
}

// TestRunLegacyAllReposProblems: a discovery or index problem fails the gate
// (exit 1) and is printed, while the found crews are still listed.
func TestRunLegacyAllReposProblems(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := gitCommon(t, dir, "a")
	crewDir(t, a, "c1", "4321\n")
	missingRoot := filepath.Join(dir, "missing")
	badIndex := filepath.Join(dir, "state", "repos", "bogus")
	problems := []string{
		missingRoot + " is not a directory",
		badIndex + ": cannot read header",
	}

	found := []repos.Repo{{Common: a.Common, Status: repos.StatusOK}}
	var out, errB bytes.Buffer
	code := RunLegacyAllRepos(found, nil, problems, &out, &errB, opts(map[int]bool{4321: true}, nil))
	if code != 1 || out.String() != a.Common+"\tc1\n" {
		t.Errorf("code %d, stdout %q; want 1, %q", code, out.String(), a.Common+"\tc1\n")
	}
	wantErr := "crew: crews --legacy: " + problems[0] + "\n" +
		"crew: crews --legacy: " + problems[1] + "\n"
	if errB.String() != wantErr {
		t.Errorf("stderr %q, want %q", errB.String(), wantErr)
	}
}

// fakeRunner answers each host from a table and records every call.
type fakeRunner struct {
	mu      sync.Mutex
	calls   map[string][]string
	answers map[string]farAnswer
}

type farAnswer struct {
	out string
	rc  int
	// block waits for the context to end, then returns rc.
	block bool
}

func (f *fakeRunner) run(ctx context.Context, host string, argv []string, stdout, stderr io.Writer) int {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string][]string{}
	}
	f.calls[host] = argv
	a := f.answers[host]
	f.mu.Unlock()
	_, _ = io.WriteString(stderr, "far noise\n")
	if a.block {
		<-ctx.Done()
		return a.rc
	}
	if _, err := io.WriteString(stdout, a.out); err != nil {
		return 1
	}
	return a.rc
}

func TestRunLegacyHosts(t *testing.T) {
	argv := []string{"crew", "crews", "--legacy", "--all-repos"}
	settings := []string{"mbp", "mini", "zed"}
	local := func(stdout, stderr io.Writer) int {
		_, _ = io.WriteString(stdout, "/r/.git\tc1\n")
		return 0
	}
	ok := map[string]farAnswer{"zed": {out: "/z/.git\tc9\n"}}
	tests := []struct {
		name      string
		req       HostsRequest
		hosts     []string
		hostsErr  error
		self      string
		selfErr   error
		answers   map[string]farAnswer
		wantOut   string
		wantErr   string
		wantCode  int
		wantCalls []string
	}{
		{name: "a all hosts", req: HostsRequest{All: true}, answers: ok,
			wantOut: "mbp\t/r/.git\tc1\nzed\t/z/.git\tc9\n", wantCalls: []string{"mini", "zed"}},
		{name: "b far rc 255", req: HostsRequest{All: true}, answers: map[string]farAnswer{"zed": {rc: 255}},
			wantOut: "mbp\t/r/.git\tc1\nzed\tunknown\n", wantErr: "crew: crews --legacy: zed: exit 255\n",
			wantCode: 1, wantCalls: []string{"mini", "zed"}},
		{name: "b far refused", req: HostsRequest{Host: "zed"}, answers: map[string]farAnswer{"zed": {rc: 64}},
			wantOut: "zed\tunknown\n", wantErr: "crew: crews --legacy: zed: refused (exit 64): here, or by a crew on zed that predates this query\n",
			wantCode: 1, wantCalls: []string{"zed"}},
		{name: "b far timeout", req: HostsRequest{Host: "zed"}, answers: map[string]farAnswer{"zed": {block: true, rc: 255}},
			wantOut: "zed\tunknown\n", wantErr: "crew: crews --legacy: zed: no answer within 50ms\n",
			wantCode: 1, wantCalls: []string{"zed"}},
		{name: "e far empty", req: HostsRequest{Host: "mini"},
			wantCalls: []string{"mini"}},
		{name: "f hosts unreadable", req: HostsRequest{All: true}, hostsErr: errors.New("boom"),
			wantOut: "mbp\t/r/.git\tc1\n", wantErr: "crew: crews --legacy: settings hosts cannot be read (boom)\n", wantCode: 1},
		{name: "g host mini", req: HostsRequest{Host: "mini"}, answers: map[string]farAnswer{"mini": {out: "/m/.git\tc2\n"}},
			wantOut: "mini\t/m/.git\tc2\n", wantCalls: []string{"mini"}},
		{name: "g host self", req: HostsRequest{Host: "mbp"}, answers: ok, wantOut: "mbp\t/r/.git\tc1\n"},
		{name: "h unknown host", req: HostsRequest{Host: "nope"}, answers: ok,
			wantOut: "nope\tunknown\n", wantErr: "crew: crews --legacy: unknown host 'nope'\n", wantCode: 1},
		{name: "i self unreadable", req: HostsRequest{All: true}, selfErr: errors.New("x"), answers: ok,
			wantOut: "local\t/r/.git\tc1\nzed\t/z/.git\tc9\n", wantCalls: []string{"mbp", "mini", "zed"}},
		{name: "j dotted host", req: HostsRequest{All: true}, hosts: []string{"mbp", "mini.lan"},
			answers: map[string]farAnswer{"mini.lan": {out: "/d/.git\tc5\n"}},
			wantOut: "mbp\t/r/.git\tc1\nmini.lan\t/d/.git\tc5\n", wantCalls: []string{"mini.lan"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hosts := tc.hosts
			if hosts == nil && tc.hostsErr == nil {
				hosts = settings
			}
			self := tc.self
			if self == "" {
				self = "mbp"
			}
			f := &fakeRunner{answers: tc.answers}
			o := HostsOptions{
				Run:     f.run,
				Hosts:   func(context.Context) ([]string, error) { return hosts, tc.hostsErr },
				Self:    func() (string, error) { return self, tc.selfErr },
				Local:   local,
				Timeout: 50 * time.Millisecond,
			}
			var out, errB bytes.Buffer
			code := RunLegacyHosts(t.Context(), tc.req, &out, &errB, o)
			if code != tc.wantCode || out.String() != tc.wantOut || errB.String() != tc.wantErr {
				t.Errorf("code %d, stdout %q, stderr %q; want %d, %q, %q", code, out.String(), errB.String(), tc.wantCode, tc.wantOut, tc.wantErr)
			}
			var called []string
			for h, a := range f.calls {
				called = append(called, h)
				if !slices.Equal(a, argv) {
					t.Errorf("%s argv %q, want %q", h, a, argv)
				}
			}
			slices.Sort(called)
			if !slices.Equal(called, tc.wantCalls) {
				t.Errorf("runner called for %q, want %q", called, tc.wantCalls)
			}
		})
	}
}

// TestRunLegacyHostsRejectsMalformedFarAnswers: any bad line, or an answer over
// the cap, makes the whole host unknown.
func TestRunLegacyHostsRejectsMalformedFarAnswers(t *testing.T) {
	big := strings.Repeat("/r/.git\tc1\n", (1<<20)/11+1)
	for name, tc := range map[string]struct{ out, why string }{
		"relative path": {"/a/.git\tc1\nr/.git\tc2\n", "malformed far answer"},
		"bad crew id":   {"/a/.git\tc 1\n", "malformed far answer"},
		"control char":  {"/a/\x1b[31m.git\tc1\n", "malformed far answer"},
		"8-bit CSI":     {"/a\x9b31m\tid\n", "malformed far answer"},
		"bidi format":   {"/a\u202egnp\tid\n", "malformed far answer"},
		"missing tab":   {"/a/.git c1\n", "malformed far answer"},
		"extra field":   {"/a/.git\tc1\tx\n", "malformed far answer"},
		"empty id":      {"/a/.git\t\n", "malformed far answer"},
		"blank line":    {"\n", "malformed far answer"},
		"no newline":    {"/a/.git\tc1", "malformed far answer"},
		"over cap":      {big, "answer over 1 MiB"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRunner{answers: map[string]farAnswer{"zed": {out: tc.out}}}
			o := HostsOptions{
				Run:   f.run,
				Hosts: func(context.Context) ([]string, error) { return []string{"zed"}, nil },
				Self:  func() (string, error) { return "mbp", nil },
				Local: func(io.Writer, io.Writer) int { return 0 },
			}
			var out, errB bytes.Buffer
			code := RunLegacyHosts(t.Context(), HostsRequest{Host: "zed"}, &out, &errB, o)
			wantErr := "crew: crews --legacy: zed: " + tc.why + "\n"
			if code != 1 || out.String() != "zed\tunknown\n" || errB.String() != wantErr {
				t.Errorf("code %d, stdout %q, stderr %q; want 1, %q, %q", code, out.String(), errB.String(), "zed\tunknown\n", wantErr)
			}
		})
	}
}

// TestRunLegacyHostsLocalFailureIsUnknown: a failing local query reads as
// unknown like any host, never as nothing.
func TestRunLegacyHostsLocalFailureIsUnknown(t *testing.T) {
	o := HostsOptions{
		Run:   (&fakeRunner{}).run,
		Hosts: func(context.Context) ([]string, error) { return []string{"mbp"}, nil },
		Self:  func() (string, error) { return "mbp", nil },
		Local: func(stdout, _ io.Writer) int { _, _ = io.WriteString(stdout, "/r/.git\tc1\n"); return 1 },
	}
	var out, errB bytes.Buffer
	code := RunLegacyHosts(t.Context(), HostsRequest{All: true}, &out, &errB, o)
	if code != 1 || out.String() != "mbp\tunknown\n" || errB.String() != "crew: crews --legacy: mbp: exit 1\n" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errB.String())
	}
}
