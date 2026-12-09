package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/policy"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

// outsideReads is a state root of layout-2 crews, run from a cwd in no repo:
// c1 has a home repo, c2 has none but dispatched into the home repo, c3 has
// neither a home repo nor a dispatch row.
type outsideReads struct {
	*lifecycleCLI
	common  string // the home repo's git common dir
	repoTag string
	label   string // how a policy line names the home repo
	e       env
}

func newOutsideReads(t *testing.T) *outsideReads {
	t.Helper()
	c := newLifecycleCLI(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	unsetenv(t, "CREW_ID", "CREW_WORKER_ID", "CREW_ROLE_ID", "TMUX", "TMUX_PANE")
	common, err := filepath.EvalSymlinks(filepath.Join(c.repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	o := &outsideReads{lifecycleCLI: c, common: common, repoTag: common, label: filepath.Dir(common)}

	stubs := t.TempDir()
	writeStub(t, stubs, "ssh", "#!/bin/sh\ncat >/dev/null\necho 'stub: no route' >&2\nexit 255\n")
	writeStub(t, stubs, "config", "#!/bin/sh\necho '{\"hosts\":{\"mini\":{\"ssh\":\"me@mini\",\"repos\":{}}}}'\n")
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DISPATCH_CONFIG_BIN", filepath.Join(stubs, "config"))

	rows := func(id string) string {
		return fmt.Sprintf(`{"ts":1700000001000,"crew_id":%[1]q,"kind":"status","from":"worker:feat/a#s1-1","to":"dispatcher:%[1]s","body":{"state":"blocked","detail":"which?"}}
{"ts":1700000002000,"crew_id":%[1]q,"kind":"status","from":"worker:feat/b#s1-1","to":"dispatcher:%[1]s","body":{"state":"exited"}}
{"ts":1700000003000,"crew_id":%[1]q,"kind":"dispatch","branch":"feat/far","name":"iris","host":"mini","remote":true}
{"ts":1700000004000,"crew_id":%[1]q,"kind":"msg","from":"worker:feat/a#s1-1","to":"dispatcher:%[1]s","body":"hello"}
`, id)
	}
	// extra seeds one matured hold and one queued task, so `hold due` and
	// `queue drop` have something to read and clear from outside a repo.
	extra := func(id string) string {
		return fmt.Sprintf(`{"ts":1700000006000,"crew_id":%[1]q,"from":"dispatcher:%[1]s","to":"hold:%[1]s","kind":"msg","body":"{\"id\":\"h1\",\"wait\":{\"engine\":\"claude\",\"window\":\"5h\",\"resets_at\":1},\"task\":{\"ref\":\"r1\",\"branch\":\"b1\",\"tier\":\"standard\",\"engine\":\"codex\",\"model\":\"sonnet\",\"effort\":\"medium\",\"plan\":null,\"mcp\":null,\"draft\":false,\"shape\":null,\"title\":\"t-h1\",\"spec\":null}}"}
{"ts":1700000007000,"crew_id":%[1]q,"from":"dispatcher:%[1]s","to":"queue:%[1]s","kind":"msg","body":"{\"id\":\"q1\",\"task\":{\"ref\":\"#1\",\"branch\":\"feat/q\",\"title\":\"Q\"},\"after\":[]}"}
`, id)
	}
	o.crew(t, "c1", &common, rows("c1")+extra("c1"))
	o.crew(t, "c2", nil, rows("c2")+fmt.Sprintf(`{"ts":1700000000500,"crew_id":"c2","kind":"dispatch","branch":"feat/a","repo":%q}`+"\n", o.repoTag)+extra("c2"))
	o.crew(t, "c4", nil, fmt.Sprintf(`{"ts":1700000000500,"crew_id":"c9","kind":"dispatch","branch":"feat/a","repo":%q}`+"\n", o.repoTag))
	o.crew(t, "c3", nil, rows("c3"))

	pol := policy.Record{Name: "night", Text: "merge when green", Repo: o.repoTag, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: "2026-11-19T01:02:03Z"}
	if err := policy.Write(common, pol, policy.DefaultOptions()); err != nil {
		t.Fatal(err)
	}

	o.e = env{
		getwd: func() (string, error) { return c.outside, nil },
		clock: clock.Clock{Now: func() time.Time { return time.Unix(1700000100, 0) }},
		probes: func(ctx context.Context, cwd string) roster.Probes {
			p := probes(ctx, cwd)
			p.Tmux = &tmuxtest.Fake{}
			return p
		},
		proc: proctest.New(nil, nil),
	}
	return o
}

func (o *outsideReads) crew(t *testing.T, id string, home *string, log string) {
	t.Helper()
	if err := bus.CreateMeta(o.state, bus.Meta{ID: id, Created: 1700000000000, HomeHost: "halo", HomeRepo: home, CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.store(id)+"/events.jsonl", []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (o *outsideReads) run(args ...string) (string, string, int) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, &stdout, &stderr, o.e)
	return stdout.String(), stderr.String(), code
}

// forms is one read named by --crew, by positional and by CREW_ID.
func (o *outsideReads) forms(t *testing.T, id string, args []string, positional bool, check func(t *testing.T, out string)) {
	t.Helper()
	t.Run("flag", func(t *testing.T) {
		out, errOut, code := o.run(append(append([]string{}, args...), "--crew", id)...)
		if code != 0 || errOut != "" {
			t.Fatalf("code %d stderr %q", code, errOut)
		}
		check(t, out)
	})
	if positional {
		t.Run("positional", func(t *testing.T) {
			out, errOut, code := o.run(append(append([]string{}, args...), id)...)
			if code != 0 || errOut != "" {
				t.Fatalf("code %d stderr %q", code, errOut)
			}
			check(t, out)
		})
	}
	t.Run("CREW_ID", func(t *testing.T) {
		t.Setenv("CREW_ID", id)
		out, errOut, code := o.run(args...)
		if code != 0 || errOut != "" {
			t.Fatalf("code %d stderr %q", code, errOut)
		}
		check(t, out)
	})
}

func TestRosterOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	for _, id := range []string{"c1", "c2"} {
		t.Run(id, func(t *testing.T) {
			o.forms(t, id, []string{"roster"}, true, func(t *testing.T, out string) {
				var rows []map[string]any
				if err := json.Unmarshal([]byte(out), &rows); err != nil {
					t.Fatalf("stdout: %v\n%s", err, out)
				}
				by := map[string]map[string]any{}
				for _, r := range rows {
					by[fmt.Sprint(r["branch"])] = r
				}
				if by["feat/a"]["state"] != "blocked" || by["feat/b"]["state"] != "exited" || by["feat/far"]["host"] != "mini" {
					t.Errorf("rows = %v, want blocked feat/a, exited feat/b and feat/far on mini", rows)
				}
			})
		})
	}
}

func TestLogAndInboxOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	for _, id := range []string{"c1", "c2"} {
		t.Run(id, func(t *testing.T) {
			t.Run("log", func(t *testing.T) {
				o.forms(t, id, []string{"log"}, true, func(t *testing.T, out string) {
					if !strings.Contains(out, `"feat/far"`) || strings.Count(out, "\n") < 4 {
						t.Errorf("log = %q, want the crew's rows", out)
					}
				})
			})
			t.Run("inbox", func(t *testing.T) {
				o.forms(t, id, []string{"inbox", "dispatcher:" + id}, false, func(t *testing.T, out string) {
					if !strings.Contains(out, `"body":"hello"`) {
						t.Errorf("inbox = %q, want the msg", out)
					}
				})
			})
		})
	}
	t.Run("inbox positional crew", func(t *testing.T) {
		out, errOut, code := o.run("inbox", "dispatcher:c2", "c2")
		if code != 0 || errOut != "" || !strings.Contains(out, `"body":"hello"`) {
			t.Errorf("code %d stdout %q stderr %q", code, out, errOut)
		}
	})
}

func TestHoldAndQueueListOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	for _, id := range []string{"c1", "c2"} {
		for _, sub := range [][]string{{"hold", "list"}, {"queue", "list"}} {
			t.Run(id+" "+strings.Join(sub, " "), func(t *testing.T) {
				o.forms(t, id, sub, false, func(*testing.T, string) {})
			})
		}
	}
}

func TestHoldDueOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	for _, id := range []string{"c1", "c2"} {
		t.Run(id, func(t *testing.T) {
			o.forms(t, id, []string{"hold", "due"}, false, func(t *testing.T, out string) {
				if !strings.Contains(out, "h1") {
					t.Errorf("hold due = %q, want the matured hold h1", out)
				}
			})
		})
	}
}

func TestQueueDropOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	for _, id := range []string{"c1", "c2"} {
		t.Run(id, func(t *testing.T) {
			assertDropped := func(t *testing.T) {
				t.Helper()
				evs, err := bus.ReadEvents(o.store(id) + "/events.jsonl")
				if err != nil {
					t.Fatal(err)
				}
				if len(evs) == 0 {
					t.Fatal("no events")
				}
				doc, _ := evs[len(evs)-1].Doc.(map[string]any)
				body, _ := doc["body"].(string)
				var got struct {
					ID      string `json:"id"`
					Dropped bool   `json:"dropped"`
				}
				if err := json.Unmarshal([]byte(body), &got); err != nil || got.ID != "q1" || !got.Dropped {
					t.Errorf("last row body = %q (%v), want {\"id\":\"q1\",\"dropped\":true}", body, err)
				}
			}
			check := func(args ...string) {
				t.Helper()
				out, errOut, code := o.run(args...)
				if code != 0 || errOut != "" {
					t.Fatalf("%v: code %d stdout %q stderr %q", args, code, out, errOut)
				}
				assertDropped(t)
			}
			check("queue", "drop", "--crew", id, "q1")
			t.Setenv("CREW_ID", id)
			check("queue", "drop", "q1")
		})
	}
}

func TestPolicyListOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	t.Run("home repo", func(t *testing.T) {
		o.forms(t, "c1", []string{"policy", "list"}, false, func(t *testing.T, out string) {
			if !strings.Contains(out, "policy night") || strings.Contains(out, o.label+": ") {
				t.Errorf("out = %q, want the home repo's policy, unprefixed", out)
			}
		})
	})
	t.Run("dispatched repos", func(t *testing.T) {
		o.forms(t, "c2", []string{"policy", "list"}, false, func(t *testing.T, out string) {
			if !strings.Contains(out, o.label+": policy night") {
				t.Errorf("out = %q, want the policy prefixed by %q", out, o.label)
			}
		})
		o.forms(t, "c2", []string{"policy", "list", "--json"}, false, func(t *testing.T, out string) {
			var recs []policy.Record
			if err := json.Unmarshal([]byte(out), &recs); err != nil || len(recs) != 1 || recs[0].Name != "night" {
				t.Errorf("out = %q (%v), want one merged record", out, err)
			}
		})
		o.forms(t, "c2", []string{"policy", "list", "--brief"}, false, func(t *testing.T, out string) {
			if !strings.HasPrefix(out, o.label+": 'night' set by owner@h1") || strings.Count(out, "\n") != 1 {
				t.Errorf("out = %q, want one brief line", out)
			}
		})
	})
	t.Run("presets in json", func(t *testing.T) {
		stubs := t.TempDir()
		writeStub(t, stubs, "config", "#!/bin/sh\necho '{\"policy\":{\"defaults\":[\"merge-on-green\"]}}'\n")
		t.Setenv("DISPATCH_CONFIG_BIN", filepath.Join(stubs, "config"))
		if out, errOut, code := o.run("policy", "detach", "follow-ups", "--repo", filepath.Dir(o.common)); code != 0 {
			t.Fatalf("detach: code %d stdout %q stderr %q", code, out, errOut)
		}
		out, errOut, code := o.run("policy", "list", "--crew", "c2", "--json")
		var elems []map[string]any
		if code != 0 || errOut != "" || json.Unmarshal([]byte(out), &elems) != nil {
			t.Fatalf("code %d stdout %q stderr %q", code, out, errOut)
		}
		got := map[string]string{}
		for _, el := range elems {
			kind, _ := el["kind"].(string)
			src, _ := el["source"].(string)
			name, _ := el["name"].(string)
			got[kind+"/"+name] = src
		}
		want := map[string]string{"text/night": "", "preset/follow-ups": "detached", "preset/merge-on-green": "default"}
		if len(got) != len(want) || got["text/night"] != "" || got["preset/follow-ups"] != "detached" || got["preset/merge-on-green"] != "default" {
			t.Errorf("elements %v, want %v", got, want)
		}
	})
	t.Run("another crew's dispatch rows are ignored", func(t *testing.T) {
		out, errOut, code := o.run("policy", "list", "--crew", "c4")
		if code != 0 || errOut != "" || out != "no standing policy in this repo\n" {
			t.Errorf("code %d stdout %q stderr %q", code, out, errOut)
		}
	})
	t.Run("no repos", func(t *testing.T) {
		for args, want := range map[string]string{"": "no standing policy in this repo\n", "--json": "[]\n", "--brief": ""} {
			argv := []string{"policy", "list", "--crew", "c3"}
			if args != "" {
				argv = append(argv, args)
			}
			out, errOut, code := o.run(argv...)
			if code != 0 || errOut != "" || out != want {
				t.Errorf("%v: code %d stdout %q stderr %q, want 0, %q and no stderr", argv, code, out, errOut, want)
			}
		}
	})
}

