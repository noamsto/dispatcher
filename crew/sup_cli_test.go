package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSupHelp(t *testing.T) {
	for _, args := range [][]string{
		{"sup", "--help"}, {"sup", "-h"}, {"sup", "status", "--help"}, {"sup", "run", "-h"}, {"sup", "bogus", "--help"},
	} {
		code, out, errs := crewRun(t, noCwdEnv, args...)
		if code != 0 || !strings.HasPrefix(out, "usage: crew sup <run|status|send|interrupt|show|respond|approver|pause|resume|stop> ...") || errs != "" {
			t.Errorf("crew %v = %d %q %q, want the sup screen", args, code, out, errs)
		}
	}
}

func TestSupRunMissingFlagsIsUsage(t *testing.T) {
	code, _, errs := crewRun(t, noCwdEnv, "sup", "run")
	if code != exitUsage || !strings.Contains(errs, "crew: sup run: --crew is required") {
		t.Fatalf("crew sup run = %d %q, want exit %d naming --crew", code, errs, exitUsage)
	}
}

func TestSupVerbWithoutWorkerIsUsage(t *testing.T) {
	code, _, errs := crewRun(t, noCwdEnv, "sup", "status")
	if code != exitUsage || !strings.Contains(errs, "a worker id is required") {
		t.Fatalf("crew sup status = %d %q, want exit %d", code, errs, exitUsage)
	}
}

func TestSupRefusesUnknownVerbAndBadAnswer(t *testing.T) {
	for _, args := range [][]string{
		{"sup", "bogus"},
		{"sup"},
		{"sup", "respond", "w", "r1", "answer", "--answer", "novalue"},
	} {
		code, _, errs := crewRun(t, noCwdEnv, args...)
		if code != exitUsage || !strings.Contains(errs, "usage: crew sup <run|") {
			t.Errorf("crew %v = %d %q, want usage refusal exit %d", args, code, errs, exitUsage)
		}
	}
}

