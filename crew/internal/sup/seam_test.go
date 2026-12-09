package sup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/lock"
)

func TestSeamRefusal(t *testing.T) {
	for _, tc := range []struct {
		done  []string
		stage string
		want  string
	}{
		{nil, "execute", ""},
		{nil, "review", ""},
		{[]string{"execute"}, "review", ""},
		{[]string{"execute", "review"}, "execute", "already relaunched at the execute seam"},
		{[]string{"review"}, "review", "already relaunched at the review seam"},
		{[]string{"review"}, "execute", "execute seam after the review seam"},
		{nil, "plan", "unknown stage 'plan' (execute or review)"},
		{nil, "", "unknown stage '' (execute or review)"},
		{nil, "it's", `unknown stage 'it'\''s' (execute or review)`},
	} {
		if got := seamRefusal(tc.done, tc.stage); got != tc.want {
			t.Errorf("seamRefusal(%v, %q) = %q, want %q", tc.done, tc.stage, got, tc.want)
		}
	}
}

func TestSeamReadMarker(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name, body, stage, why string
	}{
		{"fresh", fmt.Sprintf("%d review\n", now.Unix()), "review", ""},
		{"extra fields", fmt.Sprintf("%d execute junk\n", now.Unix()-120), "execute", ""},
		{"no timestamp", "review\n", "", "stale restart marker (no timestamp)"},
		{"empty", "", "", "stale restart marker (no timestamp)"},
		{"old", fmt.Sprintf("%d review\n", now.Unix()-121), "", "stale restart marker (121s old)"},
		{"future", fmt.Sprintf("%d review\n", now.Unix()+130), "", "stale restart marker (-130s old)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "lead.1.restart")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			stage, why, found := readMarker(p, now)
			if !found || stage != tc.stage || why != tc.why {
				t.Errorf("readMarker = (%q, %q, %v), want (%q, %q, true)", stage, why, found, tc.stage, tc.why)
			}
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("marker not deleted: %v", err)
			}
		})
	}

	t.Run("missing", func(t *testing.T) {
		if _, _, found := readMarker(filepath.Join(t.TempDir(), "none"), now); found {
			t.Error("found a missing marker")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		body := fmt.Sprintf("%d review\n", now.Unix())
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "lead.1.restart")
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		stage, why, found := readMarker(p, now)
		if !found || stage != "" || why == "" {
			t.Errorf("readMarker = (%q, %q, %v), want a refusal", stage, why, found)
		}
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("symlink not removed: %v", err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != body {
			t.Errorf("target touched: %q %v", got, err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "lead.1.restart")
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, why, found := readMarker(p, now); !found || why == "" {
			t.Errorf("directory marker: why=%q found=%v", why, found)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "lead.1.restart")
		body := fmt.Sprintf("%d review\n", now.Unix()) + strings.Repeat("x", 4096)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if stage, why, found := readMarker(p, now); !found || why != "" || stage != "review" {
			t.Errorf("readMarker = (%q, %q, %v)", stage, why, found)
		}
	})
}

func TestSeamEnv(t *testing.T) {
	s := &Seams{Launcher: "/bin/ll", CrewDir: "/c", Note: "/n/note"}
	want := []string{
		"CREW_LEAD_LAUNCHER=/bin/ll",
		"CREW_LEAD_LAUNCHER_PID=42",
		"CREW_LEAD_RESTART=/c/launch/lead.42.restart",
		"CREW_LEAD_NOTE=/n/note",
		"CREW_LEAD_SINCE=/c/launch/lead.42.since",
		"CREW_LEAD_SEAMS=",
	}
	if got := s.env(42, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("env = %v", got)
	}
	want[5] = "CREW_LEAD_SEAMS=execute,review"
	if got := s.env(42, []string{"execute", "review"}); !reflect.DeepEqual(got, want) {
		t.Errorf("env = %v", got)
	}
}

func TestSeamPrepare(t *testing.T) {
	dir := t.TempDir()
	s := &Seams{CrewDir: dir, Note: filepath.Join(dir, "note")}
	stamp := s.since(7)
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.Local)

	t.Run("fresh", func(t *testing.T) {
		if err := s.prepare(7); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(stamp)
		if err != nil || fi.Size() != 0 || time.Since(fi.ModTime()) > time.Minute {
			t.Fatalf("stamp: %v %v", fi, err)
		}
	})
	t.Run("truncates and backdates", func(t *testing.T) {
		if err := os.WriteFile(stamp, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(stamp, old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.Note, []byte("n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.prepare(7); err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(stamp)
		if fi.Size() != 0 || time.Since(fi.ModTime()) > time.Minute {
			t.Errorf("stamp not refreshed: size %d mtime %v", fi.Size(), fi.ModTime())
		}
		ni, _ := os.Stat(s.Note)
		if !ni.ModTime().Equal(epoch) {
			t.Errorf("note mtime %v, want %v", ni.ModTime(), epoch)
		}
	})
	t.Run("note symlink", func(t *testing.T) {
		d := t.TempDir()
		target := filepath.Join(d, "target")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before, _ := os.Stat(target)
		link := filepath.Join(d, "note")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		ls := &Seams{CrewDir: d, Note: link}
		if err := ls.prepare(7); err != nil {
			t.Fatal(err)
		}
		li, _ := os.Lstat(link)
		if !li.ModTime().Equal(epoch) {
			t.Errorf("link mtime %v", li.ModTime())
		}
		after, _ := os.Stat(target)
		if !after.ModTime().Equal(before.ModTime()) {
			t.Errorf("target mtime changed: %v -> %v", before.ModTime(), after.ModTime())
		}
	})
	t.Run("missing note", func(t *testing.T) {
		d := t.TempDir()
		if err := (&Seams{CrewDir: d, Note: filepath.Join(d, "none")}).prepare(7); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("cleanup", func(t *testing.T) {
		if err := os.WriteFile(s.marker(7), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		s.cleanup(7)
		for _, p := range []string{s.marker(7), stamp} {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("%s remains: %v", p, err)
			}
		}
	})
}

func TestSeamWriteLeadRecord(t *testing.T) {
	t.Run("writes", func(t *testing.T) {
		dir := t.TempDir()
		if err := writeLeadRecord(dir, "feat/x", "claude", "sid-1"); err != nil {
			t.Fatal(err)
		}
		rec := filepath.Join(dir, "leads", "feat", "x")
		got, err := os.ReadFile(rec)
		if err != nil || string(got) != "claude sid-1\n" {
			t.Fatalf("record %q %v", got, err)
		}
		if fi, _ := os.Stat(rec); fi.Mode().Perm() != 0o600 {
			t.Errorf("mode %v", fi.Mode().Perm())
		}
		if err := writeLeadRecord(dir, "feat/x", "claude", "sid-2"); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(rec); string(got) != "claude sid-2\n" {
			t.Errorf("overwrite %q", got)
		}
		ents, _ := os.ReadDir(filepath.Dir(rec))
		if len(ents) != 1 {
			t.Errorf("leftover temp files: %v", ents)
		}
	})

	untouched := func(t *testing.T, target string) {
		t.Helper()
		ents, err := os.ReadDir(target)
		if err != nil || len(ents) != 0 {
			t.Errorf("target touched: %v %v", ents, err)
		}
	}
	t.Run("symlinked leads", func(t *testing.T) {
		dir, target := t.TempDir(), t.TempDir()
		if err := os.Symlink(target, filepath.Join(dir, "leads")); err != nil {
			t.Fatal(err)
		}
		if err := writeLeadRecord(dir, "feat/x", "claude", "s"); err == nil {
			t.Error("accepted a symlinked leads dir")
		}
		untouched(t, target)
	})
	t.Run("symlinked intermediate", func(t *testing.T) {
		dir, target := t.TempDir(), t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "leads"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "leads", "feat")); err != nil {
			t.Fatal(err)
		}
		if err := writeLeadRecord(dir, "feat/x", "claude", "s"); err == nil {
			t.Error("accepted a symlinked intermediate dir")
		}
		untouched(t, target)
	})
	t.Run("symlinked record", func(t *testing.T) {
		dir, tdir := t.TempDir(), t.TempDir()
		target := filepath.Join(tdir, "t")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "leads", "feat"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "leads", "feat", "x")); err != nil {
			t.Fatal(err)
		}
		if err := writeLeadRecord(dir, "feat/x", "claude", "s"); err == nil {
			t.Error("accepted a symlinked record")
		}
		if got, _ := os.ReadFile(target); string(got) != "keep" {
			t.Errorf("target rewritten: %q", got)
		}
	})
	t.Run("non-dir leads", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "leads"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeLeadRecord(dir, "feat/x", "claude", "s"); err == nil {
			t.Error("accepted a file as leads dir")
		}
	})
}

