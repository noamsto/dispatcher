package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

func TestCatalog(t *testing.T) {
	want := []struct {
		name          string
		grants        []string
		defaultable   bool
		requiresUntil bool
		maxTTL        time.Duration
		attachable    bool
	}{
		{"merge-on-green", []string{"merge"}, true, false, 0, true},
		{"follow-ups", []string{"follow-ups"}, true, false, 0, true},
		{"idle-pickup", []string{"idle-pickup"}, false, false, 0, false},
		{"night", []string{"merge", "idle-pickup"}, false, true, 24 * time.Hour, false},
		{"auto-deploy", []string{"deploy:<target>"}, false, true, 7 * 24 * time.Hour, false},
	}
	if len(Catalog) != len(want) {
		t.Fatalf("catalog has %d presets, want %d", len(Catalog), len(want))
	}
	for i, w := range want {
		p := Catalog[i]
		if p.Name != w.name || !slices.Equal(p.Grants, w.grants) || p.Defaultable != w.defaultable ||
			p.RequiresUntil != w.requiresUntil || p.MaxTTL != w.maxTTL || p.Attachable != w.attachable {
			t.Errorf("catalog[%d] = %+v, want %+v", i, p, w)
		}
		if got, ok := LookupPreset(w.name); !ok || got.Name != w.name {
			t.Errorf("LookupPreset(%q) = %+v, %v", w.name, got, ok)
		}
		if p.Attachable != (p.Unavailable == "") {
			t.Errorf("%s: Attachable %v with Unavailable %q", p.Name, p.Attachable, p.Unavailable)
		}
		if !p.Attachable && !strings.HasPrefix(p.Unavailable, "preset "+p.Name+" is not available yet — ") {
			t.Errorf("%s: Unavailable %q", p.Name, p.Unavailable)
		}
	}
	if _, ok := LookupPreset("bogus"); ok {
		t.Error("LookupPreset(bogus) found a preset")
	}
}

// attachment is a valid attached record of preset in e's repo.
func (e *env) attachment(t *testing.T, preset string) map[string]any {
	t.Helper()
	_, real := e.dir(t)
	return map[string]any{
		"preset": preset, "state": "attached", "repo": real, "by": "owner",
		"host": "h1", "uid": os.Getuid(), "tty": "/dev/pts/9", "at": atStr,
	}
}

// writePreset puts body at the attachment file for preset with mode 0600.
func (e *env) writePreset(t *testing.T, preset string, body []byte) string {
	t.Helper()
	dir, _ := e.dir(t)
	pdir := filepath.Join(dir, "presets")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(pdir, preset+".json")
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestLoadAttachment(t *testing.T) {
	e := setup(t)
	if _, err := LoadAttachment(e.common, "merge-on-green", e.o); !errors.Is(err, ErrNoAttachment) {
		t.Fatalf("missing record: err = %v, want ErrNoAttachment", err)
	}
	rec := e.attachment(t, "merge-on-green")
	rec["until"] = "2026-11-20T01:02:03Z"
	rec["prior"] = "detached"
	e.writePreset(t, "merge-on-green", mustJSON(t, rec))
	a, err := LoadAttachment(e.common, "merge-on-green", e.o)
	if err != nil {
		t.Fatal(err)
	}
	if a.Preset != "merge-on-green" || a.State != "attached" || a.Until != "2026-11-20T01:02:03Z" || a.Prior != "detached" {
		t.Errorf("loaded %+v", a)
	}
	tomb := e.attachment(t, "night")
	tomb["state"] = "detached"
	e.writePreset(t, "night", mustJSON(t, tomb))
	if _, err := LoadAttachment(e.common, "night", e.o); err != nil {
		t.Errorf("a tombstone of an unattachable preset: %v", err)
	}
}

func TestLoadAttachmentRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		preset string
		edit   func(m map[string]any)
		// file writes the record itself when the row is about the file system.
		file func(t *testing.T, e *env, body []byte)
		want string
	}{
		{name: "symlink file", preset: "merge-on-green", file: func(t *testing.T, e *env, body []byte) {
			real := e.writePreset(t, "follow-ups", body)
			dir, _ := e.dir(t)
			if err := os.Symlink(real, filepath.Join(dir, "presets", "merge-on-green.json")); err != nil {
				t.Fatal(err)
			}
		}, want: "merge-on-green.json is a symlink"},
		{name: "symlinked presets dir", preset: "merge-on-green", file: func(t *testing.T, e *env, body []byte) {
			dir, _ := e.dir(t)
			other := filepath.Join(t.TempDir(), "other")
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(other, "merge-on-green.json"), body, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, filepath.Join(dir, "presets")); err != nil {
				t.Fatal(err)
			}
		}, want: "presets is a symlink"},
		{name: "mode 0644", preset: "merge-on-green", file: func(t *testing.T, e *env, body []byte) {
			if err := os.Chmod(e.writePreset(t, "merge-on-green", body), 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: "it must have no group or other permission bits"},
		{name: "wrong uid field", preset: "merge-on-green", edit: func(m map[string]any) { m["uid"] = os.Getuid() + 1 },
			want: "is not the file owner"},
		{name: "unknown field params", preset: "merge-on-green", edit: func(m map[string]any) { m["params"] = map[string]any{} },
			want: `unknown field "params"`},
		{name: "missing by", preset: "merge-on-green", edit: func(m map[string]any) { delete(m, "by") },
			want: "the record has no by"},
		{name: "preset is not the file name", preset: "merge-on-green", edit: func(m map[string]any) { m["preset"] = "follow-ups" },
			want: `the record's preset "follow-ups" is not its file name "merge-on-green"`},
		{name: "preset not in catalog", preset: "bogus", edit: func(m map[string]any) {},
			want: "preset bogus is not in the catalog"},
		{name: "repo mismatch", preset: "merge-on-green", edit: func(m map[string]any) { m["repo"] = "/elsewhere/.git" },
			want: `the record's repo "/elsewhere/.git" is not this repo`},
		{name: "bad state", preset: "merge-on-green", edit: func(m map[string]any) { m["state"] = "on" },
			want: `the record's state "on" is neither attached nor detached`},
		{name: "bad at", preset: "merge-on-green", edit: func(m map[string]any) { m["at"] = "yesterday" },
			want: `the record's at "yesterday" is not an RFC 3339 time`},
		{name: "bad until", preset: "merge-on-green", edit: func(m map[string]any) { m["until"] = "tomorrow" },
			want: `the record's until "tomorrow" is not an RFC 3339 time`},
		{name: "until equals at", preset: "merge-on-green", edit: func(m map[string]any) { m["until"] = atStr },
			want: "the record's until " + atStr + " is not after its at " + atStr},
		{name: "until before at", preset: "merge-on-green", edit: func(m map[string]any) { m["until"] = "2026-11-18T01:02:03Z" },
			want: "is not after its at"},
		{name: "until over MaxTTL", preset: "night", edit: func(m map[string]any) { m["until"] = "2026-11-20T02:02:03Z" },
			want: "the record's lifetime 25h0m0s is over preset night's maximum 24h0m0s"},
		{name: "until over MaxTTL auto-deploy", preset: "auto-deploy", edit: func(m map[string]any) { m["until"] = "2026-11-27T01:02:04Z" },
			want: "is over preset auto-deploy's maximum 168h0m0s"},
		{name: "missing until on a RequiresUntil preset", preset: "night", edit: func(m map[string]any) {},
			want: "preset night requires an until"},
		{name: "tombstone with until", preset: "merge-on-green", edit: func(m map[string]any) {
			m["state"] = "detached"
			m["until"] = "2026-11-20T01:02:03Z"
		}, want: "a detached record has no until"},
		{name: "prior without until", preset: "merge-on-green", edit: func(m map[string]any) { m["prior"] = "detached" },
			want: "the record has a prior but no until"},
		{name: "prior on a tombstone", preset: "merge-on-green", edit: func(m map[string]any) {
			m["state"] = "detached"
			m["prior"] = "detached"
		}, want: "a detached record has no prior"},
		{name: "prior other than detached", preset: "merge-on-green", edit: func(m map[string]any) {
			m["until"] = "2026-11-20T01:02:03Z"
			m["prior"] = "attached"
		}, want: `the record's prior "attached" is not detached`},
		{name: "attached unattachable preset", preset: "idle-pickup", edit: func(m map[string]any) {},
			want: "preset idle-pickup is not attachable in this build"},
		{name: "attached night within its TTL", preset: "night", edit: func(m map[string]any) { m["until"] = "2026-11-19T09:02:03Z" },
			want: "preset night is not attachable in this build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			rec := e.attachment(t, tc.preset)
			if tc.edit != nil {
				tc.edit(rec)
			}
			body := mustJSON(t, rec)
			if tc.file != nil {
				tc.file(t, e, body)
			} else {
				e.writePreset(t, tc.preset, body)
			}
			_, err := LoadAttachment(e.common, tc.preset, e.o)
			if err == nil {
				t.Fatal("loaded a record that should be refused")
			}
			if errors.Is(err, ErrNoAttachment) {
				t.Fatalf("refusal wraps ErrNoAttachment: %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v\nwant it to contain %q", err, tc.want)
			}
		})
	}
}