func TestSupRunArgvKeepsFlagsAfterDashDash(t *testing.T) {
	var r root
	var capture passthroughCmd
	p, err := newCrewParser(&r, &capture)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Parse([]string{"sup", "run", "--crew", "c", "--", "claude", "-p", "--model=x", "--crew", "y"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Sup.Run.Argv, " "); got != "claude -p --model=x --crew y" || r.Sup.Run.Crew != "c" {
		t.Fatalf("argv %q crew %q", got, r.Sup.Run.Crew)
	}
}

func TestSupRunPolicyFlags(t *testing.T) {
	var r root
	var capture passthroughCmd
	p, err := newCrewParser(&r, &capture)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Parse([]string{"sup", "run", "--policy", "tool", "--branch", "feat/x", "--ro-root", "/a,b", "--ro-root", "/c", "--tmpdir", "/t", "--", "claude"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Sup.Run.RORoot, "|"); r.Sup.Run.Policy != "tool" || r.Sup.Run.Branch != "feat/x" || got != "/a,b|/c" || r.Sup.Run.TmpDir != "/t" {
		t.Fatalf("policy %q branch %q ro-roots %q tmpdir %q", r.Sup.Run.Policy, r.Sup.Run.Branch, got, r.Sup.Run.TmpDir)
	}

	base := []string{"sup", "run", "--crew", "c1", "--worker", "worker:feat/x#s1", "--engine", "claude",
		"--work", "/w", "--session", "6f1c2b7e-0d3a-4c1e-9a55-2f0b8e4d7a10"}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--policy", "allow-all"}, "--policy must be deny-all or tool"},
		{[]string{"--tmpdir", "/t"}, "need --policy tool"},
		{[]string{"--policy", "tool", "--branch", "feat/x", "--tmpdir", "rel/t"}, `--tmpdir "rel/t" is not absolute`},
	} {
		args := append(append(append([]string{}, base...), c.args...), "--", "claude")
		code, _, errs := crewRun(t, noCwdEnv, args...)
		if code != exitUsage || !strings.Contains(errs, c.want) {
			t.Fatalf("crew sup run %q = %d %q, want usage exit %d with %q", c.args, code, errs, exitUsage, c.want)
		}
	}
}

func TestSupRespondAnswersFileFlag(t *testing.T) {
	var r root
	var capture passthroughCmd
	p, err := newCrewParser(&r, &capture)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Parse([]string{"sup", "respond", "w", "r1", "answer", "--answers-file", "/x"}); err != nil {
		t.Fatal(err)
	}
	if got := r.Sup.Respond.AnswersFile; got != "/x" {
		t.Fatalf("AnswersFile %q, want /x", got)
	}
}

func TestSupRespondRefusesAnswerWithAnswersFile(t *testing.T) {
	code, _, errs := crewRun(t, noCwdEnv, "sup", "respond", "w", "r1", "answer", "--answer", "a=b", "--answers-file", "/x")
	if code != exitUsage || !strings.Contains(errs, "--answer and --answers-file cannot be combined") {
		t.Fatalf("crew sup respond = %d %q, want exit %d naming both flags", code, errs, exitUsage)
	}
}

func TestRespondAnswersFileDecodesVerbatim(t *testing.T) {
	const q = "Keep the user's config? $(x)=y\nline two"
	path := filepath.Join(t.TempDir(), "answers.json")
	if err := os.WriteFile(path, []byte(`{"Keep the user's config? $(x)=y\nline two": " Yes, keep it "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := respondAnswersFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[q] != " Yes, keep it " {
		t.Fatalf("answers %q, want the one verbatim pair", got)
	}
}

func TestRespondAnswersFileRefusesBadInput(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"array":    `["a"]`,
		"number":   `{"a": 1}`,
		"null":     `{"a": null}`,
		"empty":    `{}`,
		"emptykey": `{"": "b"}`,
		"invalid":  `{"a": `,
		"trailing": `{"a": "b"} x`,
	} {
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := respondAnswersFile(path); err == nil {
			t.Errorf("%s: %q decoded to %q, want an error", name, body, got)
		}
	}
	if got, err := respondAnswersFile(filepath.Join(dir, "missing.json")); err == nil {
		t.Errorf("missing file decoded to %q, want an error", got)
	}
}

func TestRespondAnswersFileRefusesUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "valid.json")
	if err := os.WriteFile(valid, []byte(`{"a": "b"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatal(err)
	}
	if got, err := respondAnswersFile(link); err == nil {
		t.Errorf("symlink decoded to %q, want an error", got)
	}

	fifo := filepath.Join(dir, "fifo.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Logf("mkfifo unavailable: %v", err)
	} else if got, err := respondAnswersFile(fifo); err == nil {
		t.Errorf("fifo decoded to %q, want an error", got)
	}

	big := filepath.Join(dir, "big.json")
	body := `{"a": "` + strings.Repeat("x", 1<<20) + `"}`
	if err := os.WriteFile(big, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := respondAnswersFile(big); err == nil {
		t.Errorf("file over 1 MiB decoded to %d answers, want an error", len(got))
	}
}

func TestRespondAnswersFileErrorsEchoNoWorkerText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answers.json")
	for _, body := range []string{
		`{"\u001b]52;c;x\u0007": 1}`,
		`{"\u001b]52;c;x\u0007": null}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := respondAnswersFile(path)
		if err == nil {
			t.Fatalf("%s decoded, want an error", body)
		}
		if msg := err.Error(); strings.ContainsAny(msg, "\x1b\x07") || strings.Contains(msg, "52;c;x") {
			t.Errorf("%s: error %q echoes worker-written text", body, msg)
		}
	}
}

func TestSupApproverInitParses(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		force bool
	}{
		{[]string{"sup", "approver", "init"}, false},
		{[]string{"sup", "approver", "init", "--force"}, true},
	} {
		var r root
		var capture passthroughCmd
		p, err := newCrewParser(&r, &capture)
		if err != nil {
			t.Fatal(err)
		}
		kctx, err := p.Parse(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if kctx.Command() != "sup approver init" || r.Sup.Approver.Init.Force != tc.force {
			t.Errorf("%v: command %q force %v, want sup approver init %v", tc.args, kctx.Command(), r.Sup.Approver.Init.Force, tc.force)
		}
	}
}

func TestSupApproverNeedsInit(t *testing.T) {
	code, _, errs := crewRun(t, noCwdEnv, "sup", "approver")
	if code != exitUsage || !strings.Contains(errs, "usage: crew sup <run|") {
		t.Fatalf("crew sup approver = %d %q, want usage refusal exit %d", code, errs, exitUsage)
	}
}

func TestSupSessionEnsureNeedsProbe(t *testing.T) {
	code, _, errs := crewRun(t, noCwdEnv, "sup", "session", "--ensure", "worker:feat/x")
	if code != exitUsage || !strings.Contains(errs, "--ensure needs --probe") {
		t.Fatalf("crew sup session --ensure = %d %q, want exit %d", code, errs, exitUsage)
	}
}
