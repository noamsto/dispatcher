package probe

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/drift"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

func envOf(m map[string]string, stderr *bytes.Buffer) Env {
	e := Env{
		Getenv: func(k string) string { return m[k] },
		Pane:   "%7",
	}
	if stderr != nil {
		e.Stderr = stderr
	}
	return e
}

// shebang is the stub scripts' interpreter line: bash by absolute path, since
// the Nix build sandbox has no /usr/bin/env.
func shebang(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	return "#!" + bash + "\n"
}

// stubBin puts executable stubs first on PATH. Each stub logs its argv, one
// bracketed word per argument, to <name>.log and then runs its body.
func stubBin(t *testing.T, stubs map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	sb := shebang(t)
	for name, body := range stubs {
		script := sb +
			"{ for a in \"$@\"; do printf '[%s]' \"$a\"; done; echo; } >>\"" + filepath.Join(dir, name+".log") + "\"\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

func readLog(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name+".log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestSampleSeam(t *testing.T) {
	cases := []struct {
		name, cmd string
		text      string
		alive     bool
	}{
		{"strips every trailing newline", `printf 'hi\n\n\n'`, "hi", true},
		{"keeps leading and inner newlines", `printf '\na\n\nb\n'`, "\na\n\nb", true},
		{"nonzero rc is not alive, output kept", `printf 'gone\n'; exit 3`, "gone", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Default(envOf(map[string]string{"CREW_STALL_SAMPLE_CMD": c.cmd}, nil))
			text, alive := p.Sample(context.Background())
			if text != c.text || alive != c.alive {
				t.Errorf("Sample = %q, %v; want %q, %v", text, alive, c.text, c.alive)
			}
		})
	}
}

func TestSeamStderrDiscarded(t *testing.T) {
	var stderr bytes.Buffer
	p := Default(envOf(map[string]string{"CREW_STALL_SAMPLE_CMD": `echo noise >&2; printf ok`}, &stderr))
	if text, _ := p.Sample(context.Background()); text != "ok" {
		t.Errorf("Sample = %q, want ok", text)
	}
	if stderr.Len() != 0 {
		t.Errorf("seam stderr leaked to Env.Stderr: %q", stderr.String())
	}
}

func TestSeamRunsUnderBashC(t *testing.T) {
	p := Default(envOf(map[string]string{"CREW_STALL_SAMPLE_CMD": `[[ -n $BASH_VERSION ]] && printf bash`}, nil))
	if text, alive := p.Sample(context.Background()); text != "bash" || !alive {
		t.Errorf("Sample = %q, %v; want bash, true", text, alive)
	}
}

func TestSampleColoredOrder(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"color cmd wins", map[string]string{"CREW_STALL_COLOR_CMD": `printf 'color\n'`, "CREW_STALL_SAMPLE_CMD": "printf sample"}, "color"},
		{"sample cmd next", map[string]string{"CREW_STALL_SAMPLE_CMD": `printf 'sample\n\n'`}, "sample"},
		{"tmux last", map[string]string{}, "tmux-colored"},
		{"failing color cmd is empty, no fallthrough", map[string]string{"CREW_STALL_COLOR_CMD": "printf partial; exit 1", "CREW_STALL_SAMPLE_CMD": "printf sample"}, ""},
	}
	tm := &tmuxtest.Fake{Out: map[string]string{"capture-pane": "tmux-colored"}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Probes{Env: envOf(c.env, nil), Tmux: tm}
			if got := p.SampleColored(context.Background()); got != c.want {
				t.Errorf("SampleColored = %q, want %q", got, c.want)
			}
		})
	}
	if got := tm.Calls(); !slices.Equal(got, []string{"capture-pane -e -p -t %7"}) {
		t.Errorf("tmux calls = %q", got)
	}
}