func TestWriteAttachment(t *testing.T) {
	e := setup(t)
	_, real := e.dir(t)
	a := Attachment{Preset: "follow-ups", State: "detached", Repo: real, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: atStr}
	if _, err := writeAttachment(e.common, a, e.o, nil); err != nil {
		t.Fatal(err)
	}
	got, err := LoadAttachment(e.common, "follow-ups", e.o)
	if err != nil || got != a {
		t.Fatalf("read back %+v, %v; want %+v", got, err, a)
	}
	dir, _ := e.dir(t)
	for path, want := range map[string]os.FileMode{
		dir:                           0o700,
		filepath.Join(dir, "presets"): 0o700,
		filepath.Join(dir, "presets", "follow-ups.json"): 0o600,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s has mode %#o, want %#o", path, fi.Mode().Perm(), want)
		}
	}
	bad := a
	bad.Preset = "idle-pickup"
	bad.State = "attached"
	if _, err := writeAttachment(e.common, bad, e.o, nil); err == nil || !strings.Contains(err.Error(), "not attachable") {
		t.Errorf("writing an unattachable attach: err = %v", err)
	}
}

func TestWriteAttachmentRefusesBeforeReplacing(t *testing.T) {
	e := setup(t)
	_, real := e.dir(t)
	good := Attachment{Preset: "merge-on-green", State: "detached", Repo: real, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: atStr}
	if _, err := writeAttachment(e.common, good, e.o, nil); err != nil {
		t.Fatal(err)
	}
	dir, _ := e.dir(t)
	file := filepath.Join(dir, "presets", "merge-on-green.json")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.State = StateAttached
	bad.Until = atStr
	if _, err := writeAttachment(e.common, bad, e.o, nil); err == nil || !strings.Contains(err.Error(), "is not after its at") {
		t.Fatalf("writeAttachment of an until not after at: err = %v", err)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("record after the refused write = %q, %v; want it unchanged %q", after, err, before)
	}
}

func TestAttachUntilBeyondYear9999(t *testing.T) {
	e := setup(t)
	tomb := e.attachment(t, "merge-on-green")
	tomb["state"] = "detached"
	file := e.writePreset(t, "merge-on-green", mustJSON(t, tomb))
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	const until = "9999-12-31T23:59:59-01:00"
	code, stdout, stderr := e.run(t, Request{Action: "attach", Preset: "merge-on-green", Until: until})
	if want := "crew: policy: --until " + until + " is past year 9999\n"; code != 1 || stdout != "" || stderr != want {
		t.Fatalf("attach = %d %q %q, want %q", code, stdout, stderr, want)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("tombstone after the refused attach = %q, %v; want it unchanged %q", after, err, before)
	}
}

