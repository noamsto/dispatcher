package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const trialCohort = "plan=provided,spec_clean=true"

var trialIDRe = regexp.MustCompile(`routing trial (t-\d+) started`)

func trialStatePaths(t *testing.T) (routesPath, classPath string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("XDG_DATA_HOME"), "crew")
	return filepath.Join(dir, "model-route-state.json"), filepath.Join(dir, "model-class-state.json")
}

func startTrial(t *testing.T, e env, arms string) string {
	t.Helper()
	code, out, errs := crewRun(t, e, "trial", "start", "claude", "standard", "--cohort", trialCohort, "--arms", arms)
	m := trialIDRe.FindStringSubmatch(out)
	if code != 0 || m == nil || errs != "" {
		t.Fatalf("trial start: %d %q %q", code, out, errs)
	}
	return m[1]
}

func TestTrialStartWritesRouteStateOnly(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	id := startTrial(t, e, "@cheap,@standard")
	routesPath, classPath := trialStatePaths(t)
	b, err := os.ReadFile(routesPath)
	if err != nil || !strings.Contains(string(b), id) {
		t.Fatalf("route state %s: %v", b, err)
	}
	if _, err := os.Stat(classPath); !os.IsNotExist(err) {
		t.Errorf("class state written by a routing trial: %v", err)
	}
}

func TestTrialStartRefusesBadCohortKey(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	code, out, errs := crewRun(t, e, "trial", "start", "claude", "standard", "--cohort", "color=red", "--arms", "cheap,standard")
	if code == 0 || out != "" || !strings.HasPrefix(errs, "crew: trial: ") || !strings.Contains(errs, "unknown key") {
		t.Errorf("%d %q %q", code, out, errs)
	}
	routesPath, _ := trialStatePaths(t)
	if _, err := os.Stat(routesPath); !os.IsNotExist(err) {
		t.Errorf("route state written for a refused start: %v", err)
	}
}

func TestTrialRefusesAWorker(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "worker:x")
	for _, args := range [][]string{
		{"trial", "start", "claude", "standard", "--cohort", trialCohort, "--arms", "cheap,standard"},
		{"trial", "stop", "t-1"},
		{"trial", "status"},
		{"trial", "held", "feat/x"},
		{"trial", "assign", "t-1", "--branch", "feat/x", "--token", "r-00000001", "--dispatch-cohort", trialCohort, "--arm-models", "cheap=haiku,standard=sonnet"},
	} {
		code, out, errs := crewRun(t, e, args...)
		if code != exitFailure || out != "" || errs != "crew: trial: refusing to run with CREW_WORKER_ID set\n" {
			t.Errorf("crew %v: %d %q %q", args, code, out, errs)
		}
	}
	routesPath, _ := trialStatePaths(t)
	if _, err := os.Stat(routesPath); !os.IsNotExist(err) {
		t.Errorf("route state written for a worker: %v", err)
	}
}

func TestTrialStatusJSON(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	if code, out, errs := crewRun(t, e, "trial", "status", "--json"); code != 0 || out != "[]\n" || errs != "" {
		t.Fatalf("empty status: %d %q %q", code, out, errs)
	}
	id := startTrial(t, e, "cheap,standard")
	code, out, errs := crewRun(t, e, "trial", "status", "--json")
	var trials []struct {
		ID, State string
	}
	if err := json.Unmarshal([]byte(out), &trials); code != 0 || err != nil || errs != "" || len(trials) != 1 || trials[0].ID != id || trials[0].State != "active" {
		t.Fatalf("status --json: %d %q %q %v", code, out, errs, err)
	}
	code, out, errs = crewRun(t, e, "trial", "status", id)
	if code != 0 || errs != "" || !strings.HasPrefix(out, "routing trial "+id+"  active") {
		t.Errorf("status text: %d %q %q", code, out, errs)
	}
}

func TestTrialStatusUnknownID(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	code, out, errs := crewRun(t, e, "trial", "status", "t-0")
	if code == 0 || out != "" || !strings.Contains(errs, "no routing trial") {
		t.Errorf("%d %q %q", code, out, errs)
	}
}

