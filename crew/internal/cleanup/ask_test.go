package cleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/ownerprompt"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

// popupFx is the fake owner channel: the clients tmux lists and every popup
// the run tried to start.
type popupFx struct {
	clients string
	starts  [][]string
	failure error
}

func (p *popupFx) options(f *fx) Options {
	o := f.opts()
	o.Popup = ownerprompt.Options{
		Tmux: &tmuxtest.Fake{Func: func([]string) (string, error) { return p.clients, nil }},
		Start: func(_ context.Context, args ...string) error {
			p.starts = append(p.starts, args)
			return p.failure
		},
	}
	o.Entry = func() string { return "/bin/crew" }
	return o
}

func (f *fx) ask(p *popupFx, req Request, cwd string) int {
	f.t.Helper()
	f.stdout.Reset()
	f.stderr.Reset()
	return Run(context.Background(), req, cwd, &f.stdout, &f.stderr, p.options(f))
}

// second adds a second stale worktree on feat/s with its own bus rows.
func (f *fx) second() string {
	f.t.Helper()
	wt2 := filepath.Join(f.root, "wt2")
	runGit(f.t, f.main, "worktree", "add", "-q", "-b", "feat/s", wt2)
	if err := os.WriteFile(filepath.Join(wt2, "other.txt"), []byte("scratch\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	var rows []string
	for _, b := range []string{branch, "feat/s"} {
		rows = append(rows,
			`{"ts":1,"crew_id":"c1","kind":"claim-issue","branch":"`+b+`","issue":5}`,
			`{"ts":`+strconv.FormatInt((nowUnix-3*24*3600)*1000, 10)+`,"crew_id":"c1","from":"worker:`+b+`#s1","to":"dispatcher:c1","kind":"status","body":{"state":"failed"}}`)
	}
	if err := os.WriteFile(f.paths.Log, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return wt2
}

const twoClients = "/dev/pts/6\t100\t0\n/dev/pts/7\t200\t0\n/dev/pts/8\t900\t1\n"

func TestAskOpensPopupAndNeverAnswers(t *testing.T) {
	f := newFx(t)
	f.dirty(false)
	f.env["CREW_ID"] = "c1"
	f.env["CREW_WORKER_ID"] = "worker:x#s1"
	f.input = "a\nyes\nr\nr\n"
	p := &popupFx{clients: twoClients}
	if rc := f.ask(p, Request{Ask: true}, f.wt); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, f.stderr.String())
	}
	want := "crew cleanup: asked the owner on tmux client /dev/pts/7 — 1 worktree(s) to review; the answer is theirs, in the popup\n"
	if f.stdout.String() != want {
		t.Fatalf("stdout %q", f.stdout.String())
	}
	if len(p.starts) != 1 {
		t.Fatalf("starts %v", p.starts)
	}
	args := p.starts[0]
	if args[0] != "display-popup" || !slices.Contains(args, "-d") || args[slices.Index(args, "-d")+1] != f.main {
		t.Fatalf("popup args %v", args)
	}
	if tail := args[len(args)-4:]; !slices.Equal(tail, []string{"/bin/crew", "cleanup", "--repo", f.main}) {
		t.Fatalf("popup argv tail %v", tail)
	}
	if _, err := os.Stat(f.wt); err != nil || len(f.archiveDirs()) != 0 {
		t.Fatalf("--ask changed something: %v %v", err, f.archiveDirs())
	}
}

func TestAskWithoutClientPrintsReapLines(t *testing.T) {
	f := newFx(t)
	f.dirty(false)
	p := &popupFx{}
	if rc := f.ask(p, Request{Ask: true}, f.main); rc != 0 {
		t.Fatalf("rc=%d %s", rc, f.stderr.String())
	}
	out := f.stdout.String()
	for _, want := range []string{
		"crew cleanup: no popup — no attached tmux client; run `crew cleanup` in your own terminal, or these lines:\n",
		branch + ":\n  stale: needs human cleanup — uncommitted changes; issue closed\n",
		"  inspect: ", "  remove:  ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if len(p.starts) != 0 {
		t.Fatalf("Start called: %v", p.starts)
	}
	if _, err := os.Stat(f.wt); err != nil {
		t.Fatalf("tree touched: %v", err)
	}
}

func TestAskPopupFailureFallsBack(t *testing.T) {
	f := newFx(t)
	f.dirty(false)
	p := &popupFx{clients: twoClients, failure: errors.New("no space for popup")}
	if rc := f.ask(p, Request{Ask: true}, f.main); rc != 0 {
		t.Fatalf("rc=%d %s", rc, f.stderr.String())
	}
	if !strings.Contains(f.stdout.String(), "crew cleanup: no popup — no space for popup; run") || !strings.Contains(f.stdout.String(), branch+":\n  stale: ") || !strings.Contains(f.stdout.String(), "  remove:  ") {
		t.Fatalf("stdout %s", f.stdout.String())
	}
}

func TestAskNothingToReview(t *testing.T) {
	f := newFx(t)
	p := &popupFx{clients: twoClients}
	if rc := f.ask(p, Request{Ask: true}, f.main); rc != 0 {
		t.Fatalf("rc=%d %s", rc, f.stderr.String())
	}
	if f.stdout.String() != "crew cleanup: nothing to review\n" || len(p.starts) != 0 {
		t.Fatalf("stdout %q starts %v", f.stdout.String(), p.starts)
	}
}

func TestAskFleetPassesFleet(t *testing.T) {
	f := newFx(t)
	p := &popupFx{clients: twoClients}
	argv, dir := p.options(f).askCommand(Request{Ask: true, Fleet: true}, f.main)
	if !slices.Equal(argv, []string{"/bin/crew", "cleanup", "--fleet"}) || dir != f.root {
		t.Fatalf("argv %v dir %q", argv, dir)
	}
	argv, dir = p.options(f).askCommand(Request{Ask: true}, f.main)
	if !slices.Equal(argv, []string{"/bin/crew", "cleanup", "--repo", f.main}) || dir != f.main {
		t.Fatalf("argv %v dir %q", argv, dir)
	}
}

func TestReviewAllAtOnce(t *testing.T) {
	f := newFx(t)
	f.dirty(true)
	wt2 := f.second()
	if err := os.WriteFile(filepath.Join(wt2, "kept.txt"), []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt2, "add", "kept.txt")
	runGit(t, wt2, "commit", "-q", "-m", "only copy of the parser rewrite")
	f.input = "a\nyes\n"
	if rc := f.run(Request{}); rc != 0 {
		t.Fatalf("rc=%d stderr=%s stdout=%s", rc, f.stderr.String(), f.stdout.String())
	}
	out := f.stdout.String()
	for _, want := range []string{"[a]ll", "remove all 2? type yes > ", "removed 2, kept 0, skipped 0", "feat/s", "issue #5 CLOSED"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if !regexp.MustCompile(`(?m)^    [0-9a-f]+ only copy of the parser rewrite$`).MatchString(out) {
		t.Errorf("unpushed subject not listed before confirm in %s", out)
	}
	for _, wt := range []string{f.wt, wt2} {
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Errorf("%s survived: %v", wt, err)
		}
	}
	if dirs := f.archiveDirs(); len(dirs) != 2 {
		t.Fatalf("archive dirs %v", dirs)
	}
}

func TestReviewAllDeclined(t *testing.T) {
	f := newFx(t)
	f.dirty(true)
	wt2 := f.second()
	f.input = "a\nno\nq\n"
	if rc := f.run(Request{}); rc != 0 {
		t.Fatalf("rc=%d %s", rc, f.stderr.String())
	}
	if !strings.Contains(f.stdout.String(), "removed 0") || len(f.archiveDirs()) != 0 {
		t.Fatalf("declined all still removed: %s %v", f.stdout.String(), f.archiveDirs())
	}
	for _, wt := range []string{f.wt, wt2} {
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("%s removed: %v", wt, err)
		}
	}
}

