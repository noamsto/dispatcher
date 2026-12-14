package status

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// passDoc lets any pr_open/done through the gate (a review session), and
// gatedDoc refuses one with no seams: which of the two the gate read is visible
// in its verdict.
const (
	passDoc  = "tier: standard\nkind: review\nengine: claude\n"
	gatedDoc = standardDoc
)

// trustedStore is a layout-2 crew whose log sits under a state root, the
// repo dispatch named, and a planted repo a worker can cd into.
type trustedStore struct {
	f      *fixture
	state  string // the state root
	real   string // the dispatched repo's git common dir
	plant  string // the planted checkout's toplevel
	crewLg string // the crew's log under the state root
}

func newTrustedStore(t *testing.T) *trustedStore {
	t.Helper()
	f := newFixture(t)
	s := &trustedStore{f: f, state: f.top + "/xdg/crew", real: f.top + "/real/.git", plant: f.top + "/plant"}
	t.Setenv("XDG_STATE_HOME", f.top+"/xdg")
	gitInit(t, s.plant)
	dir := bus.StoreDir(s.state, crewID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/meta.json", []byte(`{"layout":2,"id":"`+crewID+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s.crewLg = dir + "/events.jsonl"
	writeFile(t, s.real+"/crew/tasks/feat/x", passDoc)
	// The planted record is a directory: reading it is an error naming it.
	if err := os.MkdirAll(s.plant+"/.git/crew/tasks/feat/x", 0o755); err != nil {
		t.Fatal(err)
	}
	f.doc(gatedDoc)
	return s
}

func (s *trustedStore) dispatched() {
	s.f.t.Helper()
	writeFile(s.f.t, s.crewLg, `{"ts":1,"crew_id":"`+crewID+`","kind":"dispatch","repo":"`+s.real+`","branch":"feat/x","worker_id":"`+worker+`"}`+"\n")
}

// locate is the bus as `crew status` resolves it from cwd.
func (s *trustedStore) locate(cwd string) {
	s.f.t.Helper()
	p, err := bus.Locate(s.f.t.Context(), cwd)
	if err != nil {
		s.f.t.Fatal(err)
	}
	if p.State != s.state {
		s.f.t.Fatalf("state root %q, want %q", p.State, s.state)
	}
	s.f.paths = p
}

func (s *trustedStore) rows() int {
	data, err := os.ReadFile(s.crewLg)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "\n")
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "init", "-q", dir)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A worker that runs crew status from a planted checkout, or from a worktree
// whose .git file it pointed at one, still reads the record of the repo its
// dispatch row names, and never the planted one.
func TestGateWorkerStorePinnedByDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		cwd  func(s *trustedStore) string
	}{
		{"planted git init cwd", func(s *trustedStore) string { return s.plant }},
		{"rewritten worktree .git file", func(s *trustedStore) string {
			wt := s.f.top + "/wt"
			writeFile(s.f.t, wt+"/.git", "gitdir: "+s.plant+"/.git\n")
			return wt
		}},
	} {
		for _, state := range []string{"pr_open", "done"} {
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				s := newTrustedStore(t)
				s.dispatched()
				s.locate(tc.cwd(s))
				if got, want := s.f.paths.Common, s.plant+"/.git"; got != want {
					t.Fatalf("cwd resolved common dir %q, want the planted %q", got, want)
				}
				before := s.rows()
				code, stderr := s.f.status(worker, state)
				if code != 0 || stderr != "" {
					t.Fatalf("got %d %q, want the dispatched record's pass", code, stderr)
				}
				if s.rows() != before+1 {
					t.Errorf("row not appended to the crew log")
				}
			})
		}
	}
}

// The same planted cwd with no dispatch row naming the repo refuses, naming
// why, rather than reading the planted record or the worktree doc.
func TestGateWorkerStoreUnpinnedRefuses(t *testing.T) {
	for _, state := range []string{"pr_open", "done"} {
		t.Run(state, func(t *testing.T) {
			s := newTrustedStore(t)
			s.locate(s.plant)
			code, stderr := s.f.status(worker, state)
			want := "crew: refusing " + state + " for " + worker + " — cannot read the dispatched task record: no dispatch or resume row of crew " + crewID + " names the repo of branch feat/x, and the worktree WORKER_TASK.md is the worker's to edit\n"
			if code != 1 || stderr != want {
				t.Errorf("got %d %q\nwant 1 %q", code, stderr, want)
			}
			if s.rows() != 0 {
				t.Errorf("refused call appended a row")
			}
		})
	}
}

// A worker with no resolvable repo dir at all (a layout-2 crew resolved
// outside any checkout) refuses even though its worktree WORKER_TASK.md would
// pass; the msg review-seam gate refuses the same way.
func TestGateWorkerNoRepoDirIgnoresWorktreeDoc(t *testing.T) {
	s := newTrustedStore(t)
	s.f.doc(passDoc)
	s.f.paths = bus.StatePaths(s.state)
	why := "cannot read the dispatched task record: no dispatch or resume row of crew " + crewID + " names the repo of branch feat/x, and the worktree WORKER_TASK.md is the worker's to edit\n"

	code, stderr := s.f.status(worker, "pr_open")
	if want := "crew: refusing pr_open for " + worker + " — " + why; code != 1 || stderr != want {
		t.Errorf("status: got %d %q\nwant 1 %q", code, stderr, want)
	}
	var buf bytes.Buffer
	code = RunMsg(t.Context(), MsgRequest{From: worker, To: "review:" + crewID, Body: `{"seam":"review","review_mode":"full"}`}, s.f.paths, &buf, s.f.opts())
	if want := "crew: msg: refusing the review seam for " + worker + " — " + why; code != 1 || buf.String() != want {
		t.Errorf("msg: got %d %q\nwant 1 %q", code, buf.String(), want)
	}
	if s.rows() != 0 {
		t.Errorf("refused calls appended a row")
	}
}