func TestTrialStopChangesState(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	id := startTrial(t, e, "cheap,standard")
	if code, out, errs := crewRun(t, e, "trial", "stop", id); code != 0 || !strings.Contains(out, "routing trial "+id+" stopped") || errs != "" {
		t.Fatalf("stop: %d %q %q", code, out, errs)
	}
	_, out, _ := crewRun(t, e, "trial", "status", "--json")
	if strings.Contains(out, `"state":"active"`) {
		t.Errorf("trial still active: %s", out)
	}
	_, classPath := trialStatePaths(t)
	if _, err := os.Stat(classPath); !os.IsNotExist(err) {
		t.Errorf("class state written by trial stop: %v", err)
	}
}

func TestTrialStatusGarbledStateFails(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	routesPath, _ := trialStatePaths(t)
	if err := os.WriteFile(routesPath, []byte(`{"trials":[{"id":"t-1"},`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := crewRun(t, e, "trial", "status", "--json")
	if code != exitFailure || out != "[]\n" || !strings.Contains(errs, "route-state") {
		t.Errorf("%d %q %q", code, out, errs)
	}
}

func TestTrialStartRepoRefusesCredentialedOrigin(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	repo, _ := e.getwd()
	const token = "s3cr3tT0ken"
	if out, err := exec.Command("git", "-C", repo, "remote", "add", "origin", "https://user:"+token+"@github.com/o/r").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v: %s", err, out)
	}
	code, out, errs := crewRun(t, e, "trial", "start", "claude", "standard", "--cohort", trialCohort, "--arms", "cheap,standard", "--repo")
	if code != exitFailure || out != "" || !strings.Contains(errs, "--repo") || strings.Contains(errs, token) {
		t.Errorf("%d %q %q", code, out, errs)
	}
	routesPath, _ := trialStatePaths(t)
	if _, err := os.Stat(routesPath); !os.IsNotExist(err) {
		t.Errorf("route state written for a refused --repo: %v", err)
	}
}

func TestTrialStartRepoLowercasesTheSlug(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	repo, _ := e.getwd()
	if out, err := exec.Command("git", "-C", repo, "remote", "add", "origin", "https://github.com/ACME/Widget").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v: %s", err, out)
	}
	if code, out, errs := crewRun(t, e, "trial", "start", "claude", "standard", "--cohort", trialCohort, "--arms", "cheap,standard", "--repo"); code != 0 || errs != "" {
		t.Fatalf("trial start: %d %q %q", code, out, errs)
	}
	_, out, _ := crewRun(t, e, "trial", "status", "--json")
	var status []struct{ Repo string }
	if err := json.Unmarshal([]byte(out), &status); err != nil || len(status) != 1 || status[0].Repo != "acme/widget" {
		t.Errorf("status --json = %q (%v), want repo acme/widget", out, err)
	}
}

const (
	seedCohort    = "claude/standard/plan=provided,spec_clean=true,profile=none,advisor=none"
	seedArmModels = "cheap=haiku,standard=sonnet"
)

