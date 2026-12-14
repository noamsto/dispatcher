package bus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// docJSON is v as compact JSON; map keys come out sorted, so it compares values
// without depending on the order the log wrote them in.
func docJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadEventsAbsent(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "gone"), link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"missing file":     filepath.Join(dir, "events.jsonl"),
		"missing parent":   filepath.Join(dir, "nope", "events.jsonl"),
		"directory":        dir,
		"dangling symlink": link,
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			evs, err := ReadEvents(path)
			if !errors.Is(err, ErrNoLog) {
				t.Fatalf("err = %v, want ErrNoLog", err)
			}
			if evs != nil {
				t.Fatalf("events = %v, want nil", evs)
			}
		})
	}
}

func TestReadEventsFollowsSymlinkToFile(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.jsonl")
	writeFile(t, real, `{"kind":"msg"}`)
	link := filepath.Join(dir, "events.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	evs, err := ReadEvents(link)
	if err != nil || len(evs) != 1 || evs[0].Kind != KindMsg {
		t.Fatalf("evs=%v err=%v", evs, err)
	}
}

func TestReadEventsOpenError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, path, `{"kind":"msg"}`)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	_, err := ReadEvents(path)
	var oe *OpenError
	if !errors.As(err, &oe) {
		t.Fatalf("err = %v, want *OpenError", err)
	}
	if oe.Path != path || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("OpenError = %+v", oe)
	}
	if errors.Is(err, ErrNoLog) {
		t.Fatal("an unreadable regular file must not look absent")
	}
}