const (
	executeText = "execute the plan"
	reviewText  = "review the branch"
)

var v4UUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// armSeams arms the harness with fresh seams over a temp crew dir.
func armSeams(t *testing.T, c *Config) {
	t.Helper()
	dir := t.TempDir()
	c.Seams = &Seams{
		Launcher: "/bin/lead-launcher", CrewDir: filepath.Join(dir, "crew"), Note: filepath.Join(dir, "note"),
		ExecutePrompt: filepath.Join(dir, "prompt.execute"), ReviewPrompt: filepath.Join(dir, "prompt.review"),
		ExecuteText: executeText, ReviewText: reviewText,
	}
}

// writeMarker writes a restart marker body at the supervisor's marker path.
func writeMarker(t *testing.T, s *Seams, body string) string {
	t.Helper()
	p := s.marker(os.Getpid())
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func freshMarker(stage string) string { return fmt.Sprintf("%d %s\n", time.Now().Unix(), stage) }

func envValue(env []string, key string) (string, bool) {
	var v string
	var ok bool
	for _, kv := range env {
		if rest, found := strings.CutPrefix(kv, key+"="); found {
			v, ok = rest, true
		}
	}
	return v, ok
}

// seamTo has child i end at the stage's seam and waits for the relaunched
// child's first message.
func (h *supHarness) seamTo(t *testing.T, i int, stage string) *fakeEngine {
	t.Helper()
	writeMarker(t, h.cfg.Seams, freshMarker(stage))
	if err := h.fake(i).Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "relaunch at "+stage, func() bool { return h.launches() == i+2 })
	next := h.fake(i + 1)
	eventually(t, "seam prompt", func() bool { return len(next.sentTexts()) > 0 })
	return next
}