func TestSampleDefault(t *testing.T) {
	tm := &tmuxtest.Fake{Out: map[string]string{"capture-pane": "frame"}}
	text, alive := Probes{Env: envOf(nil, nil), Tmux: tm}.Sample(context.Background())
	if text != "frame" || !alive || !slices.Equal(tm.Calls(), []string{"capture-pane -p -t %7"}) {
		t.Errorf("Sample = %q, %v, calls %q; want frame, true, capture-pane -p -t %%7", text, alive, tm.Calls())
	}
	if text, alive := (Probes{Env: envOf(nil, nil), Tmux: &tmuxtest.Fake{}}).Sample(context.Background()); text != "" || alive {
		t.Errorf("Sample on failure = %q, %v; want empty, false", text, alive)
	}
}

func TestPaneCmd(t *testing.T) {
	t.Run("seam", func(t *testing.T) {
		p := Default(envOf(map[string]string{"CREW_STALL_PROC_CMD": `printf 'claude\n\n'; exit 1`}, nil))
		if got := p.PaneCmd(context.Background()); got != "claude" {
			t.Errorf("PaneCmd = %q, want claude (output survives a nonzero rc)", got)
		}
	})
	list := "list-panes -a -F #{pane_id}\t#{pane_current_command}\t#{pane_pid}\t#{@crew_sup}"
	for _, c := range []struct {
		name string
		tm   *tmuxtest.Fake
		want string
	}{
		{"default picks the pane's row", &tmuxtest.Fake{Out: map[string]string{list: "%1\tfish\t10\n%7\tclaude\t20\n%70\tnvim\t30"}}, "claude"},
		{"default without the pane is empty", &tmuxtest.Fake{Out: map[string]string{list: "%1\tfish\t10"}}, ""},
		{"default on failure is empty", &tmuxtest.Fake{Func: func([]string) (string, error) { return "%7\tclaude\t20", tmuxtest.ErrNoServer }}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := (Probes{Env: envOf(nil, nil), Tmux: c.tm}).PaneCmd(context.Background()); got != c.want {
				t.Errorf("PaneCmd = %q, want %q", got, c.want)
			}
		})
	}
}

func TestPaneCmdEffective(t *testing.T) {
	list := "list-panes -a -F #{pane_id}\t#{pane_current_command}\t#{pane_pid}\t#{@crew_sup}"
	never := func(context.Context) string { t.Error("Procs read"); return "" }
	table := func(s string) func(context.Context) string { return func(context.Context) string { return s } }
	for _, c := range []struct {
		name  string
		row   string
		procs func(context.Context) string
		want  string
	}{
		{"engine grandchild of a shell", "%7\tfish\t100", table("100 1 fish\n200 100 bash\n300 200 .claude-wrapped"), ".claude-wrapped"},
		{"darwin path with a space", "%7\tzsh\t100", table("100 1 /bin/zsh\n200 100 /Applications/My Tools/claude"), "claude"},
		{"only non-engine children", "%7\tfish\t100", table("100 1 fish\n200 100 sleep\n201 100 git"), "fish"},
		{"engine elsewhere in the table", "%7\tfish\t100", table("100 1 fish\n500 1 claude"), "fish"},
		{"node child only", "%7\tfish\t100", table("100 1 fish\n200 100 node"), "fish"},
		{"node child with engine grandchild", "%7\tfish\t100", table("100 1 fish\n200 100 node\n300 200 claude"), "claude"},
		{"already an engine", "%7\tclaude\t100", never, "claude"},
		{"unparsable pane_pid", "%7\tfish\tx", never, "fish"},
		{"pane_pid 1", "%7\tfish\t1", never, "fish"},
		{"nil Procs", "%7\tfish\t100", nil, "fish"},
		{"pid cycle", "%7\tfish\t100", table("100 200 fish\n200 100 bash"), "fish"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tm := &tmuxtest.Fake{Out: map[string]string{list: c.row}}
			p := Probes{Env: envOf(nil, nil), Tmux: tm, Procs: c.procs}
			if got := p.PaneCmd(context.Background()); got != c.want {
				t.Errorf("PaneCmd = %q, want %q", got, c.want)
			}
		})
	}
}

func TestProcsSeam(t *testing.T) {
	p := Default(envOf(map[string]string{"CREW_STALL_PS_CMD": `printf '1 0 init\n\n'`}, nil))
	if got := p.Procs(context.Background()); got != "1 0 init" {
		t.Errorf("Procs = %q", got)
	}
}