func TestReadEventsDecodeError(t *testing.T) {
	cases := map[string]string{
		"malformed line": `{"kind":"msg"}` + "\n" + `{"kind":` + "\n" + `{"kind":"msg"}` + "\n",
		"torn tail":      `{"kind":"msg"}` + "\n" + `{"kind":"status","bo`,
		"garbage":        "not json\n",
		"trailing comma": `{"kind":"msg",}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			writeFile(t, path, content)
			evs, err := ReadEvents(path)
			var de *DecodeError
			if !errors.As(err, &de) {
				t.Fatalf("err = %v, want *DecodeError", err)
			}
			if de.Path != path {
				t.Fatalf("Path = %q", de.Path)
			}
			if evs != nil {
				t.Fatalf("events = %v, want nil on error", evs)
			}
		})
	}
}

func TestReadEventsEmpty(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "whitespace only": " \n\t\n"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			writeFile(t, path, content)
			evs, err := ReadEvents(path)
			if err != nil || len(evs) != 0 {
				t.Fatalf("evs=%v err=%v", evs, err)
			}
		})
	}
}

func TestReadEventsFields(t *testing.T) {
	content := `{"ts":1700000000123,"crew_id":"c1","kind":"status","from":"w1","to":"lead","branch":"feat/x","session":"s1","body":{"state":"working","detail":"hi"},"extra":[1,{"k":null}]}` + "\n" +
		`{"crew_id":"c2","kind":"zzz-unknown"}` + "\n" +
		`{"ts":"str","crew_id":5,"kind":7,"from":null,"to":false,"branch":["a"],"session":{},"body":3}` + "\n"
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, path, content)
	evs, err := ReadEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 {
		t.Fatalf("len = %d", len(evs))
	}

	e := evs[0]
	if e.CrewID != "c1" || e.Kind != KindStatus || e.From != "w1" || e.To != "lead" || e.Branch != "feat/x" || e.Session != "s1" {
		t.Fatalf("typed fields: %+v", e)
	}
	doc, ok := e.Doc.(map[string]any)
	if !ok {
		t.Fatalf("Doc = %#v, want a map", e.Doc)
	}
	if doc["ts"] != json.Number("1700000000123") {
		t.Fatalf("ts = %#v", doc["ts"])
	}
	if got := docJSON(t, doc["body"]); got != `{"detail":"hi","state":"working"}` {
		t.Fatalf("body = %s", got)
	}

	if evs[1].Kind != Kind("zzz-unknown") || evs[1].CrewID != "c2" {
		t.Fatalf("unrecognised kind not kept: %+v", evs[1])
	}
	if doc := evs[1].Doc.(map[string]any); doc["ts"] != nil || doc["body"] != nil {
		t.Fatalf("absent ts/body must be nil: %+v", doc)
	}

	odd := evs[2]
	if odd.CrewID != "" || odd.Kind != "" || odd.From != "" || odd.To != "" || odd.Branch != "" || odd.Session != "" {
		t.Fatalf("non-string fields must read as empty: %+v", odd)
	}
	if doc := odd.Doc.(map[string]any); doc["ts"] != "str" || doc["body"] != json.Number("3") {
		t.Fatalf("Doc keeps the raw values: %+v", doc)
	}
}

// Doc is value-equal to the line, whatever its whitespace or key order.
func TestReadEventsDocIsValueEqual(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, path, `{ "ts" : 1700000000123 , "kind":"status",  "zz" : [ true , null, {"b":1,"a":2} ] , "s":"éé" }`)
	evs, err := ReadEvents(path)
	if err != nil || len(evs) != 1 {
		t.Fatalf("evs=%v err=%v", evs, err)
	}
	want := `{"kind":"status","s":"éé","ts":1700000000123,"zz":[true,null,{"a":2,"b":1}]}`
	if got := docJSON(t, evs[0].Doc); got != want {
		t.Fatalf("Doc = %s\nwant  %s", got, want)
	}
}

func TestReadEventsOrderAcrossCrews(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, path,
		`{"crew_id":"c1","kind":"dispatch","branch":"a"}`+"\n"+
			`{"crew_id":"c2","kind":"dispatch","branch":"b"}`+"\n"+
			`{"crew_id":"c1","kind":"status","branch":"a"}`+"\n"+
			`{"crew_id":"c2","kind":"reap","branch":"b"}`+"\n")
	evs, err := ReadEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range evs {
		got = append(got, e.CrewID+":"+string(e.Kind))
	}
	want := []string{"c1:dispatch", "c2:dispatch", "c1:status", "c2:reap"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestReadEventsStreamShapes(t *testing.T) {
	cases := []struct {
		name, content string
		kinds         []Kind
	}{
		{"concatenated values", `{"kind":"msg"}{"kind":"nudge"}`, []Kind{KindMsg, KindNudge}},
		{"value spans lines", "{\n\"kind\":\n\"claim\"\n}\n{\"kind\":\"release\"}", []Kind{KindClaim, KindRelease}},
		{"no trailing newline", `{"kind":"reclaim"}`, []Kind{KindReclaim}},
		{"blank lines", "\n\n{\"kind\":\"resume\"}\n\n", []Kind{KindResume}},
		{"bom", "\xef\xbb\xbf{\"kind\":\"nudge_wait\"}", []Kind{KindNudgeWait}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			writeFile(t, path, c.content)
			evs, err := ReadEvents(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != len(c.kinds) {
				t.Fatalf("len = %d, want %d", len(evs), len(c.kinds))
			}
			for i, k := range c.kinds {
				if evs[i].Kind != k {
					t.Fatalf("evs[%d].Kind = %q, want %q", i, evs[i].Kind, k)
				}
			}
		})
	}
}

func TestReadEventsNonObjectValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, path, "5\nnull\n\"s\"\n[1]\ntrue\n"+`{"kind":"msg"}`)
	evs, err := ReadEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	wantDoc := []string{"5", "null", `"s"`, "[1]", "true", `{"kind":"msg"}`}
	if len(evs) != len(wantDoc) {
		t.Fatalf("len = %d", len(evs))
	}
	for i, w := range wantDoc {
		if got := docJSON(t, evs[i].Doc); got != w {
			t.Fatalf("evs[%d].Doc = %s, want %s", i, got, w)
		}
		if i < 5 && (evs[i].Kind != "" || evs[i].CrewID != "") {
			t.Fatalf("evs[%d] typed fields must stay empty: %+v", i, evs[i])
		}
	}
}

func TestReadEventsDoc(t *testing.T) {
	cases := []struct {
		name, content string
		tolerant      bool
	}{
		{"fraction literal", `{"n":1.50}`, false},
		{"big integer literal", `{"n":12345678901234567890123}`, false},
		{"nested containers", `{"a":[1,{"b":[null,{"c":"x"}]}]}`, false},
		{"bare null", "null", false},
		{"bom", "\xef\xbb\xbf{\"kind\":\"msg\"}", false},
		{"torn tail", `{"n":1.50}` + "\n" + `{"kind":"st`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			writeFile(t, path, c.content)
			read := ReadEvents
			if c.tolerant {
				read = ReadEventsTolerant
			}
			evs, err := read(path)
			var de *DecodeError
			if c.tolerant != errors.As(err, &de) || (!c.tolerant && err != nil) {
				t.Fatalf("err = %v", err)
			}
			if len(evs) != 1 {
				t.Fatalf("len = %d, want 1", len(evs))
			}
		})
	}

	readOne := func(t *testing.T, content string) Event {
		t.Helper()
		path := filepath.Join(t.TempDir(), "events.jsonl")
		writeFile(t, path, content)
		evs, err := ReadEvents(path)
		if err != nil || len(evs) != 1 {
			t.Fatalf("evs=%v err=%v", evs, err)
		}
		return evs[0]
	}
	t.Run("number literals keep their text", func(t *testing.T) {
		doc, ok := readOne(t, `{"ts":1.50,"body":{"n":12345678901234567890123}}`).Doc.(map[string]any)
		if !ok {
			t.Fatal("Doc is not a map[string]any")
		}
		if doc["ts"] != json.Number("1.50") {
			t.Fatalf("ts = %#v", doc["ts"])
		}
		body, ok := doc["body"].(map[string]any)
		if !ok || body["n"] != json.Number("12345678901234567890123") {
			t.Fatalf("body = %#v", doc["body"])
		}
	})
	t.Run("bare null is nil", func(t *testing.T) {
		if doc := readOne(t, "null").Doc; doc != nil {
			t.Fatalf("Doc = %#v, want nil", doc)
		}
	})
}