func TestParseUntil(t *testing.T) {
	now := time.Date(2026, 11, 19, 1, 2, 3, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Time
		err  bool
	}{
		{in: "8h", want: now.Add(8 * time.Hour)},
		{in: "90m", want: now.Add(90 * time.Minute)},
		{in: "2026-11-20T00:00:00Z", want: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)},
		{in: "2026-11-20T02:00:00+02:00", want: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)},
		{in: "0s", err: true},
		{in: "-1h", err: true},
		{in: "tomorrow", err: true},
		{in: "", err: true},
	} {
		got, err := parseUntil(tc.in, now)
		if tc.err {
			if err == nil {
				t.Errorf("parseUntil(%q) = %v, want an error", tc.in, got)
			}
			continue
		}
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("parseUntil(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
}

func TestResolve(t *testing.T) {
	const expiredUntil = "2026-11-18T09:00:00Z" // before setup's Now
	for _, tc := range []struct {
		name        string
		record      func(m map[string]any) // nil: no merge-on-green record
		refused     bool                   // the record is written with mode 0644
		defaults    []string
		defaultsErr error
		nilDefaults bool
		source      string
		inForce     bool
		hasRecord   bool
		warnings    []string
	}{
		{name: "no record, default", defaults: []string{"merge-on-green"}, source: "default", inForce: true},
		{name: "no record, not default", defaults: []string{"follow-ups"}, source: "absent"},
		{name: "tombstone over a default", defaults: []string{"merge-on-green"},
			record: func(m map[string]any) { m["state"] = "detached" }, source: "detached", hasRecord: true},
		{name: "attached", record: func(m map[string]any) {}, source: "attached", inForce: true, hasRecord: true},
		{name: "attached until the future", record: func(m map[string]any) { m["until"] = "2026-11-19T09:00:00Z" },
			source: "attached", inForce: true, hasRecord: true},
		{name: "expired without prior, default", defaults: []string{"merge-on-green"},
			record: func(m map[string]any) {
				m["at"] = "2026-11-18T01:00:00Z"
				m["until"] = expiredUntil
			}, source: "default", inForce: true},
		{name: "expired without prior, no default",
			record: func(m map[string]any) {
				m["at"] = "2026-11-18T01:00:00Z"
				m["until"] = expiredUntil
			}, source: "expired", hasRecord: true},
		{name: "expired with prior, default", defaults: []string{"merge-on-green"},
			record: func(m map[string]any) {
				m["at"] = "2026-11-18T01:00:00Z"
				m["until"] = expiredUntil
				m["prior"] = "detached"
			}, source: "expired", hasRecord: true},
		{name: "expires exactly now", record: func(m map[string]any) {
			m["at"] = "2026-11-18T01:00:00Z"
			m["until"] = atStr
		}, source: "expired", hasRecord: true},
		{name: "refused record over a default", defaults: []string{"merge-on-green"},
			record: func(m map[string]any) {}, refused: true, source: "refused"},
		{name: "defaults error", defaultsErr: errors.New("dispatch-config exited 1"), source: "absent",
			warnings: []string{"cannot read the owner's policy.defaults, so no preset is on by default — dispatch-config exited 1"}},
		{name: "no settings reader", nilDefaults: true, source: "absent",
			warnings: []string{"cannot read the owner's policy.defaults, so no preset is on by default — no settings reader"}},
		{name: "unknown and non-defaultable names dropped", defaults: []string{"night", "bogus", "merge-on-green"},
			source: "default", inForce: true, warnings: []string{
				"settings policy.defaults names night, which is not defaultable; ignored",
				"settings policy.defaults names bogus, which is not a preset; ignored",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.defaults, e.defaultsErr = tc.defaults, tc.defaultsErr
			if tc.nilDefaults {
				e.o.Defaults = nil
			}
			if tc.record != nil {
				rec := e.attachment(t, "merge-on-green")
				tc.record(rec)
				file := e.writePreset(t, "merge-on-green", mustJSON(t, rec))
				if tc.refused {
					if err := os.Chmod(file, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			states, warnings, err := Resolve(e.common, e.o)
			if err != nil {
				t.Fatal(err)
			}
			if len(states) != len(Catalog) {
				t.Fatalf("%d states, want one per catalog preset", len(states))
			}
			for i, s := range states {
				if s.Preset.Name != Catalog[i].Name {
					t.Errorf("states[%d] is %s, want %s", i, s.Preset.Name, Catalog[i].Name)
				}
			}
			s := states[0]
			if s.Source != tc.source || s.InForce != tc.inForce || (s.Record != nil) != tc.hasRecord {
				t.Errorf("merge-on-green = %+v; want source %s, in force %v, record %v", s, tc.source, tc.inForce, tc.hasRecord)
			}
			if tc.refused && !strings.Contains(s.Reason, "no group or other permission bits") {
				t.Errorf("refused reason %q", s.Reason)
			}
			if !slices.Equal(warnings, tc.warnings) {
				t.Errorf("warnings = %q\nwant %q", warnings, tc.warnings)
			}
		})
	}
}

func TestResolveReadsDefaultsOnce(t *testing.T) {
	e := setup(t)
	calls := 0
	e.o.Defaults = func() ([]string, error) {
		calls++
		return []string{"merge-on-green", "follow-ups"}, nil
	}
	states, _, err := Resolve(e.common, e.o)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("Defaults called %d times, want 1", calls)
	}
	if !states[0].InForce || !states[1].InForce || states[1].Source != "default" {
		t.Errorf("states = %+v", states)
	}
	for _, s := range states[2:] {
		if s.Source != "absent" || s.InForce {
			t.Errorf("%s = %+v, want absent", s.Preset.Name, s)
		}
	}
}

func TestResolvePreset(t *testing.T) {
	e := setup(t)
	e.o.Defaults = func() ([]string, error) {
		t.Fatal("Defaults read for a preset that is not defaultable")
		return nil, nil
	}
	night, _ := LookupPreset("night")
	s, err := ResolvePreset(e.common, night, e.o)
	if err != nil || s.Source != "absent" || s.InForce {
		t.Errorf("night = %+v, %v; want absent", s, err)
	}

	mog, _ := LookupPreset("merge-on-green")
	rec := e.attachment(t, "merge-on-green")
	e.writePreset(t, "merge-on-green", mustJSON(t, rec))
	if s, err := ResolvePreset(e.common, mog, e.o); err != nil || s.Source != "attached" || !s.InForce {
		t.Errorf("attached merge-on-green = %+v, %v (Defaults must not be read)", s, err)
	}

	e = setup(t)
	e.defaultsErr = errors.New("dispatch-config exited 1")
	s, err = ResolvePreset(e.common, mog, e.o)
	if err == nil || err.Error() != "dispatch-config exited 1" {
		t.Errorf("defaults error: err = %v", err)
	}
	if s.Source != "absent" || s.InForce {
		t.Errorf("defaults error: state = %+v, want absent", s)
	}

	e.o.Defaults = nil
	if _, err := ResolvePreset(e.common, mog, e.o); err == nil || err.Error() != "no settings reader" {
		t.Errorf("nil Defaults: err = %v", err)
	}
}

// label is how attach and detach name e's repo.
func (e *env) label(t *testing.T) string {
	t.Helper()
	_, real := e.dir(t)
	return RepoLabel(real)
}

func TestAttachOwnerRefusals(t *testing.T) {
	refuseAttach := func(t *testing.T, e *env, want string) {
		t.Helper()
		code, stdout, stderr := e.run(t, Request{Action: "attach", Preset: "merge-on-green", Until: "8h"})
		if code != 1 || stdout != "" || stderr != want {
			t.Fatalf("attach = %d %q %q, want %q", code, stdout, stderr, want)
		}
		assertNothingWritten(t, e)
	}
	for _, m := range ownerMarkers {
		t.Run(m.name, func(t *testing.T) {
			e := setup(t)
			e.vars[m.name] = "x"
			refuseAttach(t, e, "crew: policy: "+m.name+" is set, so this is "+m.kind+" session, and only the repo owner writes a standing policy; unset it if your own shell exported it\n")
		})
	}
	t.Run("no tty", func(t *testing.T) {
		e := setup(t)
		e.o.IsTTY = func() bool { return false }
		refuseAttach(t, e, "crew: policy: stdin is not a terminal: writing a standing policy needs your own terminal (not an agent's shell tool or Claude Code's ! prefix)\n")
	})
	t.Run("stamped pane", func(t *testing.T) {
		e := setup(t)
		e.o.Sender.Tmux = &tmuxtest.Fake{Out: map[string]string{"list-panes": "100\x1ffeat/x\x1flead\x1fc1\x1f@1\x1f%1\n"}}
		refuseAttach(t, e, "crew: policy: this is a crew pane (pane %1 is stamped as the lead of feat/x), and only the repo owner writes a standing policy, from their own terminal\n")
	})
}

func TestAttachRefusals(t *testing.T) {
	night, _ := LookupPreset("night")
	idle, _ := LookupPreset("idle-pickup")
	deploy, _ := LookupPreset("auto-deploy")
	for _, tc := range []struct {
		name, preset, until, want string
	}{
		{"unknown preset", "bogus", "", "unknown preset bogus"},
		{"night", "night", "8h", night.Unavailable},
		{"idle-pickup", "idle-pickup", "", idle.Unavailable},
		{"auto-deploy", "auto-deploy", "24h", deploy.Unavailable},
		{"until in the past", "merge-on-green", "2026-11-18T00:00:00Z", "--until 2026-11-18T00:00:00Z is not in the future"},
		{"until now", "merge-on-green", atStr, "--until " + atStr + " is not in the future"},
		{"until unparsable", "merge-on-green", "tomorrow", `--until "tomorrow" is neither an RFC 3339 time nor a duration such as 8h`},
		{"until negative", "merge-on-green", "-1h", `--until "-1h" is not a positive duration`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			code, stdout, stderr := e.run(t, Request{Action: "attach", Preset: tc.preset, Until: tc.until})
			if code != 1 || stdout != "" || stderr != "crew: policy: "+tc.want+"\n" {
				t.Fatalf("attach = %d %q %q, want %q", code, stdout, stderr, tc.want)
			}
			assertNothingWritten(t, e)
		})
	}
}

func TestAttachOutput(t *testing.T) {
	const until = "2026-11-19T09:02:03Z" // 8h after setup's Now
	for _, tc := range []struct {
		name     string
		until    string
		defaults []string
		tomb     bool
		tail     string
	}{
		{name: "permanent", tail: "; grants merge\n"},
		{name: "permanent, default", defaults: []string{"merge-on-green"}, tail: "; grants merge\n"},
		{name: "until", until: "8h", tail: ", until " + until + "; grants merge\n"},
		{name: "until, default", until: "8h", defaults: []string{"merge-on-green"},
			tail: ", until " + until + "; grants merge; it is also on by default, so it stays on after " + until + "\n"},
		{name: "until RFC 3339, default over a tombstone", until: until, defaults: []string{"merge-on-green"}, tomb: true,
			tail: ", until " + until + "; grants merge\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.defaults = tc.defaults
			if tc.tomb {
				tomb := e.attachment(t, "merge-on-green")
				tomb["state"] = "detached"
				e.writePreset(t, "merge-on-green", mustJSON(t, tomb))
			}
			code, stdout, stderr := e.run(t, Request{Action: "attach", Preset: "merge-on-green", Until: tc.until})
			want := "attached preset merge-on-green in " + e.label(t) + " — by owner@h1 from /dev/pts/9 at " + atStr + tc.tail
			if code != 0 || stdout != want || stderr != "" {
				t.Fatalf("attach = %d %q %q\nwant stdout %q", code, stdout, stderr, want)
			}
			a, err := LoadAttachment(e.common, "merge-on-green", e.o)
			if err != nil || a.State != "attached" || a.At != atStr || (a.Until != "") != (tc.until != "") {
				t.Errorf("record = %+v, %v", a, err)
			}
		})
	}
}

func TestAttachPrior(t *testing.T) {
	expired := func(m map[string]any) {
		m["at"] = "2026-11-18T01:00:00Z"
		m["until"] = "2026-11-18T09:00:00Z"
	}
	for _, tc := range []struct {
		name    string
		record  func(m map[string]any) // nil: no record
		refused bool
		until   string
		prior   bool
		// after is merge-on-green's source once the new record's until has
		// passed, with merge-on-green on by default.
		after string
	}{
		{name: "over a tombstone", record: func(m map[string]any) { m["state"] = "detached" }, until: "8h", prior: true, after: "expired"},
		{name: "over a refused record", record: func(m map[string]any) {}, refused: true, until: "8h", prior: true, after: "expired"},
		{name: "over an expired attach with prior", record: func(m map[string]any) {
			expired(m)
			m["prior"] = "detached"
		}, until: "8h", prior: true, after: "expired"},
		{name: "extending a running attach with prior", record: func(m map[string]any) {
			m["until"] = "2026-11-19T09:00:00Z"
			m["prior"] = "detached"
		}, until: "12h", prior: true, after: "expired"},
		{name: "over an expired attach without prior", record: expired, until: "8h", after: "default"},
		{name: "over a permanent attach", record: func(m map[string]any) {}, until: "8h", after: "default"},
		{name: "over absent", until: "8h", after: "default"},
		{name: "permanent over a tombstone", record: func(m map[string]any) { m["state"] = "detached" }, after: "attached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.defaults = []string{"merge-on-green"}
			if tc.record != nil {
				rec := e.attachment(t, "merge-on-green")
				tc.record(rec)
				file := e.writePreset(t, "merge-on-green", mustJSON(t, rec))
				if tc.refused {
					if err := os.Chmod(file, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if code, _, stderr := e.run(t, Request{Action: "attach", Preset: "merge-on-green", Until: tc.until}); code != 0 {
				t.Fatalf("attach = %d %q", code, stderr)
			}
			a, err := LoadAttachment(e.common, "merge-on-green", e.o)
			if err != nil {
				t.Fatal(err)
			}
			if (a.Prior == "detached") != tc.prior {
				t.Fatalf("prior = %q, want prior %v", a.Prior, tc.prior)
			}
			e.o.Now = func() time.Time { return time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC) }
			states, _, err := Resolve(e.common, e.o)
			if err != nil {
				t.Fatal(err)
			}
			s := states[0]
			if s.Source != tc.after || s.InForce != (tc.after != "expired") {
				t.Errorf("after expiry = %s (in force %v), want %s", s.Source, s.InForce, tc.after)
			}
		})
	}
}

func TestAttachRechecksBeforeRename(t *testing.T) {
	e := setup(t)
	e.defaults = []string{"merge-on-green"}
	_, real := e.dir(t)
	beforeAttachRename = func() {
		tomb := Attachment{Preset: "merge-on-green", State: "detached", Repo: real, By: "other", Host: "h2", UID: os.Getuid(), TTY: "/dev/pts/3", At: atStr}
		if _, err := writeAttachment(e.common, tomb, e.o, nil); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { beforeAttachRename = nil })
	code, stdout, stderr := e.run(t, Request{Action: "attach", Preset: "merge-on-green", Until: "8h"})
	if code != 0 || stderr != "" {
		t.Fatalf("attach = %d %q", code, stderr)
	}
	if strings.Contains(stdout, "on by default") {
		t.Errorf("stdout %q claims the default keeps it on after a detach landed", stdout)
	}
	a, err := LoadAttachment(e.common, "merge-on-green", e.o)
	if err != nil || a.State != "attached" || a.Prior != "detached" {
		t.Fatalf("record = %+v, %v; want an attach with prior detached", a, err)
	}
}

func TestDetachUngated(t *testing.T) {
	e := setup(t)
	for _, m := range ownerMarkers {
		e.vars[m.name] = "x"
	}
	e.o.IsTTY = func() bool { return false }
	e.o.Sender.Tmux = &tmuxtest.Fake{Out: map[string]string{"list-panes": "100\x1ffeat/x\x1flead\x1fc1\x1f@1\x1f%1\n"}}
	code, stdout, stderr := e.run(t, Request{Action: "detach", Preset: "merge-on-green"})
	want := "detached preset merge-on-green in " + e.label(t) + " (it was absent) — by owner@h1 from /dev/pts/9\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("detach = %d %q %q\nwant %q", code, stdout, stderr, want)
	}
}

func TestDetachSources(t *testing.T) {
	for _, tc := range []struct {
		name     string
		preset   string
		record   func(m map[string]any) // nil: no record
		refused  bool
		defaults []string
		was      string
	}{
		{name: "absent", preset: "merge-on-green", was: "absent"},
		{name: "default", preset: "merge-on-green", defaults: []string{"merge-on-green"}, was: "default"},
		{name: "attached", preset: "merge-on-green", record: func(m map[string]any) {}, was: "attached"},
		{name: "expired", preset: "merge-on-green", record: func(m map[string]any) {
			m["at"] = "2026-11-18T01:00:00Z"
			m["until"] = "2026-11-18T09:00:00Z"
		}, was: "expired"},
		{name: "refused", preset: "merge-on-green", record: func(m map[string]any) {}, refused: true, was: "refused"},
		{name: "already detached", preset: "merge-on-green", defaults: []string{"merge-on-green"},
			record: func(m map[string]any) { m["state"] = "detached" }, was: "detached"},
		{name: "unattachable preset", preset: "night", was: "absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.defaults = tc.defaults
			if tc.record != nil {
				rec := e.attachment(t, tc.preset)
				tc.record(rec)
				file := e.writePreset(t, tc.preset, mustJSON(t, rec))
				if tc.refused {
					if err := os.Chmod(file, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			code, stdout, stderr := e.run(t, Request{Action: "detach", Preset: tc.preset})
			want := "detached preset " + tc.preset + " in " + e.label(t) + " (it was " + tc.was + ") — by owner@h1 from /dev/pts/9\n"
			if code != 0 || stdout != want || stderr != "" {
				t.Fatalf("detach = %d %q %q\nwant %q", code, stdout, stderr, want)
			}
			a, err := LoadAttachment(e.common, tc.preset, e.o)
			if err != nil || a.State != "detached" || a.By != "owner" || a.At != atStr {
				t.Errorf("record = %+v, %v; want a tombstone", a, err)
			}
		})
	}
}

func TestDetachUnknownPreset(t *testing.T) {
	e := setup(t)
	code, stdout, stderr := e.run(t, Request{Action: "detach", Preset: "bogus"})
	if code != 1 || stdout != "" || stderr != "crew: policy: unknown preset bogus\n" {
		t.Fatalf("detach = %d %q %q", code, stdout, stderr)
	}
	assertNothingWritten(t, e)
}

func TestAttachDetachAcrossRepos(t *testing.T) {
	x := emptyBatch(t)
	sub := filepath.Join(x.a, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"attach", "detach"} {
		t.Run(action+" bad path", func(t *testing.T) {
			bad := t.TempDir()
			code, stdout, stderr := x.run(t, Request{Action: action, Preset: "merge-on-green", Repos: []string{x.a, bad, x.b}})
			if code != 1 || stdout != "" || stderr != "crew: policy: --repo "+bad+" is not in a git repo\n" {
				t.Fatalf("%s = %d %q %q", action, code, stdout, stderr)
			}
			for _, repo := range []string{x.a, x.b} {
				if _, err := LoadAttachment(commonOf(repo), "merge-on-green", x.o); !errors.Is(err, ErrNoAttachment) {
					t.Fatalf("%s wrote in %s: %v", action, repo, err)
				}
			}
		})
	}
	for _, action := range []string{"attach", "detach"} {
		t.Run(action, func(t *testing.T) {
			code, stdout, stderr := x.run(t, Request{Action: action, Preset: "merge-on-green", Repos: []string{x.a, sub, x.b}})
			if code != 0 || stderr != "" {
				t.Fatalf("%s = %d %q", action, code, stderr)
			}
			lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
			if len(lines) != 2 || !strings.Contains(lines[0], " in "+x.a+" ") || !strings.Contains(lines[1], " in "+x.b+" ") {
				t.Fatalf("stdout = %q, want one line for each repo", stdout)
			}
			for _, repo := range []string{x.a, x.b} {
				a, err := LoadAttachment(commonOf(repo), "merge-on-green", x.o)
				if err != nil || a.State != action+"ed" {
					t.Fatalf("%s in %s: %+v, %v", action, repo, a, err)
				}
			}
		})
	}
}

// listJSON runs list --json in e's repo and decodes its elements.
func (e *env) listJSON(t *testing.T) ([]map[string]any, string) {
	t.Helper()
	code, stdout, stderr := e.run(t, Request{Action: "list", JSON: true})
	if code != 0 {
		t.Fatalf("list --json = %d %q %q", code, stdout, stderr)
	}
	var elems []map[string]any
	if err := json.Unmarshal([]byte(stdout), &elems); err != nil {
		t.Fatalf("list --json printed %q: %v", stdout, err)
	}
	return elems, stderr
}

func keysOf(m map[string]any) []string {
	keys := slices.Collect(maps.Keys(m))
	slices.Sort(keys)
	return keys
}

func TestListJSONKinds(t *testing.T) {
	provenance := []string{"at", "by", "host", "tty", "uid"}
	base := []string{"grants", "in_force", "kind", "name", "repo", "source"}
	withRecord := slices.Sorted(slices.Values(append(slices.Clone(base), provenance...)))
	withUntil := slices.Sorted(slices.Values(append(slices.Clone(withRecord), "until")))

	t.Run("text, attached, default, detached", func(t *testing.T) {
		e := setup(t)
		e.set(t, "night", "merge when green")
		e.defaults = []string{"follow-ups"}
		rec := e.attachment(t, "merge-on-green")
		rec["until"] = "2026-11-19T09:00:00Z"
		e.writePreset(t, "merge-on-green", mustJSON(t, rec))
		tomb := e.attachment(t, "idle-pickup")
		tomb["state"] = "detached"
		e.writePreset(t, "idle-pickup", mustJSON(t, tomb))
		_, real := e.dir(t)

		elems, stderr := e.listJSON(t)
		if stderr != "" {
			t.Errorf("stderr = %q", stderr)
		}
		if len(elems) != 4 {
			t.Fatalf("elements = %v, want text, merge-on-green, follow-ups, idle-pickup", elems)
		}
		text := elems[0]
		if want := []string{"at", "by", "host", "kind", "name", "repo", "text", "tty", "uid"}; !slices.Equal(keysOf(text), want) {
			t.Errorf("text keys = %v, want %v", keysOf(text), want)
		}
		if text["kind"] != "text" || text["name"] != "night" || text["text"] != "merge when green" || text["repo"] != real {
			t.Errorf("text element = %v", text)
		}
		for i, w := range []struct {
			name, source string
			inForce      bool
			grants       []any
			keys         []string
		}{
			{"merge-on-green", "attached", true, []any{"merge"}, withUntil},
			{"follow-ups", "default", true, []any{"follow-ups"}, base},
			{"idle-pickup", "detached", false, []any{"idle-pickup"}, withRecord},
		} {
			el := elems[i+1]
			if !slices.Equal(keysOf(el), w.keys) {
				t.Errorf("%s keys = %v, want %v", w.name, keysOf(el), w.keys)
			}
			if el["kind"] != "preset" || el["name"] != w.name || el["source"] != w.source || el["in_force"] != w.inForce ||
				el["repo"] != real || !slices.Equal(el["grants"].([]any), w.grants) {
				t.Errorf("%s element = %v", w.name, el)
			}
		}
		if mog := elems[1]; mog["by"] != "owner" || mog["host"] != "h1" || mog["tty"] != "/dev/pts/9" || mog["at"] != atStr ||
			mog["until"] != "2026-11-19T09:00:00Z" || mog["uid"] != float64(os.Getuid()) {
			t.Errorf("attached provenance = %v", mog)
		}
	})

	t.Run("expired, refused, defaults error", func(t *testing.T) {
		e := setup(t)
		e.defaultsErr = errors.New("dispatch-config exited 1")
		rec := e.attachment(t, "merge-on-green")
		rec["at"] = "2026-11-18T01:00:00Z"
		rec["until"] = "2026-11-18T09:00:00Z"
		e.writePreset(t, "merge-on-green", mustJSON(t, rec))
		if err := os.Chmod(e.writePreset(t, "follow-ups", mustJSON(t, e.attachment(t, "follow-ups"))), 0o644); err != nil {
			t.Fatal(err)
		}
		elems, stderr := e.listJSON(t)
		if len(elems) != 1 || elems[0]["source"] != "expired" || elems[0]["in_force"] != false ||
			elems[0]["until"] != "2026-11-18T09:00:00Z" || !slices.Equal(keysOf(elems[0]), withUntil) {
			t.Fatalf("elements = %v, want one expired merge-on-green", elems)
		}
		lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "crew: policy: preset follow-ups is refused — ") ||
			!strings.Contains(lines[0], "no group or other permission bits") ||
			lines[1] != "crew: policy: cannot read the owner's policy.defaults, so no preset is on by default — dispatch-config exited 1" {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("empty repo", func(t *testing.T) {
		e := setup(t)
		code, stdout, stderr := e.run(t, Request{Action: "list", JSON: true})
		if code != 0 || stdout != "[]\n" || stderr != "" {
			t.Errorf("list --json = %d %q %q", code, stdout, stderr)
		}
	})
}

func TestNoSettingsReadOutsidePresetVerbs(t *testing.T) {
	e := setup(t)
	e.o.Defaults = func() ([]string, error) {
		t.Fatal("a verb that does not resolve presets read the owner's settings")
		return nil, nil
	}
	e.set(t, "night", "merge when green")
	e.writePreset(t, "merge-on-green", mustJSON(t, e.attachment(t, "merge-on-green")))
	for _, req := range []Request{
		{Action: "list"},
		{Action: "list", Brief: true},
		{Action: "show", Name: "night"},
		{Action: "show", Name: "night", JSON: true},
	} {
		if code, _, stderr := e.run(t, req); code != 0 {
			t.Errorf("%+v = %d %q", req, code, stderr)
		}
	}
}

func TestResolveMerge(t *testing.T) {
	expired := func(m map[string]any) {
		m["at"] = "2026-11-18T01:00:00Z"
		m["until"] = "2026-11-18T09:00:00Z"
	}
	tomb := func(m map[string]any) { m["state"] = "detached" }
	for _, tc := range []struct {
		name        string
		policy      string
		preset      string                 // the preset record's name, default policy
		record      func(m map[string]any) // nil: no preset record
		refused     bool
		freeText    bool // a free-text record named policy
		defaults    []string
		defaultsErr error
		noDefaults  bool // o.Defaults fails the test when called
		grant       Grant
		warnings    []string
		err         string
		missing     bool // err wraps ErrMissing
	}{
		{name: "attached", policy: "merge-on-green", record: func(m map[string]any) {}, noDefaults: true,
			grant: Grant{Name: "merge-on-green", Preset: true, Provenance: "preset 'merge-on-green' attached by owner@h1 at " + atStr + "; grants merge"}},
		{name: "attached until", policy: "merge-on-green", record: func(m map[string]any) { m["until"] = "2026-11-19T09:00:00Z" },
			grant: Grant{Name: "merge-on-green", Preset: true, Provenance: "preset 'merge-on-green' attached by owner@h1 at " + atStr + ", until 2026-11-19T09:00:00Z; grants merge"}},
		{name: "default", policy: "merge-on-green", defaults: []string{"merge-on-green"},
			grant: Grant{Name: "merge-on-green", Preset: true, Provenance: "preset 'merge-on-green' on by default (owner settings); grants merge"}},
		{name: "default with a dropped name", policy: "merge-on-green", defaults: []string{"night", "merge-on-green"},
			grant:    Grant{Name: "merge-on-green", Preset: true, Provenance: "preset 'merge-on-green' on by default (owner settings); grants merge"},
			warnings: []string{"settings policy.defaults names night, which is not defaultable; ignored"}},
		{name: "follow-ups does not grant merge", policy: "follow-ups", defaults: []string{"follow-ups"},
			err: "preset follow-ups does not grant merge"},
		{name: "detached", policy: "merge-on-green", defaults: []string{"merge-on-green"}, record: tomb,
			err: "preset merge-on-green is detached in this repo"},
		{name: "expired", policy: "merge-on-green", record: expired,
			err: "preset merge-on-green expired at 2026-11-18T09:00:00Z"},
		{name: "expired with prior over a default", policy: "merge-on-green", defaults: []string{"merge-on-green"},
			record: func(m map[string]any) {
				expired(m)
				m["prior"] = "detached"
			}, err: "preset merge-on-green expired at 2026-11-18T09:00:00Z"},
		{name: "expired, defaults error", policy: "merge-on-green", record: expired, defaultsErr: errors.New("dispatch-config exited 1"),
			err: "preset merge-on-green expired at 2026-11-18T09:00:00Z, and the owner's defaults could not be read — dispatch-config exited 1"},
		{name: "refused", policy: "merge-on-green", defaults: []string{"merge-on-green"}, record: func(m map[string]any) {}, refused: true,
			err: "preset merge-on-green is refused — the file "},
		{name: "detached with a free-text record", policy: "merge-on-green", record: tomb, freeText: true,
			err: "preset merge-on-green is detached in this repo"},
		{name: "expired with a free-text record", policy: "merge-on-green", record: expired, freeText: true,
			err: "preset merge-on-green expired at 2026-11-18T09:00:00Z"},
		{name: "absent night, free-text night", policy: "night", freeText: true, noDefaults: true,
			grant: Grant{Name: "night", Provenance: `free-text 'night' (legacy) set by owner@h1 at ` + atStr + `: "merge when green"`}},
		{name: "absent merge-on-green, free-text", policy: "merge-on-green", freeText: true,
			grant: Grant{Name: "merge-on-green", Provenance: `free-text 'merge-on-green' (legacy) set by owner@h1 at ` + atStr + `: "merge when green"`}},
		{name: "non-catalog name, free-text", policy: "day", freeText: true, noDefaults: true,
			grant: Grant{Name: "day", Provenance: `free-text 'day' (legacy) set by owner@h1 at ` + atStr + `: "merge when green"`}},
		{name: "nothing", policy: "day", noDefaults: true, err: "no standing policy or preset 'day' in this repo", missing: true},
		{name: "nothing, preset name", policy: "merge-on-green", err: "no standing policy or preset 'merge-on-green' in this repo", missing: true},
		{name: "defaults error, nothing", policy: "merge-on-green", defaultsErr: errors.New("dispatch-config exited 1"),
			err: "preset merge-on-green is not attached, and the owner's defaults could not be read — dispatch-config exited 1"},
		{name: "defaults error, free-text", policy: "merge-on-green", defaultsErr: errors.New("dispatch-config exited 1"), freeText: true,
			grant: Grant{Name: "merge-on-green", Provenance: `free-text 'merge-on-green' (legacy) set by owner@h1 at ` + atStr + `: "merge when green"`}},
		{name: "attached despite a defaults error", policy: "merge-on-green", record: func(m map[string]any) {}, defaultsErr: errors.New("x"),
			grant: Grant{Name: "merge-on-green", Preset: true, Provenance: "preset 'merge-on-green' attached by owner@h1 at " + atStr + "; grants merge"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.defaults, e.defaultsErr = tc.defaults, tc.defaultsErr
			if tc.noDefaults {
				e.o.Defaults = func() ([]string, error) {
					t.Fatal("Defaults read where no default can decide")
					return nil, nil
				}
			}
			if tc.record != nil {
				rec := e.attachment(t, tc.policy)
				tc.record(rec)
				file := e.writePreset(t, tc.policy, mustJSON(t, rec))
				if tc.refused {
					if err := os.Chmod(file, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.freeText {
				e.writeRaw(t, tc.policy, mustJSON(t, e.record(t, tc.policy)))
			}
			g, warnings, err := ResolveMerge(e.common, tc.policy, e.o)
			if !slices.Equal(warnings, tc.warnings) {
				t.Errorf("warnings = %q, want %q", warnings, tc.warnings)
			}
			if tc.err != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.err) {
					t.Fatalf("ResolveMerge = %+v, %v; want error %q", g, err, tc.err)
				}
				if errors.Is(err, ErrMissing) != tc.missing {
					t.Errorf("errors.Is(err, ErrMissing) = %v, want %v", !tc.missing, tc.missing)
				}
				if tc.missing && err.Error() != tc.err {
					t.Errorf("err = %q, want exactly %q", err, tc.err)
				}
				return
			}
			if err != nil || g != tc.grant {
				t.Fatalf("ResolveMerge = %+v, %v\nwant %+v", g, err, tc.grant)
			}
		})
	}
}

func TestWriteAttachmentHoldsTheLockAcrossTheWrite(t *testing.T) {
	e := setup(t)
	_, real := e.dir(t)
	pdir, _, _, err := presetsDir(e.common, e.o.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(pdir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	rec := Attachment{Preset: "merge-on-green", State: "detached", Repo: real, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: atStr}
	done := make(chan error, 1)
	go func() {
		_, err := writeAttachment(e.common, rec, e.o, nil)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("writeAttachment returned %v while another holder had the lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writeAttachment did not return after the lock was released")
	}
	if a, err := LoadAttachment(e.common, "merge-on-green", e.o); err != nil || a.State != "detached" {
		t.Fatalf("record = %+v, %v; want the detached record", a, err)
	}
}

func TestAttachReadsTheClockOnce(t *testing.T) {
	e := setup(t)
	calls := 0
	e.o.Now = func() time.Time {
		calls++
		if calls == 1 {
			return time.Date(2026, 11, 19, 1, 2, 3, 900_000_000, time.UTC)
		}
		return time.Date(2026, 11, 19, 1, 2, 4, 100_000_000, time.UTC)
	}
	code, _, stderr := e.run(t, Request{Action: "attach", Preset: "merge-on-green", Until: "1s"})
	if code != 0 || stderr != "" {
		t.Fatalf("attach = %d %q", code, stderr)
	}
	a, err := LoadAttachment(e.common, "merge-on-green", e.o)
	if err != nil {
		t.Fatal(err)
	}
	if a.At != "2026-11-19T01:02:03Z" || a.Until != "2026-11-19T01:02:04Z" {
		t.Fatalf("at, until = %s, %s; want the first instant and one second later", a.At, a.Until)
	}
}