func TestPaneModel(t *testing.T) {
	tm := &tmuxtest.Fake{Out: map[string]string{"show-options": "qwen3"}}
	if got := (Probes{Env: envOf(nil, nil), Tmux: tm}).PaneModel(context.Background()); got != "qwen3" || !slices.Equal(tm.Calls(), []string{"show-options -pqv -t %7 @crew_model"}) {
		t.Errorf("PaneModel = %q, calls %q", got, tm.Calls())
	}
}

func TestLoadSeam(t *testing.T) {
	p := Default(envOf(map[string]string{"CREW_STALL_LOAD_CMD": `printf '3.5 8\n\n'`}, nil))
	if got := p.Load(context.Background()); got != "3.5 8" {
		t.Errorf("Load = %q, want %q", got, "3.5 8")
	}
}

func TestLoadDefault(t *testing.T) {
	if _, err := os.Stat("/proc/loadavg"); err != nil {
		t.Skip("no /proc/loadavg")
	}
	dir := stubBin(t, map[string]string{"nproc": `echo 12`})
	p := Default(envOf(nil, nil))
	re := regexp.MustCompile(`^\d+\.\d+ 12$`)
	for range 2 {
		if got := p.Load(context.Background()); !re.MatchString(got) {
			t.Errorf("Load = %q, want <load1> 12", got)
		}
	}
	if got := readLog(t, dir, "nproc"); got != "\n" {
		t.Errorf("nproc ran %q, want exactly one bare call", got)
	}
}

func TestLoadDefaultNprocFailure(t *testing.T) {
	if _, err := os.Stat("/proc/loadavg"); err != nil {
		t.Skip("no /proc/loadavg")
	}
	stubBin(t, map[string]string{"nproc": `echo junk; exit 1`})
	if got := Default(envOf(nil, nil)).Load(context.Background()); !regexp.MustCompile(`^\d+\.\d+ 1$`).MatchString(got) {
		t.Errorf("Load = %q, want <load1> 1", got)
	}
}

func TestTopSeam(t *testing.T) {
	p := Default(envOf(map[string]string{"CREW_STALL_TOP_CMD": `printf 'a 1 9.0\nb 2 8.0\nc 3 7.0\n\n'`}, nil))
	if got := p.Top(context.Background()); got != "a 1 9.0\nb 2 8.0\nc 3 7.0" {
		t.Errorf("Top = %q, want the seam output with only trailing newlines stripped", got)
	}
}

func TestTopDefault(t *testing.T) {
	dir := stubBin(t, map[string]string{"ps": `cat <<'PS'
/home/u/git/repo/.worktrees/feat-x node 4242 99.0
/srv/a b/c/d claude 77 12.0
/ init 1  0.5
PS`})
	got := Default(envOf(nil, nil)).Top(context.Background())
	if want := ".worktrees/feat-x node 4242 99.0\nc/d claude 77 12.0"; got != want {
		t.Errorf("Top = %q, want %q", got, want)
	}
	if log := readLog(t, dir, "ps"); log != "[-eo][cwd=,comm=,pid=,pcpu=][--sort=-pcpu]\n" {
		t.Errorf("ps argv = %q", log)
	}
}

func TestTopDefaultKeepsUncollapsibleLines(t *testing.T) {
	stubBin(t, map[string]string{"ps": `printf '/ init 1  0.5\n/tmp bash 9 0.0\n'`})
	if got := Default(envOf(nil, nil)).Top(context.Background()); got != "/ init 1  0.5\n/tmp bash 9 0.0" {
		t.Errorf("Top = %q", got)
	}
}