func TestStateTerminal(t *testing.T) {
	cases := []struct {
		s    State
		want bool
	}{
		{StateWorking, false},
		{StateBlocked, false},
		{StatePROpen, false},
		{StateDone, true},
		{StateFailed, true},
		{StateExited, true},
		{StateReaped, true},
		{StateMigrated, true},
		{State(""), false},
		{State("DONE"), false},
		{State("whatever"), false},
	}
	for _, c := range cases {
		if got := c.s.Terminal(); got != c.want {
			t.Errorf("State(%q).Terminal() = %v, want %v", c.s, got, c.want)
		}
	}
}

func TestConstValues(t *testing.T) {
	for k, want := range map[Kind]string{
		KindStatus: "status", KindMsg: "msg", KindDispatch: "dispatch", KindResume: "resume", KindWindow: "window",
		KindNudge: "nudge", KindNudgeWait: "nudge_wait", KindReap: "reap", KindRelease: "release",
		KindClaim: "claim", KindReclaim: "reclaim", KindPREvent: "pr_event",
	} {
		if string(k) != want {
			t.Errorf("Kind %q != %q", k, want)
		}
	}
	for s, want := range map[State]string{
		StateWorking: "working", StateBlocked: "blocked", StatePROpen: "pr_open",
		StateDone: "done", StateFailed: "failed", StateExited: "exited", StateReaped: "reaped",
	} {
		if string(s) != want {
			t.Errorf("State %q != %q", s, want)
		}
	}
}

func TestValidCrewID(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		{"abc", true},
		{"A-b_c.d9", true},
		{"a.b", true},
		{"..a", true},
		{"a-", true},
		{"", false},
		{".", false},
		{"..", false},
		{"-x", false},
		{"-", false},
		{"a/b", false},
		{"../x", false},
		{"a b", false},
		{"a\nb", false},
		{"é", false},
		{"a*", false},
		{"a:b", false},
		{"a\x00b", false},
	}
	for _, c := range cases {
		if got := ValidCrewID(c.id); got != c.want {
			t.Errorf("ValidCrewID(%q) = %v, want %v", c.id, got, c.want)
		}
	}
}

// gitEnv isolates git from the developer's config and from any repo the test
// run itself sits inside.
func gitEnv(t *testing.T, ceiling string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CEILING_DIRECTORIES", ceiling)
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)
	if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// newRepo returns a symlink-resolved main checkout (so paths compare equal to
// git's) with one commit, and a linked worktree of it.
func newRepo(t *testing.T) (main, linked string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitEnv(t, root)
	main = filepath.Join(root, "main")
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, main, "init", "-q")
	runGit(t, main, "commit", "-q", "--allow-empty", "-m", "init")
	linked = filepath.Join(root, "linked")
	runGit(t, main, "worktree", "add", "-q", "-b", "wt", linked)
	return main, linked
}