func seedTrialState(t *testing.T) {
	t.Helper()
	routesPath, _ := trialStatePaths(t)
	if err := os.MkdirAll(filepath.Dir(routesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := `{"trials":[{"id":"t-1","engine":"claude","tier":"standard","cohort":"plan=provided","repo":null,` +
		`"arms":["cheap","standard"],"arm_models":{"cheap":"haiku","standard":"sonnet"},"per_arm":5,"max_days":14,` +
		`"started_ts":1,"state":"active","committed":[],"refused":0,"reserved":[]}],"routes":{},"repo_routes":{}}`
	if err := os.WriteFile(routesPath, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTrialAssignmentLifecycle(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	seedTrialState(t)

	code, out, errs := crewRun(t, e, "trial", "match", "--engine", "claude", "--tier", "standard", "--dispatch-cohort", seedCohort)
	var m struct {
		ID        string            `json:"id"`
		Arms      []string          `json:"arms"`
		ArmModels map[string]string `json:"arm_models"`
	}
	if err := json.Unmarshal([]byte(out), &m); code != 0 || err != nil || errs != "" || m.ID != "t-1" || len(m.Arms) != 2 || m.ArmModels["cheap"] != "haiku" {
		t.Fatalf("match: %d %q %q %v", code, out, errs, err)
	}

	code, out, errs = crewRun(t, e, "trial", "match", "--engine", "claude", "--tier", "trivial", "--dispatch-cohort", seedCohort)
	if code != 0 || out != "" || errs != "" {
		t.Errorf("match miss: %d %q %q", code, out, errs)
	}

	code, out, errs = crewRun(t, e, "trial", "assign", "t-1", "--branch", "feat/x", "--token", "r-00000001", "--dispatch-cohort", seedCohort, "--arm-models", seedArmModels)
	var a struct{ ID, Token, Arm, Draw string }
	if err := json.Unmarshal([]byte(out), &a); code != 0 || err != nil || errs != "" || a.ID != "t-1" || a.Token != "r-00000001" || (a.Arm != "cheap" && a.Arm != "standard") || a.Draw == "" {
		t.Fatalf("assign: %d %q %q %v", code, out, errs, err)
	}

	if code, out, errs = crewRun(t, e, "trial", "held", "feat/x"); code != 0 || out != a.Token+"\n" || errs != "" {
		t.Errorf("held reserved: %d %q %q", code, out, errs)
	}
	var status []struct {
		Reserved, Committed []map[string]any
	}
	_, out, _ = crewRun(t, e, "trial", "status", "--json")
	if err := json.Unmarshal([]byte(out), &status); err != nil || len(status) != 1 || len(status[0].Reserved) != 1 ||
		status[0].Reserved[0]["token"] != a.Token || status[0].Reserved[0]["arm"] != nil || status[0].Reserved[0]["draw"] != nil {
		t.Errorf("status --json printed a reservation's arm or draw: %q %v", out, err)
	}
	if code, out, errs = crewRun(t, e, "trial", "commit", a.Token); code != 0 || out != "" || errs != "" {
		t.Fatalf("commit: %d %q %q", code, out, errs)
	}
	_, out, _ = crewRun(t, e, "trial", "status", "--json")
	if err := json.Unmarshal([]byte(out), &status); err != nil || len(status[0].Reserved) != 0 || len(status[0].Committed) != 1 ||
		status[0].Committed[0]["arm"] != a.Arm || status[0].Committed[0]["draw"] != a.Draw {
		t.Errorf("status --json after commit: %q %v", out, err)
	}
	if code, out, errs = crewRun(t, e, "trial", "held", "feat/x", "--token", a.Token); code != 0 || out != a.Token+"\n" || errs != "" {
		t.Errorf("held committed: %d %q %q", code, out, errs)
	}
	if code, out, errs = crewRun(t, e, "trial", "held", "feat/other"); code != exitFailure || out != "" || errs != "" {
		t.Errorf("held other: %d %q %q", code, out, errs)
	}
	if code, out, errs = crewRun(t, e, "trial", "release", a.Token); code != 0 || out != "" || errs != "" {
		t.Errorf("release committed: %d %q %q", code, out, errs)
	}
	if code, _, _ = crewRun(t, e, "trial", "held", "feat/x", "--token", a.Token); code != 0 {
		t.Errorf("release dropped a committed token: %d", code)
	}
	if code, out, errs = crewRun(t, e, "trial", "commit", a.Token); code != exitFailure || out != "" || !strings.HasPrefix(errs, "crew: trial: ") {
		t.Errorf("second commit: %d %q %q", code, out, errs)
	}
}

func TestTrialAssignRefusesMalformedArmModels(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	seedTrialState(t)
	for _, am := range []string{"", "cheap=haiku", "cheap=haiku,standard", "a=1,b=2,c=3", "=x,y=z"} {
		code, out, errs := crewRun(t, e, "trial", "assign", "t-1", "--branch", "feat/x", "--token", "r-00000001", "--dispatch-cohort", seedCohort, "--arm-models", am)
		if code != exitUsage || out != "" || errs != "crew: trial: --arm-models takes a=model,b=model\n" {
			t.Errorf("%q: %d %q %q", am, code, out, errs)
		}
	}
	code, out, errs := crewRun(t, e, "trial", "assign", "t-1", "--branch", "feat/x", "--dispatch-cohort", seedCohort, "--arm-models", seedArmModels)
	if code != exitUsage || out != "" || errs != "crew: trial: --token is required\n" {
		t.Errorf("no --token: %d %q %q", code, out, errs)
	}
}

func TestTrialGarbledStateMatchAndHeld(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	routesPath, _ := trialStatePaths(t)
	if err := os.MkdirAll(filepath.Dir(routesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(routesPath, []byte(`{"trials":[{"id":"t-1"},`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := crewRun(t, e, "trial", "match", "--engine", "claude", "--tier", "standard", "--dispatch-cohort", seedCohort)
	if code != 0 || out != "" || !strings.HasPrefix(errs, "crew: trial: ") {
		t.Errorf("match: %d %q %q", code, out, errs)
	}
	code, out, errs = crewRun(t, e, "trial", "held", "feat/x")
	if code != exitTrialState || out != "" || !strings.HasPrefix(errs, "crew: trial: ") {
		t.Errorf("held: %d %q %q", code, out, errs)
	}
}

func TestTrialRefIsCanonicalAndKeysTheDraw(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	seedTrialState(t)
	repo, _ := e.getwd()
	assign := func(branch, token, ref string) (int, string, string) {
		return crewRun(t, e, "trial", "assign", "t-1", "--branch", branch, "--token", token, "--ref", ref, "--dispatch-cohort", seedCohort, "--arm-models", seedArmModels)
	}
	committedRefs := func() []string {
		t.Helper()
		_, out, _ := crewRun(t, e, "trial", "status", "--json")
		var status []struct{ Committed []struct{ Ref string } }
		if err := json.Unmarshal([]byte(out), &status); err != nil || len(status) != 1 {
			t.Fatalf("status --json: %q %v", out, err)
		}
		var refs []string
		for _, a := range status[0].Committed {
			refs = append(refs, a.Ref)
		}
		return refs
	}

	if code, out, errs := assign("feat/7-a", "r-00000007", "ENG-7"); code != 0 || errs != "" {
		t.Fatalf("assign without origin: %d %q %q", code, out, errs)
	}
	if code, _, errs := crewRun(t, e, "trial", "commit", "r-00000007"); code != 0 || errs != "" {
		t.Fatalf("commit: %d %q", code, errs)
	}
	if refs := committedRefs(); len(refs) != 1 || !strings.HasPrefix(refs[0], "/") || !strings.HasSuffix(refs[0], "/.git ENG-7") {
		t.Errorf("ref without an origin = %q, want <common git dir> ENG-7", refs)
	}

	if out, err := exec.Command("git", "-C", repo, "remote", "add", "origin", "https://github.com/o/r.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v: %s", err, out)
	}
	if code, out, errs := assign("feat/42-old-title", "r-00000042", "#42"); code != 0 || errs != "" {
		t.Fatalf("assign: %d %q %q", code, out, errs)
	}
	if code, _, errs := crewRun(t, e, "trial", "commit", "r-00000042"); code != 0 || errs != "" {
		t.Fatalf("commit: %d %q", code, errs)
	}
	if refs := committedRefs(); len(refs) != 2 || refs[1] != "o/r #42" {
		t.Errorf("refs = %q, want o/r #42 second", refs)
	}
	if code, out, errs := crewRun(t, e, "trial", "held", "feat/42-new-title", "--ref", "#42"); code != 0 || out != "r-00000042\n" || errs != "" {
		t.Errorf("held by ref: %d %q %q", code, out, errs)
	}
	if code, out, errs := crewRun(t, e, "trial", "held", "feat/42-new-title"); code != exitFailure || out != "" || errs != "" {
		t.Errorf("held without ref: %d %q %q", code, out, errs)
	}
	if code, out, errs := assign("feat/42-new-title", "r-00000043", "#42"); code != exitFailure || out != "" || !strings.Contains(errs, "o/r #42 already holds routing-trial token r-00000042") {
		t.Errorf("assign on a held ref: %d %q %q", code, out, errs)
	}

	const usage = "crew: trial: --ref takes #<issue number> or a Linear id like ENG-123\n"
	for _, ref := range []string{"42", "#", "#4a", "eng-1", "ENG-", "-1", "o/r#42", "#42\n", "ENG-1 x", "#042", "ENG-07"} {
		if code, out, errs := assign("feat/x", "r-00000099", ref); code != exitUsage || out != "" || errs != usage {
			t.Errorf("assign --ref %q: %d %q %q", ref, code, out, errs)
		}
		if code, out, errs := crewRun(t, e, "trial", "held", "feat/x", "--ref", ref); code != exitUsage || out != "" || errs != usage {
			t.Errorf("held --ref %q: %d %q %q", ref, code, out, errs)
		}
	}
}

func TestTrialRefIgnoresOriginCase(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	seedTrialState(t)
	repo, _ := e.getwd()
	if out, err := exec.Command("git", "-C", repo, "remote", "add", "origin", "https://github.com/ACME/Widget").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v: %s", err, out)
	}
	if code, out, errs := crewRun(t, e, "trial", "assign", "t-1", "--branch", "feat/5-a", "--token", "r-00000005", "--ref", "#5", "--dispatch-cohort", seedCohort, "--arm-models", seedArmModels); code != 0 || errs != "" {
		t.Fatalf("assign: %d %q %q", code, out, errs)
	}
	if code, _, errs := crewRun(t, e, "trial", "commit", "r-00000005"); code != 0 || errs != "" {
		t.Fatalf("commit: %d %q", code, errs)
	}
	if out, err := exec.Command("git", "-C", repo, "remote", "set-url", "origin", "git@github.com:acme/widget.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote set-url: %v: %s", err, out)
	}
	if code, out, errs := crewRun(t, e, "trial", "held", "feat/5-b", "--ref", "#5"); code != 0 || out != "r-00000005\n" || errs != "" {
		t.Errorf("held across origin spellings: %d %q %q", code, out, errs)
	}
	_, out, _ := crewRun(t, e, "trial", "status", "--json")
	var status []struct{ Committed []struct{ Ref string } }
	if err := json.Unmarshal([]byte(out), &status); err != nil || len(status) != 1 || len(status[0].Committed) != 1 || status[0].Committed[0].Ref != "acme/widget #5" {
		t.Errorf("status --json = %q (%v), want one committed ref acme/widget #5", out, err)
	}
}

// TestTrialStatusCountsEachSettlement pins the per-arm counts of a running, a
// merged, a failed and a superseded committed run against the ratings store.
func TestTrialStatusCountsEachSettlement(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	seedTrialState(t)
	routesPath, _ := trialStatePaths(t)
	committed := `[{"token":"r-00000001","branch":"a","arm":"cheap","draw":"0.12345","ts":1},` +
		`{"token":"r-00000002","branch":"b","arm":"cheap","draw":"0.12345","ts":1},` +
		`{"token":"r-00000003","branch":"c","arm":"cheap","draw":"0.12345","ts":1},` +
		`{"token":"r-00000004","branch":"d","arm":"cheap","draw":"0.12345","ts":1}]`
	state, err := os.ReadFile(routesPath)
	if err != nil {
		t.Fatal(err)
	}
	withCommitted := strings.Replace(string(state), `"committed":[]`, `"committed":`+committed, 1)
	if err := os.WriteFile(routesPath, []byte(withCommitted), 0o644); err != nil {
		t.Fatal(err)
	}
	store := `{"run_id":"a","engine":"claude","tier":"standard","owns_pr":true,"pr_state":"MERGED","terminal_state":"done","trial":{"token":"r-00000001"}}` + "\n" +
		`{"run_id":"b","engine":"claude","tier":"standard","owns_pr":false,"terminal_state":"failed","trial":{"token":"r-00000002"}}` + "\n" +
		`{"run_id":"c","engine":"claude","tier":"standard","owns_pr":false,"terminal_state":"done","window_end_ms":5,"trial":{"token":"r-00000003"}}` + "\n"
	storePath := filepath.Join(os.Getenv("XDG_DATA_HOME"), "crew", "ratings.jsonl")
	if err := os.WriteFile(storePath, []byte(store), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errs := crewRun(t, e, "trial", "status", "t-1")
	for _, want := range []string{
		"cheap haiku: committed 4, settled 3, merged 1, superseded 1\n",
		"standard sonnet: committed 0, settled 0, merged 0, superseded 0\n",
	} {
		if code != 0 || errs != "" || !strings.Contains(out, want) {
			t.Errorf("status text = %d %q %q, want line %q", code, out, errs, want)
		}
	}
}

// TestTrialStatusRefusesCountsFromAnUnreadableStore keeps a corrupt ratings store
// from printing zero counts for runs that did settle.
func TestTrialStatusRefusesCountsFromAnUnreadableStore(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	seedTrialState(t)
	storePath := filepath.Join(os.Getenv("XDG_DATA_HOME"), "crew", "ratings.jsonl")
	if err := os.WriteFile(storePath, []byte("not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := crewRun(t, e, "trial", "status", "t-1")
	if code != exitFailure || !strings.Contains(errs, "ratings store unreadable") || !strings.HasPrefix(out, "routing trial t-1") || strings.Contains(out, "settled") {
		t.Errorf("status = %d %q %q, want exit %d, the header, and no arm counts", code, out, errs, exitFailure)
	}
}
