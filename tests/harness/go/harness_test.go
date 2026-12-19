package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"
)

type testCase struct {
	id         string
	assertions []string
	run        func(*caseTest)
}

type caseTest struct {
	*testing.T
	want map[string]bool
	seen map[string]bool
}

type commandResult struct {
	stdout string
	stderr string
	status int
}

var repoRoot = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../../.."))
}()

// CREW_GO_BIN is the crew entrypoint — the Go binary, and since #821 the only
// thing `crew <sub>` runs. The bench adapter exports it once; a bare
// `go test ./...` builds it here, as tests/setup_suite.bash does.
func TestMain(m *testing.M) {
	dir, err := ensureCrewGoBin()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	status := m.Run()
	if dir != "" {
		os.RemoveAll(dir)
	}
	os.Exit(status)
}

// ensureCrewGoBin returns the directory holding the binary it built, or "" when
// CREW_GO_BIN was already set and nothing was built.
func ensureCrewGoBin() (string, error) {
	if os.Getenv("CREW_GO_BIN") != "" {
		return "", nil
	}
	dir, err := os.MkdirTemp("", "crew-go-harness")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "crew-go")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = filepath.Join(repoRoot, "crew")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=-buildvcs=false")
	if out, err := cmd.CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("harness: build crew-go: %w\n%s", err, out)
	}
	if err := os.Setenv("CREW_GO_BIN", bin); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// crewEntry is the entrypoint to run: the binary TestMain made sure CREW_GO_BIN
// names.
func crewEntry() string { return os.Getenv("CREW_GO_BIN") }

func TestManifest(t *testing.T) {
	cases := manifestCases()
	checkRegistryParity(t, cases)
	selected := os.Getenv("GO_HARNESS_CASE")
	seenCases := make(map[string]bool, len(cases))
	for _, tc := range cases {
		if seenCases[tc.id] {
			t.Fatalf("duplicate case ID %s", tc.id)
		}
		seenCases[tc.id] = true
	}
	if selected != "" && !seenCases[selected] {
		t.Fatalf("selected case ID is absent from registry: %s", selected)
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.id, func(t *testing.T) {
			// boundaries.tsv records private repositories, PATH stubs, and XDG data
			// roots for every case. Child-only environments avoid shared Go state.
			t.Parallel()
			ct := &caseTest{T: t, want: make(map[string]bool), seen: make(map[string]bool)}
			for _, id := range tc.assertions {
				ct.want[id] = true
			}
			tc.run(ct)
			for _, id := range tc.assertions {
				if !ct.seen[id] {
					t.Errorf("assertion %s was not exercised", id)
				}
			}
		})
	}
}

func readTSV(t *testing.T, path string) [][]string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var records [][]string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		records = append(records, strings.Split(scanner.Text(), "\t"))
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func checkRegistryParity(t *testing.T, cases []testCase) {
	t.Helper()
	wantCases := make(map[string]bool)
	for row, fields := range readTSV(t, filepath.Join(repoRoot, "tests/harness/manifest.tsv")) {
		if row > 0 {
			wantCases[fields[0]] = true
		}
	}
	wantAssertions := make(map[string]map[string]bool)
	for row, fields := range readTSV(t, filepath.Join(repoRoot, "tests/harness/assertions.tsv")) {
		if row == 0 {
			continue
		}
		if wantAssertions[fields[0]] == nil {
			wantAssertions[fields[0]] = make(map[string]bool)
		}
		wantAssertions[fields[0]][fields[1]] = true
	}
	if len(cases) != 42 || len(wantCases) != 42 {
		t.Fatalf("registry has %d cases and manifest has %d; want 42 each", len(cases), len(wantCases))
	}
	seenCases := make(map[string]bool)
	for _, tc := range cases {
		if seenCases[tc.id] || !wantCases[tc.id] {
			t.Fatalf("duplicate or unknown registry case %s", tc.id)
		}
		seenCases[tc.id] = true
		gotAssertions := make(map[string]bool)
		for _, id := range tc.assertions {
			gotAssertions[id] = true
		}
		if len(gotAssertions) != len(tc.assertions) || !reflect.DeepEqual(gotAssertions, wantAssertions[tc.id]) {
			t.Fatalf("assertion metadata differs for %s: got %v want %v", tc.id, gotAssertions, wantAssertions[tc.id])
		}
	}
}

func (t *caseTest) check(id string, ok bool, format string, args ...any) {
	t.Helper()
	if !t.want[id] {
		t.Fatalf("assertion %s is not declared for this case", id)
	}
	t.seen[id] = true
	if !ok {
		t.Errorf("%s: %s", id, fmt.Sprintf(format, args...))
	}
}

func cleanEnv(overrides map[string]string, unset ...string) []string {
	drop := map[string]bool{
		"CREW_ID": true, "CREW_WORKER_ID": true, "CREW_ROLE_ID": true,
		"DISPATCH_ENGINES": true, "TMUX": true, "TMUX_PANE": true,
		"DISPATCHER_CRITICS_DIR": true, "DISPATCHER_REVIEWERS_DIR": true,
		"DISPATCHER_SKILLS_DIR": true, "DISPATCH_PROFILE": true,
		"DISPATCH_SKIP_MODEL_CHECK": true, "DISPATCH_IGNORE_RUNG": true,
		"DISPATCH_GRANT_ROOTS": true, "DISPATCH_SPEC": true,
		"DISPATCH_SHAPE": true, "DISPATCH_DRAFT_PR": true,
		"DISPATCH_CLAUDE_CONNECTORS": true, "DISPATCH_LOCKED_SETTINGS": true,
	}
	for _, name := range unset {
		drop[name] = true
	}
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !drop[name] {
			if _, replaced := overrides[name]; !replaced {
				env = append(env, entry)
			}
		}
	}
	for name, value := range overrides {
		env = append(env, name+"="+value)
	}
	return env
}

func runCommand(dir string, env []string, name string, args ...string) commandResult {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	status := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			status = exit.ExitCode()
		} else {
			status = -1
		}
	}
	// bats `run` strips trailing newlines only (command-substitution semantics);
	// TrimSpace would also forgive leading/interior whitespace drift.
	return commandResult{strings.TrimRight(stdout.String(), "\r\n"), strings.TrimRight(stderr.String(), "\r\n"), status}
}

func writeExecutable(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
}

type repoFixture struct {
	t       *caseTest
	dir     string
	data    string
	stubDir string
	stubLog string
	env     []string
}

func newRepoFixture(t *caseTest) *repoFixture {
	t.Helper()
	base := t.TempDir()
	f := &repoFixture{t: t, dir: filepath.Join(base, "repo"), data: filepath.Join(base, "data"), stubDir: filepath.Join(base, "bin")}
	f.stubLog = filepath.Join(f.stubDir, "calls.log")
	for _, dir := range []string{f.dir, f.data, f.stubDir, filepath.Join(base, "config"), filepath.Join(base, "tmux")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.env = cleanEnv(map[string]string{
		"XDG_DATA_HOME": f.data, "XDG_CONFIG_HOME": filepath.Join(base, "config"),
		"PR_WATCH_CLOCK": filepath.Join(base, "clock"),
		"TMUX_TMPDIR":    filepath.Join(base, "tmux"), "GIT_CONFIG_GLOBAL": "/dev/null",
		"STUB_DIR": f.stubDir, "STUB_LOG": f.stubLog,
		"PATH":                f.stubDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"CREW_RATE_AUTOSWEEP": "0",
		"WORKTREE_GIT_LIB":    filepath.Join(repoRoot, "adapters/core/worktree-git.sh"),
		"DISPATCH_CONFIG_BIN": filepath.Join(repoRoot, "adapters/core/dispatch-config.sh"),
		"GRANT_CHECK_LIB":     filepath.Join(repoRoot, "adapters/core/grant-check.sh"),
		"LAUNCHER_COMMON_LIB": filepath.Join(repoRoot, "adapters/core/launcher-common.sh"),
	})
	for _, args := range [][]string{{"init", "-q", "-b", "main", "."}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "test"}} {
		result := runCommand(f.dir, f.env, "git", args...)
		if result.status != 0 {
			t.Fatalf("git %v: %s", args, result.stderr)
		}
	}
	for _, name := range []string{"claude", "codex", "cursor-agent", "pi"} {
		f.stub(name, "printf '%s\\n' \"$*\" >>\"$STUB_LOG\"\nexit 0")
	}
	return f
}