func TestLocate(t *testing.T) {
	main, linked := newRepo(t)
	sub := filepath.Join(main, "sub", "deeper")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wantCommon := filepath.Join(main, ".git")
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)

	for name, cwd := range map[string]string{"main root": main, "main subdir": sub, "linked worktree": linked} {
		t.Run(name, func(t *testing.T) {
			p, err := Locate(context.Background(), cwd)
			if err != nil {
				t.Fatal(err)
			}
			if p.Common != wantCommon {
				t.Fatalf("Common = %q, want %q", p.Common, wantCommon)
			}
			if p.Dir != wantCommon+"/crew" || p.Log != wantCommon+"/crew/events.jsonl" || p.State != state+"/crew" {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestLocateNotRepo(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitEnv(t, root)
	dir := filepath.Join(root, "plain")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := Locate(context.Background(), dir)
	if !errors.Is(err, ErrNotRepo) {
		t.Fatalf("err = %v, want ErrNotRepo", err)
	}
	if p != (Paths{}) {
		t.Fatalf("Paths = %+v, want zero", p)
	}
	if _, err := Locate(context.Background(), filepath.Join(dir, "missing")); !errors.Is(err, ErrNotRepo) {
		t.Fatalf("missing cwd: err = %v, want ErrNotRepo", err)
	}
}

// A caller's GIT_DIR, GIT_COMMON_DIR or GIT_CEILING_DIRECTORIES must not move
// the crew store away from the repo containing cwd: a worker could otherwise
// point it at a git dir holding a planted task record.
func TestLocateIgnoresGitEnv(t *testing.T) {
	main, linked := newRepo(t)
	sub := filepath.Join(main, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(filepath.Dir(main), "fake")
	if err := os.Mkdir(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, fake, "init", "-q")
	fakeGit := filepath.Join(fake, ".git")
	wantCommon := filepath.Join(main, ".git")

	for name, vars := range map[string]map[string]string{
		"GIT_COMMON_DIR":          {"GIT_COMMON_DIR": fakeGit},
		"GIT_DIR":                 {"GIT_DIR": fakeGit},
		"both":                    {"GIT_DIR": fakeGit, "GIT_COMMON_DIR": fakeGit},
		"GIT_CEILING_DIRECTORIES": {"GIT_CEILING_DIRECTORIES": main},
	} {
		for _, cwd := range []string{sub, linked} {
			t.Run(name+" from "+filepath.Base(cwd), func(t *testing.T) {
				for k, v := range vars {
					t.Setenv(k, v)
				}
				p, err := Locate(context.Background(), cwd)
				if err != nil {
					t.Fatal(err)
				}
				if p.Common != wantCommon || p.Dir != wantCommon+"/crew" {
					t.Fatalf("Common = %q, Dir = %q; want %q", p.Common, p.Dir, wantCommon)
				}
			})
		}
	}
}

func TestCrewID(t *testing.T) {
	cases := []struct {
		name string
		task *string // nil: no WORKER_TASK.md
		env  string
		want string
	}{
		{"plain", ptr("crew_id: x\n"), "", "x"},
		{"wins over env", ptr("crew_id: x\n"), "envid", "x"},
		{"no space is the whole line", ptr("crew_id:x\n"), "", "crew_id:x"},
		{"no space wins over env", ptr("crew_id:x\n"), "envid", "crew_id:x"},
		{"bare key is the whole line", ptr("crew_id:\n"), "", "crew_id:"},
		{"tab is not the delimiter", ptr("crew_id:\tx\n"), "", "crew_id:\tx"},
		{"two spaces: empty field falls back to env", ptr("crew_id:  x\n"), "envid", "envid"},
		{"two spaces, no env", ptr("crew_id:  x\n"), "", ""},
		{"trailing space only", ptr("crew_id: \n"), "envid", "envid"},
		{"extra words dropped", ptr("crew_id: x y z\n"), "", "x"},
		{"no trailing newline", ptr("crew_id: x"), "", "x"},
		{"crlf keeps the cr", ptr("crew_id: x\r\n"), "", "x\r"},
		{"crlf no space keeps the cr", ptr("crew_id:x\r\n"), "", "crew_id:x\r"},
		{"indented does not match", ptr(" crew_id: x\n"), "envid", "envid"},
		{"mid-line does not match", ptr("# crew_id: x\n"), "envid", "envid"},
		{"later line matches", ptr("# title\n\nbranch: b\ncrew_id: y\n"), "", "y"},
		{"first match wins", ptr("crew_id: a\ncrew_id: b\n"), "", "a"},
		{"first match wins even when empty", ptr("crew_id:  \ncrew_id: b\n"), "envid", "envid"},
		{"longer key with the prefix does not match", ptr("crew_idx: z\n"), "envid", "envid"},
		{"colon in the value", ptr("crew_id: a:b\n"), "", "a:b"},
		{"empty file", ptr(""), "envid", "envid"},
		{"no file, env", nil, "envid", "envid"},
		{"no file, no env", nil, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			main, _ := newRepo(t)
			if c.task != nil {
				writeFile(t, filepath.Join(main, "WORKER_TASK.md"), *c.task)
			}
			t.Setenv("CREW_ID", c.env)
			if got := CrewID(context.Background(), main); got != c.want {
				t.Fatalf("CrewID = %q, want %q", got, c.want)
			}
		})
	}
}

func ptr(s string) *string { return &s }

func TestCrewIDFromSubdirAndWorktree(t *testing.T) {
	main, linked := newRepo(t)
	writeFile(t, filepath.Join(main, "WORKER_TASK.md"), "crew_id: main-crew\n")
	writeFile(t, filepath.Join(linked, "WORKER_TASK.md"), "crew_id: linked-crew\n")
	sub := filepath.Join(linked, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_ID", "envid")
	if got := CrewID(context.Background(), sub); got != "linked-crew" {
		t.Fatalf("from linked subdir = %q", got)
	}
	if got := CrewID(context.Background(), main); got != "main-crew" {
		t.Fatalf("from main = %q", got)
	}
}

func TestCrewIDTaskNotARegularFile(t *testing.T) {
	main, _ := newRepo(t)
	if err := os.Mkdir(filepath.Join(main, "WORKER_TASK.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_ID", "envid")
	if got := CrewID(context.Background(), main); got != "envid" {
		t.Fatalf("directory WORKER_TASK.md: got %q, want env fallback", got)
	}
}

func TestCrewIDTaskSymlink(t *testing.T) {
	main, _ := newRepo(t)
	target := filepath.Join(main, "elsewhere.md")
	writeFile(t, target, "crew_id: via-link\n")
	if err := os.Symlink(target, filepath.Join(main, "WORKER_TASK.md")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_ID", "")
	if got := CrewID(context.Background(), main); got != "via-link" {
		t.Fatalf("got %q", got)
	}
}

func TestCrewIDUnreadableTaskFallsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
	main, _ := newRepo(t)
	p := filepath.Join(main, "WORKER_TASK.md")
	writeFile(t, p, "crew_id: x\n")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_ID", "envid")
	if got := CrewID(context.Background(), main); got != "envid" {
		t.Fatalf("got %q", got)
	}
}

func TestCrewIDNotRepo(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitEnv(t, root)
	dir := filepath.Join(root, "plain")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "WORKER_TASK.md"), "crew_id: ignored\n")
	t.Setenv("CREW_ID", "envid")
	if got := CrewID(context.Background(), dir); got != "envid" {
		t.Fatalf("got %q", got)
	}
}

func TestIsTerminalFalseForNonTTY(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if IsTerminal(f.Fd()) {
		t.Fatal("/dev/null is a char device but not a terminal")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	if IsTerminal(w.Fd()) || IsTerminal(r.Fd()) {
		t.Fatal("a pipe is not a terminal")
	}
	reg, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reg.Close() }()
	if IsTerminal(reg.Fd()) {
		t.Fatal("a regular file is not a terminal")
	}
	if IsTerminal(^uintptr(0)) {
		t.Fatal("an invalid fd is not a terminal")
	}
}

func TestReadEventsTolerant(t *testing.T) {
	t.Run("torn tail keeps the prefix with the error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "events.jsonl")
		writeFile(t, path, `{"kind":"msg","crew_id":"a"}`+"\n"+`{"kind":"status","bo`)
		evs, err := ReadEventsTolerant(path)
		var de *DecodeError
		if !errors.As(err, &de) {
			t.Fatalf("err = %v, want *DecodeError", err)
		}
		if len(evs) != 1 || evs[0].CrewID != "a" {
			t.Fatalf("prefix lost: %v", evs)
		}
		if strict, err2 := ReadEvents(path); strict != nil || err2 == nil {
			t.Fatalf("ReadEvents must keep returning no events on a decode error: %v %v", strict, err2)
		}
	})
	t.Run("a bad or torn row ends the read with the events before it", func(t *testing.T) {
		const good = `{"kind":"msg","crew_id":"a"}` + "\n" + `{"kind":"nudge","crew_id":"b"}` + "\n"
		for name, content := range map[string]string{
			"NaN":       good + `{"ts":NaN}` + "\n" + `{"kind":"reap"}` + "\n",
			"Infinity":  good + `{"ts":-Infinity}` + "\n",
			"torn tail": good + `{"kind":"status","bo`,
		} {
			t.Run(name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "events.jsonl")
				writeFile(t, path, content)
				evs, err := ReadEventsTolerant(path)
				var de *DecodeError
				if !errors.As(err, &de) || de.Path != path {
					t.Fatalf("err = %v, want *DecodeError for %s", err, path)
				}
				if len(evs) != 2 || evs[0].CrewID != "a" || evs[1].CrewID != "b" {
					t.Fatalf("events = %+v, want exactly the first two", evs)
				}
				if strict, err := ReadEvents(path); strict != nil || !errors.As(err, &de) {
					t.Fatalf("ReadEvents = %v, %v; want nil and *DecodeError", strict, err)
				}
			})
		}
	})
	t.Run("clean read agrees with ReadEvents", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "events.jsonl")
		writeFile(t, path, `{"kind":"msg"}`+"\n")
		evs, err := ReadEventsTolerant(path)
		if err != nil || len(evs) != 1 || evs[0].Kind != KindMsg {
			t.Fatalf("evs=%v err=%v", evs, err)
		}
	})
	t.Run("missing log is ErrNoLog with no events", func(t *testing.T) {
		evs, err := ReadEventsTolerant(filepath.Join(t.TempDir(), "events.jsonl"))
		if !errors.Is(err, ErrNoLog) || evs != nil {
			t.Fatalf("evs=%v err=%v", evs, err)
		}
	})
}