func TestReviewAllNamesUnverifiedClaims(t *testing.T) {
	f := newFx(t)
	f.dirty(true)
	rows := []string{
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","from":"worker:%s#s1","to":"dispatcher:c1","kind":"status","body":{"state":"failed"}}`, (nowUnix-4*24*3600)*1000, branch),
		fmt.Sprintf(`{"ts":1,"crew_id":"c1","kind":"claim-issue","branch":"%s","issue":"ENG-7"}`, branch),
	}
	if err := os.WriteFile(f.paths.Log, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.input = "a\nno\nq\n"
	if rc := f.run(Request{}); rc != 0 {
		t.Fatalf("rc=%d stderr=%s stdout=%s", rc, f.stderr.String(), f.stdout.String())
	}
	if !strings.Contains(f.stdout.String(), "remove all 1? type yes > ") {
		t.Fatalf("confirm not reached: %s", f.stdout.String())
	}
	var line string
	for l := range strings.SplitSeq(f.stdout.String(), "\n") {
		if strings.HasPrefix(l, "  "+branch+":") {
			line = l
		}
	}
	if !strings.Contains(line, "1 issue claim(s) gh cannot check") || strings.Contains(line, "no issue") {
		t.Errorf("claim line %q", line)
	}
}

func tamperGit(f *fx) {
	elsewhere := filepath.Join(f.root, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.wt, ".git"), []byte("gitdir: "+elsewhere+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func TestTamperedGitRefusedByCleanup(t *testing.T) {
	t.Run("before gather", func(t *testing.T) {
		f := newFx(t)
		f.dirty(true)
		tamperGit(f)
		if got := f.items(); len(got) != 0 {
			t.Fatalf("tampered tree listed: %+v", got)
		}
		if _, err := os.Stat(f.wt); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("after gather", func(t *testing.T) {
		f := newFx(t)
		f.dirty(true)
		o := f.opts()
		o.Stdin = &tamperOnRead{fn: func() { tamperGit(f) }, rest: strings.NewReader("r\n")}
		rc := Run(context.Background(), Request{}, f.main, &f.stdout, &f.stderr, o)
		if rc != 1 || !strings.Contains(f.stderr.String(), "its .git does not point at its git admin dir") {
			t.Fatalf("rc=%d stderr=%s", rc, f.stderr.String())
		}
		if _, err := os.Stat(f.wt); err != nil || len(f.archiveDirs()) != 0 {
			t.Fatalf("tampered tree removed or archived: %v %v", err, f.archiveDirs())
		}
	})
}

// tamperOnRead runs fn before the first read, then reads rest.
type tamperOnRead struct {
	fn   func()
	rest *strings.Reader
	done bool
}

func (r *tamperOnRead) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		r.fn()
	}
	return r.rest.Read(p)
}