func TestTopDefaultCollapseMatchesSed(t *testing.T) {
	sed, err := exec.LookPath("sed")
	if err != nil {
		t.Skip("no sed")
	}
	lines := []string{
		"/home/u/git/repo/.worktrees/feat-x node 4242 99.0",
		"/ init 1  0.5",
		"/srv/a b/c/d claude 77 12.0",
		"/home/u/proj tsc 9  1.0",
		"/a/b/c/d/e x 1 2.0 ",
		"/a/b/c d/e f g ",
		"relative/x/y z 3 4.0",
		"/x//y z 3 4.0",
	}
	for _, line := range lines {
		cmd := exec.Command(sed, "-E", `s#.*/([^/]+/[^/]+) #\1 #`)
		cmd.Stdin = strings.NewReader(line + "\n")
		want, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		stubBin(t, map[string]string{"ps": "cat <<'PS'\n" + line + "\nPS"})
		if got := Default(envOf(nil, nil)).Top(context.Background()); got != strings.TrimSuffix(string(want), "\n") {
			t.Errorf("line %q: Top = %q, sed = %q", line, got, want)
		}
	}
}

func TestTopDefaultPsFailure(t *testing.T) {
	stubBin(t, map[string]string{"ps": `echo partial; exit 1`})
	if got := Default(envOf(nil, nil)).Top(context.Background()); got != "" {
		t.Errorf("Top = %q, want empty on ps failure", got)
	}
}

func TestRefreshBudgetSeam(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	var stderr bytes.Buffer
	p := Default(envOf(map[string]string{"CREW_BUDGET_REFRESH_CMD": `echo out; echo err >&2; echo ran >` + marker + `; exit 5`}, &stderr))
	p.RefreshBudget(context.Background())
	if b, _ := os.ReadFile(marker); string(b) != "ran\n" {
		t.Errorf("refresh seam did not run, marker = %q", b)
	}
	if stderr.Len() != 0 {
		t.Errorf("refresh stderr leaked: %q", stderr.String())
	}
}