func (f *repoFixture) stub(name, body string) {
	f.t.Helper()
	writeExecutable(f.t.T, filepath.Join(f.stubDir, name), "#!/usr/bin/env bash\nset -euo pipefail\n"+body+"\n")
}

func (f *repoFixture) withEnv(values map[string]string, unset ...string) []string {
	all := make(map[string]string)
	for _, entry := range f.env {
		name, value, _ := strings.Cut(entry, "=")
		all[name] = value
	}
	for name, value := range values {
		all[name] = value
	}
	return cleanEnv(all, unset...)
}

// refreshFixture restricts PATH to the tools the script needs plus the stub
// dir, so a real claude/pi/codex/curl on the host never leaks into a run.
func refreshFixture(t *caseTest) *repoFixture {
	f := newRepoFixture(t)
	base := filepath.Dir(f.dir)
	tools, home := filepath.Join(base, "tools"), filepath.Join(base, "home")
	for _, dir := range []string{tools, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range strings.Fields("bash jq grep sed head date mkdir mv cat find env chmod tr") {
		src, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(src, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.env = f.withEnv(map[string]string{
		"HOME": home,
		"PATH": f.stubDir + string(os.PathListSeparator) + tools,
	})
	for _, name := range []string{"claude", "codex", "pi"} {
		if err := os.Remove(filepath.Join(f.stubDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.stub("cursor-agent", `printf '%s\n' "$*" >>"$STUB_LOG"
if [[ -n "${SHIM_CURSOR_FAIL:-}" ]]; then exit 1; fi
if [[ "${SHIM_CURSOR_FORMAT:-}" == grok ]]; then
cat <<'MODELS'
You are logged in with cursor.com.

Default model: grok-4.7

Available models:
  - default
  * grok-4.7 (default)
  - grok-4.6
  - composer-2.5
  - claude-opus-5-5
  - gemini-4-neon
  - gpt-6.2-sol
MODELS
exit 0
fi
cat <<'MODELS'
Available models

auto - Auto (default)
gpt-5.3-codex-low - Codex 5.3 Low
cursor-grok-4.6-high - Cursor Grok 4.6
cursor-grok-4.6-medium-fast - Cursor Grok 4.6 Medium Fast
cursor-grok-4.6-low-fast - Cursor Grok 4.6 Low Fast
claude-opus-5-high - Claude Opus 5 1M

Tip: use --model <id>
MODELS`)
	return f
}

func envValue(env []string, name string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	return ""
}

func runRefresh(f *repoFixture, env []string) commandResult {
	return runCommand(f.dir, env, "bash", filepath.Join(repoRoot, "adapters/core/refresh-models.sh"))
}

func cachePath(f *repoFixture) string { return filepath.Join(f.data, "crew/cursor-models-cache.json") }

func readJSON(t *caseTest, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func refreshShape(t *caseTest) {
	f := refreshFixture(t)
	r := runRefresh(f, f.env)
	t.check("rm-shape-script-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	cache := readJSON(t, cachePath(f))
	models := cache["models"].([]any)
	slugs := make(map[string]bool)
	for _, model := range models {
		slugs[model.(map[string]any)["slug"].(string)] = true
	}
	t.check("rm-shape-high-slug", slugs["cursor-grok-4.6-high"], "missing high slug")
	t.check("rm-shape-medium-fast-slug", slugs["cursor-grok-4.6-medium-fast"], "missing medium-fast slug")
	t.check("rm-shape-low-fast-slug", slugs["cursor-grok-4.6-low-fast"], "missing low-fast slug")
	t.check("rm-shape-excludes-auto", !slugs["auto"], "auto was cached")
	_, epochIsNumber := cache["fetched_epoch"].(float64)
	t.check("rm-shape-epoch-type", epochIsNumber, "fetched_epoch=%T", cache["fetched_epoch"])
}

func modelSlugs(models []any) []string {
	slugs := make([]string, 0, len(models))
	for _, model := range models {
		slugs = append(slugs, model.(map[string]any)["slug"].(string))
	}
	return slugs
}

func catalogIDs(section map[string]any) []string {
	models := section["models"].([]any)
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.(map[string]any)["id"].(string))
	}
	return ids
}

func refreshGrok(t *caseTest) {
	f := refreshFixture(t)
	r := runRefresh(f, f.withEnv(map[string]string{"SHIM_CURSOR_FORMAT": "grok"}))
	t.check("rm-grok-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	cache := readJSON(t, cachePath(f))
	slugs := modelSlugs(cache["models"].([]any))
	wantSlugs := []string{"grok-4.7", "grok-4.6", "composer-2.5", "claude-opus-5-5", "gemini-4-neon", "gpt-6.2-sol"}
	t.check("rm-grok-cache-slugs", strings.Join(slugs, "\n") == strings.Join(wantSlugs, "\n"), "slugs=%v", slugs)
	blank := 0
	for _, slug := range slugs {
		if slug == "" || slug == " " || slug == "default" || slug == "auto" {
			blank++
		}
	}
	t.check("rm-grok-no-blank", blank == 0, "blank=%d slugs=%v", blank, slugs)
	cat := readJSON(t, filepath.Join(f.data, "crew/model-catalog.json"))
	ids := catalogIDs(cat["grok"].(map[string]any))
	wantIDs := []string{"claude-opus-5-5", "composer-2.5", "gemini-4-neon", "gpt-6.2-sol", "grok-4.6", "grok-4.7"}
	t.check("rm-grok-catalog-ids", strings.Join(ids, "\n") == strings.Join(wantIDs, "\n"), "ids=%v", ids)
}

func refreshAtomic(t *caseTest) {
	f := refreshFixture(t)
	r := runRefresh(f, f.env)
	t.check("rm-atomic-script-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	_, err := os.Stat(cachePath(f))
	t.check("rm-atomic-cache-exists", err == nil, "cache stat: %v", err)
	tmp, _ := filepath.Glob(filepath.Join(f.data, "crew/*.tmp.*"))
	t.check("rm-atomic-no-temp-file", len(tmp) == 0, "temporary files=%v", tmp)
	models := readJSON(t, cachePath(f))["models"].([]any)
	t.check("rm-atomic-model-count", len(models) == 5, "model count=%d", len(models))
}

func seedCache(t *caseTest, f *repoFixture) []byte {
	t.Helper()
	path := cachePath(f)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"fetched_at":"stale","fetched_epoch":1,"models":[{"slug":"stale-model"}]}` + "\n")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return data
}

func refreshFailure(t *caseTest) {
	f := refreshFixture(t)
	before := seedCache(t, f)
	r := runRefresh(f, f.withEnv(map[string]string{"SHIM_CURSOR_FAIL": "1"}))
	after, _ := os.ReadFile(cachePath(f))
	t.check("rm-stub-failure-status", r.status != 0, "status=%d", r.status)
	t.check("rm-stub-failure-cache-unchanged", bytes.Equal(before, after), "cache changed")
}

func refreshAbsent(t *caseTest) {
	f := refreshFixture(t)
	before := seedCache(t, f)
	parts := strings.Split(envValue(f.env, "PATH"), string(os.PathListSeparator))
	kept := parts[:0]
	for _, dir := range parts {
		if _, err := os.Stat(filepath.Join(dir, "cursor-agent")); err != nil {
			kept = append(kept, dir)
		}
	}
	r := runRefresh(f, f.withEnv(map[string]string{"PATH": strings.Join(kept, string(os.PathListSeparator))}))
	after, _ := os.ReadFile(cachePath(f))
	t.check("rm-absent-status", r.status != 0, "status=%d", r.status)
	t.check("rm-absent-cache-unchanged", bytes.Equal(before, after), "cache changed")
}

func writeOtherEngineShims(t *caseTest, f *repoFixture) {
	t.Helper()
	writeExecutable(t.T, filepath.Join(f.stubDir, "claude"), "#!/usr/bin/env bash\necho \"Usage: claude [options]\"\n")
	writeExecutable(t.T, filepath.Join(f.stubDir, "codex"), "#!/usr/bin/env bash\nexit 0\n")
	writeExecutable(t.T, filepath.Join(f.stubDir, "pi"), `#!/usr/bin/env bash
[[ -n "${SHIM_PI_FAIL:-}" ]] && exit 1
printf 'provider    model    context  max-out\n'
printf 'openrouter  deepseek/deepseek-v4.1-flash  1M  64K\n'
printf 'anthropic   claude-haiku-4-5  200K  64K\n'
[[ -n "${SHIM_PI_EXTRA:-}" ]] && printf '%b\n' "$SHIM_PI_EXTRA"
if [[ -n "${SHIM_PI_MANY:-}" ]]; then
  for ((i = 0; i < 2100; i++)); do
    printf 'p  vendor/a-fairly-long-model-name-for-size-padding-padding-padding-%d  1M  64K\n' "$i"
  done
fi
exit 0
`)
	writeExecutable(t.T, filepath.Join(f.stubDir, "curl"), `#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
filler=$(head -c 200000 /dev/zero | tr '\0' 'a')
echo '{"data":[{"id":"deepseek/deepseek-v4.1-flash","created":1789000000,"pricing":{"prompt":"0.0000001","completion":"0.0000004"}},{"id":"filler","description":"'"$filler"'"}]}'
`)
	codexDir := filepath.Join(envValue(f.env, "HOME"), ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := `{"models":[{"slug":"gpt-5.6-sol"},{"slug":"gpt-5.5"}]}` + "\n"
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(cache), 0o644); err != nil {
		t.Fatal(err)
	}
}

func catalogPath(f *repoFixture) string { return filepath.Join(f.data, "crew/model-catalog.json") }

func engineSection(cat map[string]any, engine string) map[string]any {
	section, _ := cat[engine].(map[string]any)
	return section
}

func engineModels(cat map[string]any, engine string) []map[string]any {
	var out []map[string]any
	list, _ := engineSection(cat, engine)["models"].([]any)
	for _, m := range list {
		out = append(out, m.(map[string]any))
	}
	return out
}

func modelIDs(cat map[string]any, engine string) []string {
	var ids []string
	for _, m := range engineModels(cat, engine) {
		ids = append(ids, m["id"].(string))
	}
	return ids
}

func findModel(cat map[string]any, engine, id string) map[string]any {
	for _, m := range engineModels(cat, engine) {
		if m["id"] == id {
			return m
		}
	}
	return nil
}

func refreshCatalog(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	r := runRefresh(f, f.env)
	t.check("rm-catalog-1", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	cat := readJSON(t, catalogPath(f))
	t.check("rm-catalog-2", engineSection(cat, "claude")["source"] == "aliases", "claude=%v", cat["claude"])
	claudeIDs := strings.Join(modelIDs(cat, "claude"), ",")
	t.check("rm-catalog-3", claudeIDs == "fable,haiku,opus,sonnet", "claude ids=%s", claudeIDs)
	t.check("rm-catalog-4", engineSection(cat, "codex")["source"] == "codex models_cache.json", "codex=%v", cat["codex"])
	codexIDs := modelIDs(cat, "codex")
	t.check("rm-catalog-5", len(codexIDs) > 0 && codexIDs[0] == "gpt-5.5", "codex ids=%v", codexIDs)
	t.check("rm-catalog-6", engineSection(cat, "grok")["source"] == "cursor-agent --list-models", "grok=%v", cat["grok"])
	t.check("rm-catalog-7", findModel(cat, "grok", "cursor-grok-4.6-high") != nil, "grok ids=%v", modelIDs(cat, "grok"))
	t.check("rm-catalog-8", engineSection(cat, "pi")["source"] == "pi --list-models; openrouter /api/v1/models", "pi=%v", cat["pi"])
	flash := findModel(cat, "pi", "openrouter/deepseek/deepseek-v4.1-flash")
	price, _ := flash["price"].(map[string]any)
	t.check("rm-catalog-9", flash != nil && flash["created"] == float64(1789000000) && price["in"] == 0.0000001 && price["out"] == 0.0000004, "flash=%v", flash)
	haiku := findModel(cat, "pi", "anthropic/claude-haiku-4-5")
	t.check("rm-catalog-11", reflect.DeepEqual(haiku, map[string]any{"id": "anthropic/claude-haiku-4-5"}), "haiku=%v", haiku)
	epochsNumeric := true
	for _, section := range cat {
		fields, _ := section.(map[string]any)
		_, isNumber := fields["fetched_epoch"].(float64)
		epochsNumeric = epochsNumeric && isNumber
	}
	t.check("rm-catalog-12", epochsNumeric, "catalog=%v", cat)
}

func refreshPiFail(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	if err := os.MkdirAll(filepath.Dir(catalogPath(f)), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{"pi":{"fetched_epoch":1,"source":"old","models":[{"id":"old/pi-model"}]}}` + "\n"
	if err := os.WriteFile(catalogPath(f), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runRefresh(f, f.withEnv(map[string]string{"SHIM_PI_FAIL": "1"}))
	t.check("rm-pi-fail-1", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	t.check("rm-pi-fail-2", strings.Contains(r.stdout+"\n"+r.stderr, "pi --list-models failed"), "stdout=%q stderr=%q", r.stdout, r.stderr)
	cat := readJSON(t, catalogPath(f))
	oldPi := map[string]any{"fetched_epoch": float64(1), "source": "old", "models": []any{map[string]any{"id": "old/pi-model"}}}
	t.check("rm-pi-fail-3", reflect.DeepEqual(cat["pi"], oldPi), "pi=%v", cat["pi"])
	t.check("rm-pi-fail-4", engineSection(cat, "grok")["source"] == "cursor-agent --list-models", "grok=%v", cat["grok"])
	t.check("rm-pi-fail-5", engineSection(cat, "claude")["source"] == "aliases", "claude=%v", cat["claude"])
}

func refreshIDsDrop(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	extra := `bad  evil\x1b[31mid  1M\nbad  has$dollar  1M\nbad  spa<ce  1M\nok  good.id:1@x  1M`
	r := runRefresh(f, f.withEnv(map[string]string{"SHIM_PI_EXTRA": extra}))
	t.check("rm-ids-drop-1", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	cat := readJSON(t, catalogPath(f))
	ids := strings.Join(modelIDs(cat, "pi"), "\n")
	t.check("rm-ids-drop-2", strings.Contains(ids, "ok/good.id:1@x"), "ids=%q", ids)
	t.check("rm-ids-drop-3", !strings.Contains(ids, "evil"), "ids=%q", ids)
	t.check("rm-ids-drop-4", !strings.Contains(ids, "dollar"), "ids=%q", ids)
	t.check("rm-ids-drop-5", !strings.Contains(ids, "spa<ce"), "ids=%q", ids)
	control := 0
	for engine := range cat {
		for _, id := range modelIDs(cat, engine) {
			if strings.ContainsFunc(id, unicode.IsControl) {
				control++
			}
		}
	}
	t.check("rm-ids-drop-6", control == 0, "ids with control bytes=%d", control)
}

func refreshCap(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	r := runRefresh(f, f.withEnv(map[string]string{"SHIM_PI_MANY": "1"}))
	t.check("rm-cap-1", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	t.check("rm-cap-2", strings.Contains(r.stdout+"\n"+r.stderr, "pi: dropped"), "stdout=%q stderr=%q", r.stdout, r.stderr)
	cat := readJSON(t, catalogPath(f))
	t.check("rm-cap-3", len(engineModels(cat, "pi")) == 2000, "pi models=%d", len(engineModels(cat, "pi")))
	t.check("rm-cap-4", engineSection(cat, "claude")["source"] == "aliases", "claude=%v", cat["claude"])
}

func refreshCacheCompat(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	r := runRefresh(f, f.env)
	t.check("rm-cache-compat-1", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	cache := readJSON(t, cachePath(f))
	delete(cache, "fetched_at")
	delete(cache, "fetched_epoch")
	var models []any
	for _, slug := range []string{"gpt-5.3-codex-low", "cursor-grok-4.6-high", "cursor-grok-4.6-medium-fast", "cursor-grok-4.6-low-fast", "claude-opus-5-high"} {
		models = append(models, map[string]any{"slug": slug})
	}
	t.check("rm-cache-compat-2", reflect.DeepEqual(cache, map[string]any{"models": models}), "cache=%v", cache)
	log, _ := os.ReadFile(f.stubLog)
	if !strings.Contains(string(log), "openrouter.ai/api/v1/models") {
		t.Errorf("openrouter fetch did not reach the curl stub")
	}
}

func refreshCursorFail(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	r := runRefresh(f, f.withEnv(map[string]string{"SHIM_CURSOR_FAIL": "1"}))
	t.check("rm-cursor-fail-1", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	t.check("rm-cursor-fail-2", strings.Contains(r.stdout+"\n"+r.stderr, "cursor-agent --list-models failed"), "stdout=%q stderr=%q", r.stdout, r.stderr)
	_, hasGrok := readJSON(t, catalogPath(f))["grok"]
	t.check("rm-cursor-fail-3", !hasGrok, "catalog has grok")
}

func refreshCatalogKeyGrok(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	r := runRefresh(f, f.env)
	t.check("rm-grok-key-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	cat := readJSON(t, catalogPath(f))
	_, hasGrok := cat["grok"]
	_, hasCursor := cat["cursor"]
	t.check("rm-grok-key-has-grok", hasGrok, "catalog=%v", cat)
	t.check("rm-grok-key-no-cursor", !hasCursor, "catalog=%v", cat)
	t.check("rm-grok-key-source", engineSection(cat, "grok")["source"] == "cursor-agent --list-models", "grok=%v", cat["grok"])
}

func refreshCacheRead(t *caseTest) {
	f := refreshFixture(t)
	writeOtherEngineShims(t, f)
	writeExecutable(t.T, filepath.Join(f.stubDir, "curl"), `#!/usr/bin/env bash
echo '{"data":[{"id":"vendor/cached","pricing":{"prompt":"0.000001","completion":"0.000002","input_cache_read":"0.0000001"}},{"id":"vendor/negative","pricing":{"prompt":"0.000001","completion":"0.000002","input_cache_read":"-1"}},{"id":"vendor/garbage","pricing":{"prompt":"0.000001","completion":"0.000002","input_cache_read":"abc"}}]}'
`)
	extra := `openrouter  vendor/cached  1M  64K\nopenrouter  vendor/negative  1M  64K\nopenrouter  vendor/garbage  1M  64K`
	r := runRefresh(f, f.withEnv(map[string]string{"SHIM_PI_EXTRA": extra}))
	t.check("rm-cacheread-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
	cat := readJSON(t, catalogPath(f))
	cached := findModel(cat, "pi", "openrouter/vendor/cached")["price"].(map[string]any)
	t.check("rm-cacheread-cached", cached["cacheRead"] == 1e-7, "price=%v", cached)
	negative := findModel(cat, "pi", "openrouter/vendor/negative")["price"].(map[string]any)
	t.check("rm-cacheread-negative", negative["in"] == 0.000001 && negative["cacheRead"] == nil, "price=%v", negative)
	garbage := findModel(cat, "pi", "openrouter/vendor/garbage")["price"].(map[string]any)
	t.check("rm-cacheread-garbage", garbage["out"] == 0.000002 && garbage["cacheRead"] == nil, "price=%v", garbage)
}

type prFixture struct {
	*repoFixture
	view    string
	threads string
}

func newPRFixture(t *caseTest) *prFixture {
	f := &prFixture{repoFixture: newRepoFixture(t)}
	f.view = filepath.Join(filepath.Dir(f.dir), "view.json")
	f.threads = filepath.Join(filepath.Dir(f.dir), "threads.txt")
	_ = os.WriteFile(f.threads, nil, 0o644)
	f.stub("gh", `printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in pr) cat "$GH_VIEW" ;; api) cat "$GH_THREADS" ;; esac`)
	f.env = f.withEnv(map[string]string{"GH_VIEW": f.view, "GH_THREADS": f.threads})
	f.stubForged("exit 1")
	f.setView("aaa11", "OPEN", "SUCCESS")
	return f
}

func (f *prFixture) forgedLog() string { return filepath.Join(filepath.Dir(f.dir), "forged.log") }

func (f *prFixture) stubForged(body string) {
	prLog := filepath.Join(filepath.Dir(f.dir), "forged-pr.log")
	f.stub("forged", fmt.Sprintf("if [ \"$1\" = pr ]; then echo \"$*\" >>%q; exit 1; fi\necho \"$*\" >>%q\n%s", prLog, f.forgedLog(), body))
}

func (f *prFixture) forgedCalls() int {
	data, _ := os.ReadFile(f.forgedLog())
	return strings.Count(string(data), "\n")
}

func (f *prFixture) realClockEnv() []string { return dropEnv(f.env, "PR_WATCH_CLOCK") }

func dropEnv(env []string, drop string) []string {
	var kept []string
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); name != drop {
			kept = append(kept, entry)
		}
	}
	return kept
}

func (f *prFixture) runWatchReal(args ...string) commandResult {
	bashArgs := []string{"-euo", "pipefail", filepath.Join(repoRoot, "adapters/core/pr-watch.sh")}
	return runCommand(f.dir, f.realClockEnv(), "bash", append(bashArgs, args...)...)
}

func (f *prFixture) setView(sha, state, conclusion string) {
	f.setViewMergeable(sha, state, conclusion, "baseaaa", "MERGEABLE")
}

// setViewMergeable pins the base tip and the mergeability state, the two
// fields pr-watch fires base_sha and mergeable events on.
func (f *prFixture) setViewMergeable(sha, state, conclusion, base, mergeable string) {
	f.t.Helper()
	view := fmt.Sprintf(`{"headRefOid":%q,"state":%q,"reviewDecision":"","latestReviews":[],"statusCheckRollup":[{"name":"check","status":"COMPLETED","conclusion":%q}],"comments":[],"baseRefOid":%q,"baseRefName":"main","mergeable":%q}`+"\n", sha, state, conclusion, base, mergeable)
	if err := os.WriteFile(f.view, []byte(view), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *prFixture) runWatch(dir string, args ...string) commandResult {
	bashArgs := []string{"-euo", "pipefail", filepath.Join(repoRoot, "adapters/core/pr-watch.sh")}
	return runCommand(dir, f.env, "bash", append(bashArgs, args...)...)
}

func (f *prFixture) seed(statusID, stdoutID, stderrID string) {
	r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
	f.t.check(statusID, r.status == 0, "status=%d", r.status)
	f.t.check(stdoutID, r.stdout == "", "stdout=%q", r.stdout)
	f.t.check(stderrID, strings.Contains(r.stderr, "park ended after 1s"), "stderr=%q", r.stderr)
}

func decode(t *caseTest, value string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(value), &object); err != nil {
		t.Fatalf("invalid JSON %q: %v", value, err)
	}
	return object
}

func changed(event map[string]any) []string {
	values := event["changed"].([]any)
	result := make([]string, len(values))
	for i, value := range values {
		result[i] = value.(string)
	}
	return result
}

func prCase(kind string) func(*caseTest) {
	return func(t *caseTest) {
		f := newPRFixture(t)
		switch kind {
		case "first":
			f.seed("pw-seed-status", "pw-seed-empty-stdout", "pw-seed-timeout-stderr")
			_, err := os.Stat(filepath.Join(f.data, "crew/pr-watch/o/r/42.json"))
			t.check("pw-first-cursor-exists", err == nil, "cursor stat: %v", err)
		case "head":
			f.seed("pw-head-seed-status", "pw-head-seed-empty-stdout", "pw-head-seed-timeout-stderr")
			f.setView("bbb22", "OPEN", "SUCCESS")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			e := decode(t, r.stdout)
			t.check("pw-head-status", r.status == 0, "status=%d", r.status)
			t.check("pw-head-event-shape", strings.Join(changed(e), ",") == "head_sha" && e["pr"] == float64(42) && e["repo"] == "o/r", "event=%v", e)
			state, was := e["state"].(map[string]any), e["was"].(map[string]any)
			t.check("pw-head-state-transition", state["head_sha"] == "bbb22" && was["head_sha"] == "aaa11", "event=%v", e)
		case "thread":
			f.seed("pw-thread-seed-status", "pw-thread-seed-empty-stdout", "pw-thread-seed-timeout-stderr")
			_ = os.WriteFile(f.threads, []byte("2026-08-04T10:00:00Z\n"), 0o644)
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			e := decode(t, r.stdout)
			got := changed(e)
			sort.Strings(got)
			t.check("pw-thread-status", r.status == 0, "status=%d", r.status)
			t.check("pw-thread-change-set", strings.Join(got, ",") == "thread_at,thread_n", "changed=%v", got)
			t.check("pw-thread-count", e["state"].(map[string]any)["thread_n"] == float64(1), "event=%v", e)
		case "checks":
			f.seed("pw-checks-seed-status", "pw-checks-seed-empty-stdout", "pw-checks-seed-timeout-stderr")
			f.setView("aaa11", "OPEN", "FAILURE")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			e := decode(t, r.stdout)
			t.check("pw-checks-status", r.status == 0, "status=%d", r.status)
			t.check("pw-checks-event", strings.Join(changed(e), ",") == "checks" && e["state"].(map[string]any)["checks"] == "FAILURE", "event=%v", e)
		case "pending":
			_ = os.WriteFile(f.view, []byte(`{"headRefOid":"aaa11","state":"OPEN","reviewDecision":"","latestReviews":[],"statusCheckRollup":[{"name":"a","status":"COMPLETED","conclusion":"SUCCESS"},{"name":"b","status":"IN_PROGRESS","conclusion":""}],"comments":[]}`+"\n"), 0o644)
			f.seed("pw-pending-seed-status", "pw-pending-seed-empty-stdout", "pw-pending-seed-timeout-stderr")
			state := readJSON(t, filepath.Join(f.data, "crew/pr-watch/o/r/42.json"))
			t.check("pw-pending-state", state["checks"] == "PENDING", "state=%v", state)
		case "base-tip":
			f.seed("pw-base-seed-status", "pw-base-seed-empty-stdout", "pw-base-seed-timeout-stderr")
			f.setViewMergeable("aaa11", "OPEN", "SUCCESS", "basebbb", "MERGEABLE")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			e := decode(t, r.stdout)
			t.check("pw-base-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-base-event", strings.Join(changed(e), ",") == "base_sha", "event=%v", e)
			state, was := e["state"].(map[string]any), e["was"].(map[string]any)
			t.check("pw-base-state-transition", state["base_sha"] == "basebbb" && was["base_sha"] == "baseaaa", "event=%v", e)
		case "conflicting":
			f.seed("pw-conflict-seed-status", "pw-conflict-seed-empty-stdout", "pw-conflict-seed-timeout-stderr")
			f.setViewMergeable("aaa11", "OPEN", "SUCCESS", "baseaaa", "CONFLICTING")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			e := decode(t, r.stdout)
			t.check("pw-conflict-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-conflict-event", strings.Join(changed(e), ",") == "mergeable", "event=%v", e)
			state, was := e["state"].(map[string]any), e["was"].(map[string]any)
			t.check("pw-conflict-state-transition", state["mergeable"] == "CONFLICTING" && was["mergeable"] == "MERGEABLE", "event=%v", e)
		case "old-cursor":
			cursor := filepath.Join(f.data, "crew/pr-watch/o/r/42.json")
			if err := os.MkdirAll(filepath.Dir(cursor), 0o755); err != nil {
				t.Fatal(err)
			}
			legacy := `{"head_sha":"aaa11","state":"OPEN","review_decision":"","review_at":"","checks":"SUCCESS","thread_at":"","thread_n":0}` + "\n"
			if err := os.WriteFile(cursor, []byte(legacy), 0o644); err != nil {
				t.Fatal(err)
			}
			quiet := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-oldcursor-quiet-status", quiet.status == 0, "status=%d stderr=%q", quiet.status, quiet.stderr)
			t.check("pw-oldcursor-quiet-empty-stdout", quiet.stdout == "", "stdout=%q", quiet.stdout)
			state := readJSON(t, cursor)
			t.check("pw-oldcursor-base-backfilled", state["base_sha"] == "baseaaa", "state=%v", state)
			f.setViewMergeable("aaa11", "OPEN", "SUCCESS", "basebbb", "MERGEABLE")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			e := decode(t, r.stdout)
			t.check("pw-oldcursor-event-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-oldcursor-event", strings.Join(changed(e), ",") == "base_sha" && e["was"].(map[string]any)["base_sha"] == "baseaaa", "event=%v", e)
		case "unknown-mergeable":
			f.seed("pw-unknown-mergeable-seed-status", "pw-unknown-mergeable-seed-empty-stdout", "pw-unknown-mergeable-seed-timeout-stderr")
			f.setViewMergeable("aaa11", "OPEN", "SUCCESS", "baseaaa", "UNKNOWN")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-unknown-mergeable-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-unknown-mergeable-empty-stdout", r.stdout == "", "stdout=%q", r.stdout)
			state := readJSON(t, filepath.Join(f.data, "crew/pr-watch/o/r/42.json"))
			t.check("pw-unknown-mergeable-cursor-kept", state["mergeable"] == "MERGEABLE", "state=%v", state)
			f.setView("aaa11", "OPEN", "SUCCESS")
			again := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-unknown-mergeable-recover-status", again.status == 0, "status=%d stderr=%q", again.status, again.stderr)
			t.check("pw-unknown-mergeable-recover-empty-stdout", again.stdout == "", "stdout=%q", again.stdout)
		case "merged":
			f.seed("pw-merged-seed-status", "pw-merged-seed-empty-stdout", "pw-merged-seed-timeout-stderr")
			f.setView("aaa11", "MERGED", "SUCCESS")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			e := decode(t, r.stdout)
			t.check("pw-merged-status", r.status == 0, "status=%d", r.status)
			t.check("pw-merged-event", strings.Join(changed(e), ",") == "state" && e["state"].(map[string]any)["state"] == "MERGED", "event=%v", e)
		case "unchanged":
			f.seed("pw-unchanged-seed-status", "pw-unchanged-seed-empty-stdout", "pw-unchanged-seed-timeout-stderr")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-unchanged-status", r.status == 0, "status=%d", r.status)
			t.check("pw-unchanged-empty-stdout", r.stdout == "", "stdout=%q", r.stdout)
		case "restart":
			f.seed("pw-restart-seed-status", "pw-restart-seed-empty-stdout", "pw-restart-seed-timeout-stderr")
			f.setView("bbb22", "OPEN", "SUCCESS")
			first := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			t.check("pw-restart-event-status", first.status == 0, "status=%d", first.status)
			t.check("pw-restart-event-stdout", first.stdout != "", "stdout empty")
			second := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-restart-repeat-status", second.status == 0, "status=%d", second.status)
			t.check("pw-restart-repeat-empty-stdout", second.stdout == "", "stdout=%q", second.stdout)
		case "no-crew":
			f.seed("pw-no-crew-seed-status", "pw-no-crew-seed-empty-stdout", "pw-no-crew-seed-timeout-stderr")
			f.setView("bbb22", "OPEN", "SUCCESS")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			t.check("pw-no-crew-status", r.status == 0, "status=%d", r.status)
			t.check("pw-no-crew-event", r.stdout != "", "stdout empty")
			t.check("pw-no-crew-no-bus", !exists(filepath.Join(f.dir, ".git/crew")), "crew bus exists")
		case "explicit":
			r := f.runWatch("/", "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-explicit-repo-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-explicit-repo-cursor", exists(filepath.Join(f.data, "crew/pr-watch/o/r/42.json")), "cursor absent")
		case "derived":
			runCommand(f.dir, f.env, "git", "remote", "add", "origin", "git@github.com:o/derived.git")
			r := f.runWatch(f.dir, "42", "--timeout", "1", "--interval", "1")
			t.check("pw-derived-repo-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-derived-repo-cursor", exists(filepath.Join(f.data, "crew/pr-watch/o/derived/42.json")), "cursor absent")
		case "missing":
			r := f.runWatch(f.dir, "--repo", "o/r")
			t.check("pw-missing-pr-status", r.status == 1, "status=%d", r.status)
			t.check("pw-missing-pr-usage", strings.Contains(r.stderr, "usage: pr-watch"), "stderr=%q", r.stderr)
		case "unbounded":
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "0")
			t.check("pw-unbounded-status", r.status == 1, "status=%d", r.status)
			t.check("pw-unbounded-message", strings.Contains(r.stderr, "must be > 0"), "stderr=%q", r.stderr)
		case "unknown":
			r := f.runWatch(f.dir, "42", "--bogus")
			t.check("pw-unknown-status", r.status == 1, "status=%d", r.status)
			t.check("pw-unknown-message", strings.Contains(r.stderr, "unknown arg"), "stderr=%q", r.stderr)
		case "gh-failure":
			f.stub("gh", "exit 1")
			r := f.runWatch(f.dir, "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-gh-failure-status", r.status == 1, "status=%d", r.status)
			t.check("pw-gh-failure-message", strings.Contains(r.stderr, "could not read PR 42"), "stderr=%q", r.stderr)
		case "crew-event":
			f.seed("pw-crew-event-seed-status", "pw-crew-event-seed-empty-stdout", "pw-crew-event-seed-timeout-stderr")
			f.setView("bbb22", "OPEN", "SUCCESS")
			f.installWatchShim()
			r := runCommand(f.dir, f.withEnv(map[string]string{"CREW_ID": "c1"}), crewEntry(), "pr-watch", "42", "--repo", "o/r", "--timeout", "30", "--interval", "1")
			t.check("pw-crew-event-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-crew-event-stdout", r.stdout != "", "stdout empty")
			row := eventRow(t, filepath.Join(f.dir, ".git/crew/events.jsonl"))
			t.check("pw-crew-event-bus-row", row == "pr-watch:42|dispatcher:c1|head_sha", "row=%q", row)
		case "crew-timeout":
			f.seed("pw-crew-timeout-seed-status", "pw-crew-timeout-seed-empty-stdout", "pw-crew-timeout-seed-timeout-stderr")
			f.installWatchShim()
			r := runCommand(f.dir, f.withEnv(map[string]string{"CREW_ID": "c1"}), crewEntry(), "pr-watch", "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			t.check("pw-crew-timeout-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-crew-timeout-empty-stdout", r.stdout == "", "stdout=%q", r.stdout)
			t.check("pw-crew-timeout-no-bus-row", !exists(filepath.Join(f.dir, ".git/crew/events.jsonl")), "events file exists")
		case "crew-child-fail":
			f.stub("pr-watch", "printf '%s\\n' '{\"pr\":42,\"changed\":[\"head_sha\"]}'\nprintf '%s\\n' 'gh: something went wrong' >&2\nexit 3")
			r := runCommand(f.dir, f.withEnv(map[string]string{"CREW_ID": "c1"}), crewEntry(), "pr-watch", "42")
			t.check("pw-crew-child-status", r.status == 3, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-crew-child-stderr", strings.Contains(r.stderr, "gh: something went wrong"), "stderr=%q", r.stderr)
			t.check("pw-crew-child-no-partial-stdout", !strings.Contains(r.stdout, `"changed"`), "stdout=%q", r.stdout)
			t.check("pw-crew-child-no-bus-row", !exists(filepath.Join(f.dir, ".git/crew/events.jsonl")), "events file exists")
		case "default-clock":
			env := make([]string, 0, len(f.env))
			for _, entry := range f.env {
				name, _, _ := strings.Cut(entry, "=")
				if name == "PR_WATCH_CLOCK" {
					continue
				}
				env = append(env, entry)
			}
			started := time.Now()
			r := runCommand(f.dir, env, "bash", "-euo", "pipefail", filepath.Join(repoRoot, "adapters/core/pr-watch.sh"), "42", "--repo", "o/r", "--timeout", "1", "--interval", "1")
			elapsed := time.Since(started)
			t.check("pw-default-clock-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-default-clock-timeout-stderr", strings.Contains(r.stderr, "park ended after 1s"), "stderr=%q", r.stderr)
			t.check("pw-default-clock-elapsed", elapsed >= time.Second, "elapsed=%s", elapsed)
		case "forged-wake":
			f.seed("pw-fwake-seed-status", "pw-fwake-seed-empty-stdout", "pw-fwake-seed-timeout-stderr")
			f.setView("bbb22", "OPEN", "SUCCESS")
			f.stubForged("echo '{}'\nexec sleep 30")
			started := time.Now()
			r := f.runWatchReal("42", "--repo", "o/r", "--timeout", "60", "--interval", "30")
			elapsed := time.Since(started)
			t.check("pw-fwake-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			e := decode(t, r.stdout)
			t.check("pw-fwake-event", strings.Join(changed(e), ",") == "head_sha", "event=%v", e)
			t.check("pw-fwake-timing", elapsed < 15*time.Second, "elapsed=%s", elapsed)
		case "forged-unchanged":
			f.seed("pw-funch-seed-status", "pw-funch-seed-empty-stdout", "pw-funch-seed-timeout-stderr")
			f.stubForged(fmt.Sprintf("[ \"$(wc -l <%q)\" -gt 1 ] || echo '{}'\nexec sleep 30", f.forgedLog()))
			r := f.runWatchReal("42", "--repo", "o/r", "--timeout", "2", "--interval", "1")
			t.check("pw-funch-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-funch-empty-stdout", r.stdout == "", "stdout=%q", r.stdout)
			t.check("pw-funch-park-stderr", strings.Contains(r.stderr, "park ended"), "stderr=%q", r.stderr)
			t.check("pw-funch-calls-min", f.forgedCalls() >= 1, "calls=%d", f.forgedCalls())
			t.check("pw-funch-calls-max", f.forgedCalls() <= 5, "calls=%d", f.forgedCalls())
		case "forged-term":
			f.seed("pw-fterm-seed-status", "pw-fterm-seed-empty-stdout", "pw-fterm-seed-timeout-stderr")
			pidFile := filepath.Join(filepath.Dir(f.dir), "forged.pid")
			f.stubForged(fmt.Sprintf("echo $$ >%q\nexec sleep 46", pidFile))
			cmd := exec.Command("bash", "-euo", "pipefail", filepath.Join(repoRoot, "adapters/core/pr-watch.sh"), "42", "--repo", "o/r", "--timeout", "60", "--interval", "30")
			cmd.Dir, cmd.Env = f.dir, f.realClockEnv()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 20; i++ {
				if data, _ := os.ReadFile(pidFile); len(data) > 0 {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			data, _ := os.ReadFile(pidFile)
			t.check("pw-fterm-pid-written", len(data) > 0, "pid file empty")
			_ = cmd.Process.Signal(syscall.SIGTERM)
			started := time.Now()
			_ = cmd.Wait()
			t.check("pw-fterm-exits-promptly", time.Since(started) < 5*time.Second, "elapsed=%s", time.Since(started))
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				for i := 0; i < 10 && syscall.Kill(pid, 0) == nil; i++ {
					time.Sleep(200 * time.Millisecond)
				}
				if syscall.Kill(pid, 0) == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Errorf("forged child %d outlived the watcher", pid)
				}
			}
		case "forged-exit":
			f.seed("pw-fexit-seed-status", "pw-fexit-seed-empty-stdout", "pw-fexit-seed-timeout-stderr")
			f.stubForged("exit 1")
			r := f.runWatchReal("42", "--repo", "o/r", "--timeout", "3", "--interval", "1")
			t.check("pw-fexit-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			t.check("pw-fexit-empty-stdout", r.stdout == "", "stdout=%q", r.stdout)
			t.check("pw-fexit-calls-min", f.forgedCalls() >= 1, "calls=%d", f.forgedCalls())
			t.check("pw-fexit-calls-max", f.forgedCalls() <= 5, "calls=%d", f.forgedCalls())
		case "forged-outlive":
			f.seed("pw-fout-seed-status", "pw-fout-seed-empty-stdout", "pw-fout-seed-timeout-stderr")
			f.stubForged("echo '{}'\nexec sleep 47")
			r := f.runWatchReal("42", "--repo", "o/r", "--timeout", "2", "--interval", "1")
			t.check("pw-fout-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			p := runCommand(f.dir, f.realClockEnv(), "pgrep", "-f", "[s]leep 47")
			t.check("pw-fout-no-child", p.status != 0, "pgrep found: %q", p.stdout)
		case "no-forged":
			f.seed("pw-nofrg-seed-status", "pw-nofrg-seed-empty-stdout", "pw-nofrg-seed-timeout-stderr")
			bin := filepath.Join(filepath.Dir(f.dir), "nobin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tool := range strings.Fields("bash jq git sed sort tail grep cat mktemp mv sleep timeout mkdir rm env mkfifo kill date wc head") {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			gh, err := os.ReadFile(filepath.Join(f.stubDir, "gh"))
			if err != nil {
				t.Fatal(err)
			}
			writeExecutable(t.T, filepath.Join(bin, "gh"), string(gh))
			_ = os.Remove(f.forgedLog())
			f.setView("bbb22", "OPEN", "SUCCESS")
			bash, _ := exec.LookPath("bash")
			r := runCommand(f.dir, dropEnv(f.withEnv(map[string]string{"PATH": bin}), "PR_WATCH_CLOCK"), bash, "-euo", "pipefail", filepath.Join(repoRoot, "adapters/core/pr-watch.sh"), "42", "--repo", "o/r", "--timeout", "5", "--interval", "1")
			t.check("pw-nofrg-status", r.status == 0, "status=%d stderr=%q", r.status, r.stderr)
			e := decode(t, r.stdout)
			t.check("pw-nofrg-event", strings.Join(changed(e), ",") == "head_sha", "event=%v", e)
			t.check("pw-nofrg-no-log", !exists(f.forgedLog()), "forged.log exists")
		}
	}
}

func (f *prFixture) installWatchShim() {
	f.stub("pr-watch", fmt.Sprintf("exec bash -euo pipefail %q \"$@\"", filepath.Join(repoRoot, "adapters/core/pr-watch.sh")))
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func eventRow(t *caseTest, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The bats oracle is `jq -r 'select(.kind=="msg") | ...'` compared against the
	// full stdout: every line must parse, every msg body must be a JSON string
	// with a changed list, and all rows join with newlines — not first-row-wins.
	trimmed := strings.TrimRight(string(data), "\r\n")
	if trimmed == "" {
		return ""
	}
	var rows []string
	for _, line := range strings.Split(trimmed, "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("event log line is not JSON: %v", err)
		}
		if event["kind"] != "msg" {
			continue
		}
		body, ok := event["body"].(string)
		if !ok {
			t.Fatalf("msg event body is not a string: %v", event["body"])
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(body), &parsed); err != nil {
			t.Fatalf("msg event body is not JSON: %v", err)
		}
		changed, ok := parsed["changed"].([]any)
		if !ok || len(changed) == 0 {
			t.Fatalf("msg event body has no changed list: %v", parsed)
		}
		rows = append(rows, fmt.Sprintf("%s|%s|%s", event["from"], event["to"], changed[0]))
	}
	return strings.Join(rows, "\n")
}

func ids(values ...string) []string { return values }

func manifestCases() []testCase {
	return []testCase{
		{"refresh-models-a-realistic-list-models-fixture-parses-into-the-expected-cache-shape", ids("rm-shape-script-status", "rm-shape-high-slug", "rm-shape-medium-fast-slug", "rm-shape-low-fast-slug", "rm-shape-excludes-auto", "rm-shape-epoch-type"), refreshShape},
		{"refresh-models-the-grok-cli-list-stores-printed-base-ids-and-no-blank-slugs", ids("rm-grok-status", "rm-grok-cache-slugs", "rm-grok-no-blank", "rm-grok-catalog-ids"), refreshGrok},
		{"refresh-models-the-write-is-atomic-and-lands-at-the-cursor-models-cache-path", ids("rm-atomic-script-status", "rm-atomic-cache-exists", "rm-atomic-no-temp-file", "rm-atomic-model-count"), refreshAtomic},
		{"refresh-models-a-stubbed-cursor-agent-failure-exits-nonzero-and-leaves-an-existing-cache-untouched", ids("rm-stub-failure-status", "rm-stub-failure-cache-unchanged"), refreshFailure},
		{"refresh-models-cursor-agent-absent-from-path-exits-nonzero-and-leaves-an-existing-cache-untouched", ids("rm-absent-status", "rm-absent-cache-unchanged"), refreshAbsent},
		{"refresh-models-the-catalog-holds-all-four-engines-in-the-section-5-shape", ids("rm-catalog-1", "rm-catalog-2", "rm-catalog-3", "rm-catalog-4", "rm-catalog-5", "rm-catalog-6", "rm-catalog-7", "rm-catalog-8", "rm-catalog-9", "rm-catalog-11", "rm-catalog-12"), refreshCatalog},
		{"refresh-models-a-failing-pi-probe-keeps-pi-s-previous-snapshot-and-refreshes-the-rest", ids("rm-pi-fail-1", "rm-pi-fail-2", "rm-pi-fail-3", "rm-pi-fail-4", "rm-pi-fail-5"), refreshPiFail},
		{"refresh-models-ids-with-control-bytes-or-outside-the-shape-regex-are-dropped", ids("rm-ids-drop-1", "rm-ids-drop-2", "rm-ids-drop-3", "rm-ids-drop-4", "rm-ids-drop-5", "rm-ids-drop-6"), refreshIDsDrop},
		{"refresh-models-an-engine-list-past-128-kib-is-capped-at-2000-models-and-still-written-with-the-other-engines", ids("rm-cap-1", "rm-cap-2", "rm-cap-3", "rm-cap-4"), refreshCap},
		{"refresh-models-the-cursor-cache-is-unchanged-by-the-catalog-and-the-openrouter-fetch-goes-through-the-stub", ids("rm-cache-compat-1", "rm-cache-compat-2"), refreshCacheCompat},
		{"refresh-models-the-openrouter-cacheread-price-is-kept-only-when-it-is-a-non-negative-number", ids("rm-cacheread-status", "rm-cacheread-cached", "rm-cacheread-negative", "rm-cacheread-garbage"), refreshCacheRead},
		{"refresh-models-cursor-failing-while-another-engine-refreshes-still-exits-zero-and-warns", ids("rm-cursor-fail-1", "rm-cursor-fail-2", "rm-cursor-fail-3"), refreshCursorFail},
		{"refresh-models-refresh-models-catalog-key-grok", ids("rm-grok-key-status", "rm-grok-key-has-grok", "rm-grok-key-no-cursor", "rm-grok-key-source"), refreshCatalogKeyGrok},
		{"pr-watch-the-first-park-seeds-the-cursor-and-reports-nothing", ids("pw-seed-status", "pw-seed-empty-stdout", "pw-seed-timeout-stderr", "pw-first-cursor-exists"), prCase("first")},
		{"pr-watch-fires-on-a-head-sha-move", ids("pw-head-seed-status", "pw-head-seed-empty-stdout", "pw-head-seed-timeout-stderr", "pw-head-status", "pw-head-event-shape", "pw-head-state-transition"), prCase("head")},
		{"pr-watch-fires-on-a-new-review-thread-reply", ids("pw-thread-seed-status", "pw-thread-seed-empty-stdout", "pw-thread-seed-timeout-stderr", "pw-thread-status", "pw-thread-change-set", "pw-thread-count"), prCase("thread")},
		{"pr-watch-fires-when-the-check-rollup-conclusion-flips", ids("pw-checks-seed-status", "pw-checks-seed-empty-stdout", "pw-checks-seed-timeout-stderr", "pw-checks-status", "pw-checks-event"), prCase("checks")},
		{"pr-watch-one-in-flight-check-keeps-the-rollup-pending-not-successful", ids("pw-pending-seed-status", "pw-pending-seed-empty-stdout", "pw-pending-seed-timeout-stderr", "pw-pending-state"), prCase("pending")},
		{"pr-watch-fires-when-the-base-tip-advances", ids("pw-base-seed-status", "pw-base-seed-empty-stdout", "pw-base-seed-timeout-stderr", "pw-base-status", "pw-base-event", "pw-base-state-transition"), prCase("base-tip")},
		{"pr-watch-fires-when-mergeable-flips-to-conflicting", ids("pw-conflict-seed-status", "pw-conflict-seed-empty-stdout", "pw-conflict-seed-timeout-stderr", "pw-conflict-status", "pw-conflict-event", "pw-conflict-state-transition"), prCase("conflicting")},
		{"pr-watch-an-old-cursor-missing-base-sha-stays-quiet-until-the-base-moves", ids("pw-oldcursor-quiet-status", "pw-oldcursor-quiet-empty-stdout", "pw-oldcursor-base-backfilled", "pw-oldcursor-event-status", "pw-oldcursor-event"), prCase("old-cursor")},
		{"pr-watch-unknown-mergeable-is-not-an-event-and-the-cursor-keeps-the-last-known-value", ids("pw-unknown-mergeable-seed-status", "pw-unknown-mergeable-seed-empty-stdout", "pw-unknown-mergeable-seed-timeout-stderr", "pw-unknown-mergeable-status", "pw-unknown-mergeable-empty-stdout", "pw-unknown-mergeable-cursor-kept", "pw-unknown-mergeable-recover-status", "pw-unknown-mergeable-recover-empty-stdout"), prCase("unknown-mergeable")},
		{"pr-watch-fires-when-the-pr-merges", ids("pw-merged-seed-status", "pw-merged-seed-empty-stdout", "pw-merged-seed-timeout-stderr", "pw-merged-status", "pw-merged-event"), prCase("merged")},
		{"pr-watch-an-unchanged-poll-reports-nothing-and-exits-0", ids("pw-unchanged-seed-status", "pw-unchanged-seed-empty-stdout", "pw-unchanged-seed-timeout-stderr", "pw-unchanged-status", "pw-unchanged-empty-stdout"), prCase("unchanged")},
		{"pr-watch-the-cursor-prevents-re-delivery-across-restarts", ids("pw-restart-seed-status", "pw-restart-seed-empty-stdout", "pw-restart-seed-timeout-stderr", "pw-restart-event-status", "pw-restart-event-stdout", "pw-restart-repeat-status", "pw-restart-repeat-empty-stdout"), prCase("restart")},
		{"pr-watch-runs-with-crew-id-unset-and-never-touches-the-bus", ids("pw-no-crew-seed-status", "pw-no-crew-seed-empty-stdout", "pw-no-crew-seed-timeout-stderr", "pw-no-crew-status", "pw-no-crew-event", "pw-no-crew-no-bus"), prCase("no-crew")},
		{"pr-watch-works-with-no-git-repo-at-all-when-repo-is-given", ids("pw-explicit-repo-status", "pw-explicit-repo-cursor"), prCase("explicit")},
		{"pr-watch-derives-the-repo-from-the-origin-remote", ids("pw-derived-repo-status", "pw-derived-repo-cursor"), prCase("derived")},
		{"pr-watch-aborts-without-a-pr-number", ids("pw-missing-pr-status", "pw-missing-pr-usage"), prCase("missing")},
		{"pr-watch-rejects-an-unbounded-park", ids("pw-unbounded-status", "pw-unbounded-message"), prCase("unbounded")},
		{"pr-watch-rejects-an-unknown-flag", ids("pw-unknown-status", "pw-unknown-message"), prCase("unknown")},
		{"pr-watch-a-first-poll-that-cannot-read-the-pr-fails-loudly", ids("pw-gh-failure-status", "pw-gh-failure-message"), prCase("gh-failure")},
		{"pr-watch-crew-pr-watch-posts-the-event-to-the-crew-s-dispatcher", ids("pw-crew-event-seed-status", "pw-crew-event-seed-empty-stdout", "pw-crew-event-seed-timeout-stderr", "pw-crew-event-status", "pw-crew-event-stdout", "pw-crew-event-bus-row"), prCase("crew-event")},
		{"pr-watch-crew-pr-watch-posts-nothing-when-the-park-times-out", ids("pw-crew-timeout-seed-status", "pw-crew-timeout-seed-empty-stdout", "pw-crew-timeout-seed-timeout-stderr", "pw-crew-timeout-status", "pw-crew-timeout-empty-stdout", "pw-crew-timeout-no-bus-row"), prCase("crew-timeout")},
		{"pr-watch-crew-pr-watch-exits-with-the-child-s-status-and-posts-nothing", ids("pw-crew-child-status", "pw-crew-child-stderr", "pw-crew-child-no-partial-stdout", "pw-crew-child-no-bus-row"), prCase("crew-child-fail")},
		{"pr-watch-default-clock-a-1s-park-really-waits", ids("pw-default-clock-status", "pw-default-clock-timeout-stderr", "pw-default-clock-elapsed"), prCase("default-clock")},
		{"pr-watch-forged-an-event-wakes-the-watcher-before-the-interval-and-the-re-poll-decides", ids("pw-fwake-seed-status", "pw-fwake-seed-empty-stdout", "pw-fwake-seed-timeout-stderr", "pw-fwake-status", "pw-fwake-event", "pw-fwake-timing"), prCase("forged-wake")},
		{"pr-watch-forged-an-event-with-an-unchanged-fingerprint-does-not-emit", ids("pw-funch-seed-status", "pw-funch-seed-empty-stdout", "pw-funch-seed-timeout-stderr", "pw-funch-status", "pw-funch-empty-stdout", "pw-funch-park-stderr", "pw-funch-calls-min", "pw-funch-calls-max"), prCase("forged-unchanged")},
		{"pr-watch-forged-sigterm-mid-park-exits-promptly-and-leaves-no-forged-child", ids("pw-fterm-seed-status", "pw-fterm-seed-empty-stdout", "pw-fterm-seed-timeout-stderr", "pw-fterm-pid-written", "pw-fterm-exits-promptly"), prCase("forged-term")},
		{"pr-watch-forged-a-stream-that-exits-at-once-falls-back-to-sleeping-not-a-tight-loop", ids("pw-fexit-seed-status", "pw-fexit-seed-empty-stdout", "pw-fexit-seed-timeout-stderr", "pw-fexit-status", "pw-fexit-empty-stdout", "pw-fexit-calls-min", "pw-fexit-calls-max"), prCase("forged-exit")},
		{"pr-watch-forged-no-forged-child-outlives-the-watcher", ids("pw-fout-seed-status", "pw-fout-seed-empty-stdout", "pw-fout-seed-timeout-stderr", "pw-fout-status", "pw-fout-no-child"), prCase("forged-outlive")},
		{"pr-watch-no-forged-on-path-behaves-as-before", ids("pw-nofrg-seed-status", "pw-nofrg-seed-empty-stdout", "pw-nofrg-seed-timeout-stderr", "pw-nofrg-status", "pw-nofrg-event", "pw-nofrg-no-log"), prCase("no-forged")},
	}
}