func TestSeamI9RelaunchHoldsLocks(t *testing.T) {
	h := newHarness(t, func(c *Config) { armSeams(t, c) })
	h.start(t)
	if v, _ := envValue(h.opt(0).Env, "CREW_LEAD_SEAMS"); v != "" {
		t.Errorf("first child CREW_LEAD_SEAMS = %q", v)
	}

	var mu sync.Mutex
	var taken []string
	stop := make(chan struct{})
	defer close(stop)
	polled, ready := make(chan struct{}), make(chan struct{})
	var once sync.Once
	go func() {
		defer close(polled)
		for h.launches() < 2 {
			select {
			case <-stop:
				return
			default:
			}
			for _, name := range []string{SupLockFile, SessionLockFile} {
				if l, err := lock.Acquire(filepath.Join(h.dir, name)); err == nil {
					_ = l.Release()
					mu.Lock()
					taken = append(taken, name)
					mu.Unlock()
				}
			}
			once.Do(func() { close(ready) })
			time.Sleep(time.Millisecond)
		}
	}()
	// The old child exits only once the poller is polling.
	<-ready
	next := h.seamTo(t, 0, "execute")
	<-polled
	mu.Lock()
	if len(taken) != 0 {
		t.Errorf("locks taken across the seam: %v", taken)
	}
	mu.Unlock()

	o := h.opt(1)
	sessLock := filepath.Join(h.dir, SessionLockFile)
	fi, err := o.Inherit[0].Stat()
	want, serr := os.Stat(sessLock)
	if err != nil || serr != nil || !os.SameFile(fi, want) || o.Inherit[0] != h.opt(0).Inherit[0] {
		t.Errorf("relaunch inherits %v (%v %v), want the server's own session.lock handle", o.Inherit, err, serr)
	}
	if o.Resume {
		t.Error("relaunch resumed")
	}
	sid := o.SessionID
	if !v4UUID.MatchString(sid) || sid == h.opt(0).SessionID {
		t.Errorf("relaunch session id %q, want a fresh v4 uuid", sid)
	}
	if s := h.session(t); s.SessionID != sid || s.LaunchSessionID != sid || s.Sup.Ended {
		t.Errorf("session.json = %+v, want both ids %s", s, sid)
	}
	if got := next.sentTexts(); got[0] != executeText {
		t.Errorf("first message %q, want the execute prompt", got[0])
	}
	if v, _ := envValue(o.Env, "CREW_LEAD_SEAMS"); v != "execute" {
		t.Errorf("CREW_LEAD_SEAMS = %q", v)
	}
	if v, _ := envValue(o.Env, "CREW_LEAD_LAUNCHER_PID"); v != strconv.Itoa(os.Getpid()) {
		t.Errorf("CREW_LEAD_LAUNCHER_PID = %q", v)
	}
	if b, err := os.ReadFile(filepath.Join(h.cfg.Seams.CrewDir, "leads", "feat", "x")); err != nil || string(b) != "fake "+sid+"\n" {
		t.Errorf("lead record %q %v", b, err)
	}
	if got := h.poster.relaunches(); !reflect.DeepEqual(got, [][2]string{{"execute", sid}}) {
		t.Errorf("relaunch posts %v", got)
	}
	if rows := h.rows(t, "relaunch"); len(rows) != 1 || rows[0]["stage"] != "execute" || rows[0]["session"] != sid {
		t.Errorf("relaunch rows %v", rows)
	}
	if h.poster.count() != 0 {
		t.Error("exited posted at the seam")
	}
	if st := h.ok(t, Request{Verb: "status"}); st.State != stateRunning {
		t.Errorf("status = %+v", st)
	}
	if _, err := lock.Acquire(sessLock); !errors.Is(err, lock.ErrHeld) {
		t.Errorf("session.lock after seam: %v", err)
	}
}