// A watchdog launched by dispatch carries its crew in the env, and its cwd is a
// worktree the watched worker can rewrite; CrewID's own order has to stand for
// every other subcommand.
func TestCrewIDEnvFirst(t *testing.T) {
	task := "tier: standard\ncrew_id: taskdoc\nengine: pi\n"
	cases := []struct {
		name string
		task *string
		env  string
		want string
	}{
		{"a worker-edited task doc loses to the env", ptr(task), "1791464376-1014098", "1791464376-1014098"},
		{"empty env falls back to the task doc", ptr(task), "", "taskdoc"},
		{"no task doc, env only", nil, "envid", "envid"},
		{"neither", nil, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			main, _ := newRepo(t)
			if c.task != nil {
				writeFile(t, filepath.Join(main, "WORKER_TASK.md"), *c.task)
			}
			t.Setenv("CREW_ID", c.env)
			if got := CrewIDEnvFirst(context.Background(), main); got != c.want {
				t.Fatalf("CrewIDEnvFirst = %q, want %q", got, c.want)
			}
			if c.env != "" && c.task != nil {
				if got := CrewID(context.Background(), main); got != "taskdoc" {
					t.Fatalf("CrewID = %q, want the task doc to keep winning there", got)
				}
			}
		})
	}
}

func TestEventsFromLinesSkipsOnlyBadLines(t *testing.T) {
	evs := EventsFromLines([]string{
		`{"crew_id":"c1","kind":"msg","ts":1}`,
		`{torn`,
		``,
		`{"kind":"msg"} {"kind":"x"}`,
		`{"crew_id":"c2","kind":"status","ts":2}`,
	})
	if len(evs) != 2 || evs[0].CrewID != "c1" || evs[1].CrewID != "c2" || evs[1].Kind != "status" {
		t.Errorf("got %+v, want the two intact rows", evs)
	}
	if got := docJSON(t, evs[0].Doc); got != `{"crew_id":"c1","kind":"msg","ts":1}` {
		t.Errorf("doc = %s", got)
	}
}

func TestEventEnd(t *testing.T) {
	cases := map[string]struct {
		bom   bool
		lines []string
	}{
		"plain":      {lines: []string{`{"a":1}`, `{"b":2}`}},
		"bom":        {bom: true, lines: []string{`{"a":1}`, `{"b":2}`}},
		"blank line": {lines: []string{`{"a":1}`, ``, `{"b":2}`}},
		"crlf":       {lines: []string{`{"a":1}` + "\r", `{"b":2}  `}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			content := strings.Join(tc.lines, "\n") + "\n"
			var want []int64
			end := int64(0)
			if tc.bom {
				content = "\xef\xbb\xbf" + content
				end = 3
			}
			for _, l := range tc.lines {
				end += int64(len(l)) + 1
				if l != "" {
					want = append(want, end)
				}
			}
			writeFile(t, path, content)
			evs, err := ReadEvents(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != len(want) {
				t.Fatalf("%d events, want %d", len(evs), len(want))
			}
			for i, e := range evs {
				if e.End != want[i] {
					t.Errorf("event %d End = %d, want %d", i, e.End, want[i])
				}
			}
		})
	}
}