func TestRefreshBudgetDefault(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env")
	dir := stubBin(t, map[string]string{"refresh-budget": `echo "w=${CREW_WORKER_ID-unset} id=${CREW_ID-unset} keep=${KEEP-unset}" >` + out + `; echo noise; echo err >&2`})
	t.Setenv("CREW_WORKER_ID", "w1")
	t.Setenv("CREW_ID", "c1")
	t.Setenv("KEEP", "yes")
	var stderr bytes.Buffer
	Default(envOf(nil, &stderr)).RefreshBudget(context.Background())
	if b, _ := os.ReadFile(out); string(b) != "w=unset id=unset keep=yes\n" {
		t.Errorf("refresh-budget env = %q", b)
	}
	if got := readLog(t, dir, "refresh-budget"); got != "\n" {
		t.Errorf("refresh-budget argv = %q, want none", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("refresh-budget stderr leaked: %q", stderr.String())
	}
}

func TestRefreshBudgetNoCommandIsNoop(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	Default(envOf(nil, nil)).RefreshBudget(context.Background())
}

func TestSetPaneOption(t *testing.T) {
	tm := &tmuxtest.Fake{}
	Probes{Env: envOf(nil, nil), Tmux: tm}.SetPaneOption(context.Background(), "@crew_detail", "two words")
	if got := tm.Calls(); !slices.Equal(got, []string{"set-option -p -t %7 @crew_detail two words"}) {
		t.Errorf("tmux calls = %q", got)
	}
}

// writeLib writes a stub lib defining the function the op calls.
func writeLib(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lib.sh")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The lib's function runs under bash -euo pipefail from Dir, its argv after the
// predicate, and its status leaves as status + ShOffset.
func TestSh(t *testing.T) {
	lib := writeLib(t, `_budget_windows() {
  printf '%s\n' "$*"; printf 'opts=%s\n' "$SHELLOPTS"; pwd; printf '\n'; echo warn >&2; return 3
}`)
	var stderr bytes.Buffer
	e := envOf(nil, &stderr)
	e.BudgetLib = lib
	e.Dir = t.TempDir()
	out, rc := Default(e).Sh(context.Background(), "budget", "windows", "cache.json", "claude", "1700000000")
	if rc != 3+ShOffset {
		t.Errorf("rc = %d, want %d", rc, 3+ShOffset)
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 3 || lines[0] != "cache.json claude 1700000000" || lines[2] != e.Dir {
		t.Fatalf("out = %q, want the argv, opts and cwd lines, trailing newlines stripped", out)
	}
	for _, opt := range []string{"errexit", "nounset", "pipefail"} {
		if !strings.Contains(lines[1], opt) {
			t.Errorf("bash options %q lack %s", lines[1], opt)
		}
	}
	if stderr.String() != "warn\n" {
		t.Errorf("stderr = %q, want warn", stderr.String())
	}
}

func TestShLocalModel(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dispatch-config")
	if err := os.WriteFile(bin, []byte(shebang(t)+"echo SETTINGS\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPATCH_CONFIG_BIN", bin)
	e := envOf(nil, nil)
	e.LocalModelsLib = writeLib(t, `_local_entry() { printf 'entry:%s:%s' "$1" "$2"; }`)
	out, rc := Default(e).Sh(context.Background(), "local-model", "qwen")
	if rc != ShOffset || out != "entry:SETTINGS:qwen" {
		t.Errorf("Sh = %q, %d; want the entry, %d", out, rc, ShOffset)
	}
}

// Whatever keeps the helper from running must never decode as a verdict.
func TestShRefusals(t *testing.T) {
	lib := writeLib(t, `_budget_windows() { :; }`)
	for _, tc := range []struct {
		name, op, lib, arg, msg string
	}{
		{"unknown predicate", "budget", lib, "bogus", "crew: stall-watch: unknown --sh budget predicate 'bogus'\n"},
		{"unknown op", "bogus", lib, "x", "crew: stall-watch: unknown --sh op 'bogus'\n"},
		{"unset budget lib", "budget", "", "windows", ""},
		{"missing local-models lib", "local-model", "/nonexistent/lib.sh", "m", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			e := envOf(nil, &stderr)
			e.BudgetLib = tc.lib
			if tc.op == "local-model" {
				e.LocalModelsLib = tc.lib
			}
			_, rc := Default(e).Sh(context.Background(), tc.op, tc.arg)
			if _, ok := ShVerdict(rc); ok {
				t.Errorf("rc = %d decodes as a verdict", rc)
			}
			if tc.msg != "" && stderr.String() != tc.msg {
				t.Errorf("stderr = %q, want %q", stderr.String(), tc.msg)
			}
		})
	}
}

func TestShUnstartable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, rc := Default(envOf(nil, nil)).Sh(context.Background(), "budget", "windows"); rc != -1 {
		t.Errorf("rc = %d, want -1 for a child that never started", rc)
	}
}

func TestShKilledBySignal(t *testing.T) {
	e := envOf(nil, nil)
	e.BudgetLib = writeLib(t, `kill -KILL $$`)
	if _, rc := Default(e).Sh(context.Background(), "budget", "windows"); rc != -1 {
		t.Errorf("rc = %d, want -1 for a killed child", rc)
	}
}

func realLib(t *testing.T, name string) string {
	t.Helper()
	path := "../../../../adapters/core/" + name
	if _, err := os.Stat(path); err != nil {
		drift.Missing(t, path, err)
	}
	return path
}

// The libs dispatch.sh shares, run through the probe as stall-watch does.
func TestShRealBudgetGate(t *testing.T) {
	e := envOf(nil, nil)
	e.BudgetLib = realLib(t, "budget-gate.sh")
	cache := filepath.Join(t.TempDir(), "engine-budget.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(cache, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sh := func(pred string) (string, int) {
		out, rc := Default(e).Sh(context.Background(), "budget", pred, cache, "claude", "1700000000")
		return out, rc
	}
	write(`{"fetched_epoch":1700000000,"engines":{"claude":{"windows":{"five_hour":{"used_pct":97,"resets_at":null}}}}}`)
	if out, rc := sh("windows"); rc != ShOffset || out != "five_hour\t97\t\t" {
		t.Errorf("windows over 95%% = %q, %d; want the row, %d", out, rc, ShOffset)
	}
	write(`{"fetched_epoch":1700000000,"engines":{"claude":{"windows":{"five_hour":{"used_pct":10,"resets_at":null}}}}}`)
	if out, rc := sh("windows"); rc != 1+ShOffset || out != "" {
		t.Errorf("windows clear = %q, %d; want nothing, %d", out, rc, 1+ShOffset)
	}
	if _, rc := sh("limit"); rc != 1+ShOffset {
		t.Errorf("limit clear rc = %d, want %d", rc, 1+ShOffset)
	}
	write(`{"fetched_epoch":1,"engines":{"claude":{"windows":{}}}}`)
	if _, rc := sh("windows"); rc != 2+ShOffset {
		t.Errorf("stale cache rc = %d, want %d", rc, 2+ShOffset)
	}
}

func TestShRealLocalModels(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dispatch-config")
	settings := `{"localModels":{"qwen":{"maxConcurrent":2}}}`
	if err := os.WriteFile(bin, []byte(shebang(t)+"echo '"+settings+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPATCH_CONFIG_BIN", bin)
	e := envOf(nil, nil)
	e.LocalModelsLib = realLib(t, "local-models.sh")
	out, rc := Default(e).Sh(context.Background(), "local-model", "qwen")
	if rc != ShOffset || !strings.Contains(out, `"maxConcurrent":2`) {
		t.Errorf("known model = %q, %d; want its entry, %d", out, rc, ShOffset)
	}
	if out, rc := Default(e).Sh(context.Background(), "local-model", "other"); rc != ShOffset || out != "" {
		t.Errorf("unknown model = %q, %d; want nothing, %d", out, rc, ShOffset)
	}
}

func TestBusRows(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(log, []byte("{\"a\":1}\n{\"b\":\"x\"}\n{\"torn\":"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := Default(envOf(nil, nil))
	rows, ok := p.BusRows(log, 0, 0)
	if !ok || len(rows) != 2 {
		t.Fatalf("BusRows = %d rows, ok=%v; want the 2 whole rows, true", len(rows), ok)
	}
	if s, _ := rows[1].(map[string]any)["b"].(string); s != "x" {
		t.Errorf("row 1 field b = %q, want x", s)
	}
	if _, ok := p.BusRows(dir, 0, 0); ok {
		t.Error("a directory reported ok")
	}
	if _, ok := p.BusRows(filepath.Join(dir, "missing"), 0, 0); ok {
		t.Error("a missing path reported ok")
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if rows, ok := p.BusRows(empty, 0, 0); !ok || len(rows) != 0 {
		t.Errorf("empty log = %d rows, ok=%v; want 0, true", len(rows), ok)
	}
}

func TestCancelKillsProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	p := Default(envOf(map[string]string{"CREW_BUDGET_REFRESH_CMD": `sleep 30 & echo $! >` + pidFile + `; wait`}, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		p.RefreshBudget(ctx)
		close(done)
	}()

	var pid int
	deadline := time.Now().Add(5 * time.Second)
	for pid == 0 {
		if time.Now().After(deadline) {
			t.Fatal("seam never wrote the sleep pid")
		}
		if b, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("RefreshBudget still blocked 1s after cancel")
	}

	for deadline := time.Now().Add(time.Second); ; time.Sleep(10 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("grandchild sleep %d survived the cancel", pid)
		}
	}
}

func TestCancelledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := Default(envOf(map[string]string{"CREW_STALL_SAMPLE_CMD": "printf x"}, nil))
	if text, alive := p.Sample(ctx); text != "" || alive {
		t.Errorf("Sample on a cancelled ctx = %q, %v; want empty, false", text, alive)
	}
}

func TestPaneInfo(t *testing.T) {
	list := "list-panes -a -F #{pane_id}\t#{pane_current_command}\t#{pane_pid}\t#{@crew_sup}"
	for _, c := range []struct {
		name string
		row  string
		want Pane
	}{
		{"stamped crew pane", "%7\tcrew\t20\t/s/sup.json", Pane{Cmd: "crew", PID: 20, Stamp: "/s/sup.json"}},
		{"empty stamp keeps its field", "%7\tclaude\t20\t", Pane{Cmd: "claude", PID: 20}},
		{"unparsable pid", "%7\tfish\tx\t/s", Pane{Cmd: "fish", Stamp: "/s"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := Probes{Env: envOf(nil, nil), Tmux: &tmuxtest.Fake{Out: map[string]string{list: c.row}}}
			if got := p.PaneInfo(context.Background()); got != c.want {
				t.Errorf("PaneInfo = %+v, want %+v", got, c.want)
			}
		})
	}
}