func TestSeamExecuteThenReview(t *testing.T) {
	h := newHarness(t, func(c *Config) { armSeams(t, c) })
	h.start(t)
	h.seamTo(t, 0, "execute")
	next := h.seamTo(t, 1, "review")
	if v, _ := envValue(h.opt(2).Env, "CREW_LEAD_SEAMS"); v != "execute,review" {
		t.Errorf("third child CREW_LEAD_SEAMS = %q", v)
	}
	if got := next.sentTexts(); got[0] != reviewText {
		t.Errorf("first message %q, want the review prompt", got[0])
	}
	got := h.poster.relaunches()
	if len(got) != 2 || got[0][0] != "execute" || got[1][0] != "review" || got[1][1] != h.opt(2).SessionID {
		t.Errorf("relaunch posts %v", got)
	}
}

func TestSeamRefusalTearsDown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first string // a stage accepted before the refused marker
		body  func() string
		why   string
	}{
		{"repeated stage", "execute", func() string { return freshMarker("execute") }, `already relaunched at the execute seam`},
		{"execute after review", "review", func() string { return freshMarker("execute") }, `execute seam after the review seam`},
		{"stale", "", func() string { return fmt.Sprintf("%d execute\n", time.Now().Unix()-300) }, `stale restart marker \(30[01]s old\)`},
		{"no timestamp", "", func() string { return "x review\n" }, `stale restart marker \(no timestamp\)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *Config) { armSeams(t, c) })
			var mu sync.Mutex
			var atExit []string
			h.poster.check = func() {
				mu.Lock()
				atExit = h.poster.statuses()
				mu.Unlock()
			}
			h.start(t)
			i := 0
			if tc.first != "" {
				h.seamTo(t, 0, tc.first)
				i = 1
			}
			marker := writeMarker(t, h.cfg.Seams, tc.body())
			if err := h.fake(i).Close(); err != nil {
				t.Fatal(err)
			}
			if err := h.wait(t); err != nil {
				t.Fatalf("Serve = %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := regexp.MustCompile(`^failed lead-launcher: ` + tc.why + `$`)
			if len(atExit) == 0 || !want.MatchString(atExit[len(atExit)-1]) {
				t.Errorf("statuses at exited %q, want the refusal last", atExit)
			}
			if h.poster.count() != 1 {
				t.Errorf("exited posted %d times", h.poster.count())
			}
			if stop := h.rows(t, "stop"); len(stop) != 1 || stop[0]["reason"] != "child exited" {
				t.Errorf("stop rows %v", stop)
			}
			if h.launches() != i+1 {
				t.Errorf("%d launches, want %d", h.launches(), i+1)
			}
			wantGone(t, marker)
		})
	}
}

func TestSeamUnarmedMarkerIgnored(t *testing.T) {
	h := startHarness(t, nil)
	marker := writeMarker(t, &Seams{CrewDir: filepath.Join(t.TempDir(), "crew")}, freshMarker("execute"))
	if err := h.fake(0).Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.wait(t); err != nil {
		t.Fatalf("Serve = %v", err)
	}
	if stop := h.rows(t, "stop"); len(stop) != 1 || stop[0]["reason"] != "child exited" {
		t.Errorf("stop rows %v", stop)
	}
	if h.launches() != 1 || len(h.poster.relaunches()) != 0 || len(h.rows(t, "relaunch")) != 0 {
		t.Errorf("relaunched unarmed: %d launches", h.launches())
	}
	if _, ok := envValue(h.opt(0).Env, "CREW_LEAD_SEAMS"); ok {
		t.Error("unarmed child got the seam env")
	}
	if _, err := os.Lstat(marker); err != nil {
		t.Errorf("unarmed supervisor touched the marker: %v", err)
	}
}

func TestSeamChildExitsAtOnce(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		armSeams(t, c)
		c.ResumeGrace = time.Hour
	})
	h.start(t)
	next := h.seamTo(t, 0, "execute")
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.wait(t); err != nil {
		t.Fatalf("Serve = %v", err)
	}
	if stop := h.rows(t, "stop"); len(stop) != 1 || stop[0]["reason"] != "child exited" {
		t.Errorf("stop rows %v", stop)
	}
	if rows := h.rows(t, "resume_failed"); len(rows) != 0 {
		t.Errorf("seam child held as a failed resume: %v", rows)
	}
	if h.poster.count() != 1 {
		t.Errorf("exited posted %d times", h.poster.count())
	}
}

func TestSeamPauseDropsMarker(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		armSeams(t, c)
		c.ResumeGrace = time.Nanosecond
	})
	h.start(t)
	marker := writeMarker(t, h.cfg.Seams, freshMarker("execute"))
	if rep := h.ok(t, Request{Verb: "pause"}); rep.State != statePaused {
		t.Fatalf("pause = %+v", rep)
	}
	wantGone(t, marker)
	if h.launches() != 1 || len(h.poster.relaunches()) != 0 {
		t.Fatalf("relaunched on a planned stop: %d launches", h.launches())
	}
	h.ok(t, Request{Verb: "resume"})
	if !h.opt(1).Resume {
		t.Fatal("resume launched fresh")
	}
	if err := h.fake(1).Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.wait(t); err != nil {
		t.Fatalf("Serve = %v", err)
	}
	if h.poster.count() != 1 {
		t.Errorf("exited posted %d times", h.poster.count())
	}
	for _, s := range h.poster.statuses() {
		if strings.HasPrefix(s, "failed ") {
			t.Errorf("stale marker fired: %q", s)
		}
	}
	if h.launches() != 2 || len(h.rows(t, "relaunch")) != 0 {
		t.Errorf("relaunched after resume: %d launches", h.launches())
	}
}

func TestSeamLaunchFailureLeavesRecordsUntouched(t *testing.T) {
	var n atomic.Int32
	h := newHarness(t, func(c *Config) {
		armSeams(t, c)
		base := c.Factory
		c.Factory = func(o event.Options) (event.Engine, error) {
			if n.Add(1) == 2 {
				return nil, errors.New("factory boom")
			}
			return base(o)
		}
	})
	h.start(t)
	first := h.opt(0).SessionID
	writeMarker(t, h.cfg.Seams, freshMarker("execute"))
	if err := h.fake(0).Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.wait(t); err != nil {
		t.Fatalf("Serve = %v", err)
	}
	if s := h.session(t); s.SessionID != first || s.LaunchSessionID != first {
		t.Errorf("session.json = %+v, want launch 0's id %s", s, first)
	}
	rec := filepath.Join(h.cfg.Seams.CrewDir, "leads", "feat", "x")
	if _, err := os.Stat(rec); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lead record written for a session never created: %v", err)
	}
	if got := h.poster.relaunches(); len(got) != 0 {
		t.Errorf("relaunch posted: %v", got)
	}
	if rows := h.rows(t, "relaunch"); len(rows) != 0 {
		t.Errorf("relaunch rows %v", rows)
	}
	if stop := h.rows(t, "stop"); len(stop) != 1 {
		t.Errorf("stop rows %v", stop)
	}
}

func TestSeamResumeKeepsHandoffNote(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		armSeams(t, c)
		c.ResumeGrace = time.Nanosecond
	})
	h.start(t)
	s := h.cfg.Seams
	if err := os.WriteFile(s.Note, []byte("handoff"), 0o600); err != nil {
		t.Fatal(err)
	}
	noteBefore, err := os.Stat(s.Note)
	if err != nil {
		t.Fatal(err)
	}
	sinceBefore, err := os.Stat(s.since(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	h.ok(t, Request{Verb: "pause"})
	h.ok(t, Request{Verb: "resume"})
	noteAfter, err := os.Stat(s.Note)
	if err != nil {
		t.Fatal(err)
	}
	sinceAfter, err := os.Stat(s.since(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	if !noteAfter.ModTime().Equal(noteBefore.ModTime()) {
		t.Errorf("resume back-dated the note: %v -> %v", noteBefore.ModTime(), noteAfter.ModTime())
	}
	if !sinceAfter.ModTime().Equal(sinceBefore.ModTime()) {
		t.Errorf("resume re-stamped since: %v -> %v", sinceBefore.ModTime(), sinceAfter.ModTime())
	}
}

func TestSeamLaunchBackdatesNote(t *testing.T) {
	h := newHarness(t, func(c *Config) { armSeams(t, c) })
	h.start(t)
	s := h.cfg.Seams
	if err := os.WriteFile(s.Note, []byte("handoff"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.seamTo(t, 0, "execute")
	fi, err := os.Stat(s.Note)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(seamEpoch) {
		t.Errorf("seam launch left note mtime %v, want %v", fi.ModTime(), seamEpoch)
	}
}

func TestSeamServerMintedRecordsEngineID(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		armSeams(t, c)
		serverMinted("sess_A", "sess_B")(c)
	})
	h.start(t)
	next := h.seamTo(t, 0, "execute")
	if o := h.opt(1); o.SessionID != "" || o.Resume {
		t.Errorf("relaunch on %q resume %v, want a fresh launch with no id", o.SessionID, o.Resume)
	}
	if s := h.session(t); s.SessionID != "sess_B" || s.LaunchSessionID != "sess_B" {
		t.Errorf("session.json = %+v, want both ids sess_B", s)
	}
	if b, err := os.ReadFile(filepath.Join(h.cfg.Seams.CrewDir, "leads", "feat", "x")); err != nil || string(b) != "fake sess_B\n" {
		t.Errorf("lead record %q %v", b, err)
	}
	if got := h.poster.relaunches(); !reflect.DeepEqual(got, [][2]string{{"execute", "sess_B"}}) {
		t.Errorf("relaunch posts %v", got)
	}
	if rows := h.rows(t, "relaunch"); len(rows) != 1 || rows[0]["session"] != "sess_B" {
		t.Errorf("relaunch rows %v", rows)
	}
	if got := next.sentTexts(); got[0] != executeText {
		t.Errorf("first message %q, want the execute prompt", got[0])
	}
}

func TestSeamServerMintedRefusesBadID(t *testing.T) {
	for _, tc := range []struct{ name, id string }{
		{"empty", ""},
		{"malformed", "bad/x"},
		{"unchanged", "sess_A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *Config) {
				armSeams(t, c)
				serverMinted("sess_A", tc.id)(c)
			})
			h.start(t)
			writeMarker(t, h.cfg.Seams, freshMarker("execute"))
			if err := h.fake(0).Close(); err != nil {
				t.Fatal(err)
			}
			eventually(t, "stop after the refused relaunch", func() bool { return len(h.rows(t, "stop")) == 1 })
			if err := h.wait(t); err != nil {
				t.Fatalf("Serve = %v", err)
			}
			if h.launches() != 2 {
				t.Errorf("%d launches, want 2", h.launches())
			}
			if s := h.session(t); s.LaunchSessionID != "sess_A" {
				t.Errorf("session.json = %+v, want launch 0's id sess_A", s)
			}
			rec := filepath.Join(h.cfg.Seams.CrewDir, "leads", "feat", "x")
			if _, err := os.Stat(rec); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("lead record written for a refused id: %v", err)
			}
			if got := h.poster.relaunches(); len(got) != 0 {
				t.Errorf("relaunch posted: %v", got)
			}
			if rows := h.rows(t, "relaunch"); len(rows) != 0 {
				t.Errorf("relaunch rows %v", rows)
			}
			if got := h.fake(1).sentTexts(); len(got) != 0 {
				t.Errorf("refused child was prompted: %q", got)
			}
		})
	}
}