func TestReadsOutsideRepoRefuseALegacyCrew(t *testing.T) {
	o := newOutsideReads(t)
	for _, sub := range [][]string{{"roster"}, {"log"}, {"inbox", "dispatcher:legacy"}, {"policy", "list"}, {"hold", "list"}, {"queue", "list"}} {
		out, errOut, code := o.run(append(append([]string{}, sub...), "--crew", "legacy")...)
		if want := "crew: crew legacy is repo-local (layout 1); run from its repo\n"; code != 1 || out != "" || errOut != want {
			t.Errorf("%v: code %d stdout %q stderr %q, want %q", sub, code, out, errOut, want)
		}
	}
	out, errOut, code := o.run("roster")
	if code != 1 || out != "" || errOut != "crew: not in a git repo\n" {
		t.Errorf("roster with no crew: code %d stdout %q stderr %q", code, out, errOut)
	}
}

func TestReadsOutsideRepoRefuseConflictingCrewIDs(t *testing.T) {
	o := newOutsideReads(t)
	for _, sub := range [][]string{{"roster"}, {"log"}, {"inbox", "dispatcher:c1"}} {
		out, errOut, code := o.run(append(append([]string{}, sub...), "--crew", "c1", "c2")...)
		if code != 1 || out != "" || errOut != "crew: conflicting crew ids\n" {
			t.Errorf("%v: code %d stdout %q stderr %q", sub, code, out, errOut)
		}
	}
}

func TestPolicyListAllLabelsEachRepo(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var commons []string
	for _, repo := range []string{"a/app", "b/app"} {
		common := filepath.Join(root, repo, ".git")
		if err := os.MkdirAll(common, 0o755); err != nil {
			t.Fatal(err)
		}
		commons = append(commons, common)
		rec := policy.Record{Name: "night", Text: "merge when green", Repo: common, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: "2026-11-19T01:02:03Z"}
		if err := policy.Write(common, rec, policy.DefaultOptions()); err != nil {
			t.Fatal(err)
		}
	}
	for _, brief := range []bool{true, false} {
		var out, errOut bytes.Buffer
		if code := policyListAll(context.Background(), policy.Request{Action: "list", Brief: brief}, commons, policy.DefaultOptions(), &out, &errOut); code != 0 {
			t.Fatalf("brief=%v: code %d stderr %q", brief, code, errOut.String())
		}
		for _, repo := range []string{"a/app", "b/app"} {
			want := filepath.Join(root, repo) + ": "
			if strings.Count(out.String(), want) != 1 {
				t.Errorf("brief=%v: out = %q, want one line prefixed %q", brief, out.String(), want)
			}
		}
		for line := range strings.Lines(out.String()) {
			if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, root) {
				t.Errorf("brief=%v: line %q carries no repo label", brief, line)
			}
		}
	}
}

func TestPolicyListCrewFlagInsideRepoIsRefused(t *testing.T) {
	o := newOutsideReads(t)
	out, errOut, code := o.runIn(o.repo, "policy", "list", "--crew", "c1")
	if code != 1 || out != "" || errOut != "crew: policy list: --crew is for use outside a repo\n" {
		t.Errorf("code %d stdout %q stderr %q", code, out, errOut)
	}
}

func TestHomeWorktreesFailsOnCorruptMeta(t *testing.T) {
	o := newOutsideReads(t)
	if out, err := homeWorktrees(context.Background(), o.state, "c2")(); out != "" || err != nil {
		t.Errorf("no home repo: got %q, %v, want empty and nil", out, err)
	}
	if err := os.WriteFile(filepath.Join(bus.StoreDir(o.state, "c1"), "meta.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := homeWorktrees(context.Background(), o.state, "c1")(); err == nil {
		t.Error("corrupt meta.json: want an error, got nil")
	}
}

func TestReadOutsideRepoNamesAnArchivedCrew(t *testing.T) {
	o := newOutsideReads(t)
	if err := os.MkdirAll(filepath.Dir(bus.ArchiveDir(o.state, "c3")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bus.StoreDir(o.state, "c3"), bus.ArchiveDir(o.state, "c3")); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := o.run("roster", "--crew", "c3")
	if code != 1 || out != "" || errOut != "crew: crew c3 is archived\n" {
		t.Errorf("code %d stdout %q stderr %q", code, out, errOut)
	}
}
