// Package remote is the ssh transport to a worker on another host: the
// `hosts` settings, the route a local dispatch row names, the `crew
// remote-run` client and the `crew remote-exec` server.
//
// This is trust-boundary code. The remote command line is always the literal
// `crew remote-exec`; every caller-supplied byte travels as one JSON request on
// ssh's stdin, and the server execs an allowlisted argv, never through a shell.
// The ssh target and the remote path come only from settings, never from a
// bus row.
//
// A request has one of three scopes: repo (a mapped clone, the default), host
// (no clone, HostArgv or HostExactArgv only) and crew (request v2, no clone,
// CrewArgv only, for a layout-2 crew visiting this host from
// DISPATCH_ORIGIN_HOST).
package remote

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/claimindex"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/gitguard"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
	"github.com/noamsto/dispatcher/crew/internal/wtgit"
)

// The settings and request patterns, shared by the client and the server.
// \A..\z rather than ^..$, so a trailing newline never passes.
var (
	HostNameRe = regexp.MustCompile(`\A[A-Za-z0-9][A-Za-z0-9._-]*\z`)
	// SSHRe can never start with '-', so the target is never read as an ssh option.
	SSHRe      = regexp.MustCompile(`\A[A-Za-z0-9_][A-Za-z0-9._@%+-]*\z`)
	RepoKeyRe  = regexp.MustCompile(`\A[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\z`)
	RepoPathRe = regexp.MustCompile(`\A/[^\x00-\x1f\x7f]*\z`)
	SessionRe  = regexp.MustCompile(`\As[0-9]+-[0-9]+\z`)
)

// EnvAllow is every env key a request may set, with the pattern its value must
// match. CREW_WORKER_ID and CREW_ROLE_ID are deliberately absent: the server
// neither sets nor clears them, so a worker's own env still holds it to the
// single-host sender tripwire.
var EnvAllow = map[string]*regexp.Regexp{
	"CREW_ID":               regexp.MustCompile(`\A[A-Za-z0-9_-]+\z`),
	"DISPATCH_TMUX_SESSION": regexp.MustCompile(`\A[A-Za-z0-9_][A-Za-z0-9_-]*\z`),
	"DISPATCH_ORIGIN_HOST":  regexp.MustCompile(`\A[A-Za-z0-9][A-Za-z0-9_-]*\z`),
	"DISPATCH_EMIT_ROW":     regexp.MustCompile(`\A1\z`),
	"DISPATCH_SESSION_ID":   SessionRe,
	"CREW_IDENTITY_AVOID":   regexp.MustCompile(`\A[A-Za-z0-9-]+(,[A-Za-z0-9-]+)*\z`),
	// Layout 1 is never forwarded: its absence means layout 1.
	"CREW_LAYOUT": regexp.MustCompile(`\A2\z`),
}

// layoutEnv is the env key that makes a request v2.
const layoutEnv = "CREW_LAYOUT"

// CrewSubcommands are the `crew` subcommands a request may run.
var CrewSubcommands = []string{"reply", "nudge", "where", "roster", "relay", "reap", "dispatch-row", "peer-sync"}

// HostArgv are the argv prefixes a host-scope request may run. Host scope
// reaches nothing beyond HostArgv and HostExactArgv, and neither is in
// CrewSubcommands, so a repo-scope request never reaches them. hostProbeArgv
// only reads, and takes nothing after it but `--repo <path>` pairs.
var HostArgv = [][]string{{"crew", "overseer", "status"}, {"crew", "overseer", "deliver"}, hostProbeArgv}

var hostProbeArgv = []string{"crew", "hosts", "--probe"}

// HostExactArgv are argvs a host-scope request may run only verbatim. The
// query lists and never writes crew state (discovery may prune the repo
// registry, as `overseer status` already does); a trailing arg could change
// what it reads, or make the far host fan out in turn.
var HostExactArgv = [][]string{{"crew", "crews", "--legacy", "--all-repos"}}

// CrewArgv are the argv prefixes a crew-scope request may run. They read one
// crew's own log and stores, so the argv must name that crew (checkCrewArgv).
var CrewArgv = [][]string{{"crew", "relay"}, {"crew", "dispatch-row"}, {"crew", "reply"}, {"crew", "nudge"}, {"crew", "where"}, {"crew", "roster"}}

// RepoArgv are the argv prefixes admitted at repo scope beyond CrewSubcommands.
// status only reads. takeover pauses the worker and opens a TUI window on this
// host, and settles no request. respond, resume and show never pass remote-run.
var RepoArgv = [][]string{{"crew", "sup", "status"}, {"crew", "sup", "takeover"}}

// scopeHost marks a request that names no clone and runs a HostArgv or
// HostExactArgv command; scopeCrew one that names no clone and runs a CrewArgv
// command for the visiting crew its env names.
const (
	scopeHost = "host"
	scopeCrew = "crew"
)

// crewEnvKeys are exactly the env keys a crew-scope request carries.
var crewEnvKeys = []string{"CREW_ID", "DISPATCH_ORIGIN_HOST"}

func hasArgvPrefix(prefixes [][]string, argv []string) bool {
	return slices.ContainsFunc(prefixes, func(p []string) bool {
		return len(argv) >= len(p) && slices.Equal(argv[:len(p)], p)
	})
}

func allowedHostArgv(argv []string) bool {
	if hasArgvPrefix([][]string{hostProbeArgv}, argv) {
		return probeReposOnly(argv[len(hostProbeArgv):])
	}
	return hasArgvPrefix(HostArgv, argv) || slices.ContainsFunc(HostExactArgv, func(p []string) bool { return slices.Equal(p, argv) })
}

func probeReposOnly(rest []string) bool {
	if len(rest)%2 != 0 {
		return false
	}
	for i := 0; i < len(rest); i += 2 {
		if rest[i] != "--repo" || !RepoPathRe.MatchString(rest[i+1]) {
			return false
		}
	}
	return true
}

// checkCrewEnv refuses crew-scope env that is not exactly crewEnvKeys, each
// matching its EnvAllow pattern.
func checkCrewEnv(env map[string]string) error {
	errKeys := errors.New("crew scope needs env CREW_ID and DISPATCH_ORIGIN_HOST")
	if len(env) != len(crewEnvKeys) {
		return errKeys
	}
	for _, k := range crewEnvKeys {
		v, ok := env[k]
		if !ok {
			return errKeys
		}
		if err := CheckEnv(k, v); err != nil {
			return err
		}
	}
	return nil
}

// checkCrewArgv refuses an argv outside CrewArgv, or one whose crew flags are
// not exactly one `--crew <crew>` or `--crew=<crew>`: without it the callee
// falls back to a WORKER_TASK.md in its cwd, a crew nobody admitted. The one
// exception is roster, which carries no --crew (see checkCrewRoster).
func checkCrewArgv(argv []string, crew string) error {
	if !hasArgvPrefix(CrewArgv, argv) {
		return fmt.Errorf("argv not allowed in crew scope: %q", argv[:min(len(argv), 2)])
	}
	if slices.Contains([]string{"reply", "nudge", "where", "roster"}, argv[1]) {
		return checkCrewVerb(argv, crew)
	}
	var values []string
	for i := 2; i < len(argv); i++ {
		switch {
		case argv[i] == "--crew":
			value := ""
			if i+1 < len(argv) {
				i++
				value = argv[i]
			}
			values = append(values, value)
		case strings.HasPrefix(argv[i], "--crew="):
			values = append(values, strings.TrimPrefix(argv[i], "--crew="))
		}
	}
	if len(values) != 1 || values[0] != crew {
		return fmt.Errorf("crew scope argv must carry exactly one --crew %s", crew)
	}
	return nil
}

var digitsRe = regexp.MustCompile(`\A[0-9]+\z`)

// MaxNudgeWait caps `crew nudge --wait`, in seconds: an uncapped wait keeps the
// remote child polling, and holding its lead's wait lock, until the lead reads.
const MaxNudgeWait = 86400

// checkCrewVerb holds reply, nudge, where and roster to one grammar: argv[2:] is
// `--crew <crew>` plus the verb's own flags, then `--` and the positionals
// (roster is the exception: no --crew, its one positional is the crew). The
// positionals are free text (a reply body) and never read as flags, so a flag
// scan over the whole argv would admit a body that spells `--crew=x`.
func checkCrewVerb(argv []string, crew string) error {
	verb := argv[1]
	args := argv[2:]
	sep := slices.Index(args, "--")
	if sep < 0 {
		return fmt.Errorf("crew scope: crew %s needs -- before its positionals", verb)
	}
	if verb == "roster" {
		return checkCrewRoster(args[:sep], args[sep+1:], crew)
	}
	var crews, waits []string
	noNudge := 0
	for i := 0; i < sep; i++ {
		switch tok := args[i]; {
		case tok == "--crew" && i+1 < sep:
			i++
			crews = append(crews, args[i])
		case strings.HasPrefix(tok, "--crew="):
			crews = append(crews, strings.TrimPrefix(tok, "--crew="))
		case tok == "--no-nudge" && verb == "reply":
			noNudge++
		case tok == "--wait" && verb == "nudge" && i+1 < sep:
			i++
			waits = append(waits, args[i])
		default:
			return fmt.Errorf("crew scope: crew %s does not take %q", verb, tok)
		}
	}
	if len(crews) != 1 || crews[0] != crew {
		return fmt.Errorf("crew scope argv must carry exactly one --crew %s", crew)
	}
	if noNudge > 1 || len(waits) > 1 {
		return fmt.Errorf("crew scope: crew %s repeats a flag", verb)
	}
	if len(waits) == 1 {
		if !digitsRe.MatchString(waits[0]) {
			return errors.New("crew scope: --wait needs a number")
		}
		// An overflowing value fails Atoi: refused as over the cap too.
		if n, err := strconv.Atoi(waits[0]); err != nil || n > MaxNudgeWait {
			return fmt.Errorf("crew scope: --wait is at most %d seconds", MaxNudgeWait)
		}
	}
	want := map[string]int{"reply": 2, "nudge": 1, "where": 1}[verb]
	pos := args[sep+1:]
	if len(pos) != want {
		return fmt.Errorf("crew scope: crew %s takes %d positional arguments after --", verb, want)
	}
	if verb == "reply" && !strings.HasPrefix(pos[0], "worker:") {
		return errors.New("crew scope: crew reply targets a worker: id")
	}
	return nil
}

// checkCrewRoster admits `crew roster --live -- <crew>`: roster's --crew
// overrides the positional, so the flags must be exactly --live (no --crew, no
// --peers); the positional must equal CREW_ID. --live keeps the far host from
// asking other hosts in turn.
func checkCrewRoster(flags, pos []string, crew string) error {
	if !slices.Equal(flags, []string{"--live"}) {
		return errors.New("crew scope: crew roster takes exactly --live before --")
	}
	if !slices.Equal(pos, []string{crew}) {
		return fmt.Errorf("crew scope: crew roster must name crew %s after --", crew)
	}
	return nil
}

const exitUsage = 2

// Host is one `hosts.<name>` settings entry.
type Host struct {
	SSH    string            `json:"ssh"`
	Repos  map[string]string `json:"repos"`
	Peer   bool              `json:"peer"`
	Chrome *bool             `json:"chrome"`
}

// Target is where a call lands: the ssh destination and the remote clone.
type Target struct {
	SSH  string
	Repo string
}

// Request is the JSON object remote-run writes to ssh's stdin and remote-exec
// reads. Field order is the wire order.
type Request struct {
	V       int               `json:"v"`
	Scope   string            `json:"scope,omitempty"` // "" for repo scope, scopeHost or scopeCrew
	Repo    string            `json:"repo"`
	Slug    string            `json:"slug"`
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env"`
	Spec    *string           `json:"spec,omitempty"`
	Stdin   *string           `json:"stdin,omitempty"`
	Migrate *Migrate          `json:"migrate,omitempty"`

	unpacked *migrateFiles // Migrate decoded and checked by admit
}

// Migrate is the bundle `dispatch migrate` moves a worker with. Each blob is
// a file gzipped then base64-encoded, "" when the file is absent.
type Migrate struct {
	Meta         json.RawMessage `json:"meta"`
	PatchGz      string          `json:"patch_gz,omitempty"`
	TranscriptGz string          `json:"transcript_gz,omitempty"`
}

// MigrateMeta is a migrate bundle's meta.json.
type MigrateMeta struct {
	V        int         `json:"v"`
	Branch   string      `json:"branch"`
	Tip      string      `json:"tip"`
	FromHost string      `json:"from_host"`
	Mode     string      `json:"mode"`
	Session  string      `json:"session,omitempty"`
	Handoff  string      `json:"handoff"`
	Lane     string      `json:"lane,omitempty"`
	Sup      *MigrateSup `json:"sup,omitempty"`
}

// MigrateSup is the sup worker identity a headless lane carries across hosts.
type MigrateSup struct {
	Engine    string `json:"engine,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	GateHash  string `json:"gate_hash,omitempty"`
}

const maxHandoff = 64 << 10

var (
	migrateKeys = []string{"meta", "patch_gz", "transcript_gz"}
	metaKeys    = []string{"v", "branch", "tip", "from_host", "mode", "session", "handoff", "lane", "sup"}
	supKeys     = []string{"engine", "session_id", "model", "effort", "gate_hash"}
	supEngineRe = regexp.MustCompile(`\A(claude|pi)\z`)
	supModelRe  = regexp.MustCompile(`\A[A-Za-z0-9][][A-Za-z0-9._/@:=,-]*\z`)
	supEffortRe = regexp.MustCompile(`\A(low|medium|high|xhigh|max|ultra)\z`)
	supGateRe   = regexp.MustCompile(`\A[0-9a-f]{64}\z`)
	tipRe       = regexp.MustCompile(`\A[0-9a-f]{40}([0-9a-f]{24})?\z`)
	uuidRe      = regexp.MustCompile(`\A[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\z`)
)

// checkKeys refuses a key of the JSON object raw outside keys, for the reason
// requestKeys gives.
func checkKeys(raw []byte, keys []string, what string) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("invalid %s: %v", what, err)
	}
	for k := range obj {
		if !slices.Contains(keys, k) {
			return fmt.Errorf("unknown %s key %q", what, k)
		}
	}
	return nil
}

// DecodeMigrateMeta strictly decodes and checks a migrate bundle's meta.json;
// a session is allowed only with a transcript to resume it from.
func DecodeMigrateMeta(raw []byte, transcript bool) (MigrateMeta, error) {
	if err := checkKeys(raw, metaKeys, "migrate meta"); err != nil {
		return MigrateMeta{}, err
	}
	var top struct {
		Sup json.RawMessage `json:"sup"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return MigrateMeta{}, fmt.Errorf("invalid migrate meta: %v", err)
	}
	if len(top.Sup) > 0 && string(top.Sup) != "null" {
		if err := checkKeys(top.Sup, supKeys, "migrate meta sup"); err != nil {
			return MigrateMeta{}, err
		}
	}
	var m MigrateMeta
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return MigrateMeta{}, fmt.Errorf("invalid migrate meta: %v", err)
	}
	switch {
	case m.V != 1:
		return MigrateMeta{}, fmt.Errorf("unsupported migrate meta version %d", m.V)
	case !refSafe(m.Branch):
		return MigrateMeta{}, fmt.Errorf("migrate meta branch %q is not a safe branch name", m.Branch)
	case !tipRe.MatchString(m.Tip):
		return MigrateMeta{}, fmt.Errorf("migrate meta tip %q is not a commit id", m.Tip)
	case !HostNameRe.MatchString(m.FromHost):
		return MigrateMeta{}, fmt.Errorf("migrate meta from_host %q is not a host name", m.FromHost)
	case m.Mode != "coop" && m.Mode != "now":
		return MigrateMeta{}, fmt.Errorf("migrate meta mode %q is not coop or now", m.Mode)
	case m.Session != "" && !uuidRe.MatchString(m.Session):
		return MigrateMeta{}, fmt.Errorf("migrate meta session %q is not a UUID", m.Session)
	case m.Session != "" && !transcript:
		return MigrateMeta{}, errors.New("migrate meta session needs a transcript")
	case len(m.Handoff) > maxHandoff:
		return MigrateMeta{}, errors.New("migrate meta handoff over 64 KiB")
	case strings.ContainsRune(m.Handoff, 0):
		return MigrateMeta{}, errors.New("migrate meta handoff contains NUL")
	case m.Lane != "" && m.Lane != "headless":
		return MigrateMeta{}, fmt.Errorf("migrate meta lane %q is not headless", m.Lane)
	case m.Sup != nil && m.Lane != "headless":
		return MigrateMeta{}, errors.New("migrate meta sup needs the headless lane")
	}
	if m.Sup != nil {
		if err := m.Sup.check(); err != nil {
			return MigrateMeta{}, err
		}
	}
	return m, nil
}

// check refuses a sup field that is set and outside its shape.
func (s MigrateSup) check() error {
	for _, f := range []struct {
		name, val, shape string
		re               *regexp.Regexp
	}{
		{"engine", s.Engine, "claude or pi", supEngineRe},
		{"session_id", s.SessionID, "a UUID", uuidRe},
		{"model", s.Model, "a model name", supModelRe},
		{"effort", s.Effort, "an effort level", supEffortRe},
		{"gate_hash", s.GateHash, "a sha256 hex digest", supGateRe},
	} {
		if f.val != "" && !f.re.MatchString(f.val) {
			return fmt.Errorf("migrate meta sup %s %q is not %s", f.name, f.val, f.shape)
		}
	}
	return nil
}

// refSafe reports whether b is a branch name git takes as is and no git
// command reads as an option or a revision expression.
func refSafe(b string) bool {
	if b == "" || strings.HasPrefix(b, "-") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") {
		return false
	}
	for _, bad := range []string{"..", "//", "@{"} {
		if strings.Contains(b, bad) {
			return false
		}
	}
	return !strings.ContainsFunc(b, func(r rune) bool {
		return r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r)
	})
}

// ConfigBin is the dispatch-config command: $DISPATCH_CONFIG_BIN, else
// `dispatch-config` on PATH.
func ConfigBin() string {
	if bin := os.Getenv("DISPATCH_CONFIG_BIN"); bin != "" {
		return bin
	}
	return "dispatch-config"
}

// Load runs dispatch-config and returns its `hosts`, re-validated with the
// same patterns dispatch-config applies. Its stderr goes to stderr. Errors
// carry no command prefix: each caller adds its own.
func Load(ctx context.Context, bin string, stderr io.Writer) (map[string]Host, error) {
	cmd := exec.CommandContext(ctx, bin)
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("could not resolve the dispatcher settings (%s: %w)", bin, err)
	}
	var settings struct {
		Hosts map[string]Host `json:"hosts"`
	}
	if err := json.Unmarshal(out, &settings); err != nil {
		return nil, fmt.Errorf("settings hosts: %v", err)
	}
	for name, h := range settings.Hosts {
		if err := validHost(name, h); err != nil {
			return nil, err
		}
	}
	return settings.Hosts, nil
}

func validHost(name string, h Host) error {
	if !HostNameRe.MatchString(name) {
		return fmt.Errorf("settings hosts: invalid host name %q", name)
	}
	if !SSHRe.MatchString(h.SSH) {
		return fmt.Errorf("settings hosts.%s.ssh: invalid ssh destination %q", name, h.SSH)
	}
	for key, path := range h.Repos {
		if !RepoKeyRe.MatchString(key) {
			return fmt.Errorf("settings hosts.%s.repos: invalid key %q (want owner/repo)", name, key)
		}
		if !RepoPathRe.MatchString(path) {
			return fmt.Errorf("settings hosts.%s.repos.%s: %q is not an absolute path without control characters", name, key, path)
		}
	}
	return nil
}

func lookupHost(hosts map[string]Host, name string) (Host, error) {
	h, ok := hosts[name]
	if !ok {
		return Host{}, fmt.Errorf("unknown host '%s' (no hosts.%s in settings)", name, name)
	}
	return h, nil
}

// Resolve finds the ssh destination for host name and its clone of slug.
// Repo keys match slug case-insensitively, as claimindex.Slug lowercases.
func Resolve(hosts map[string]Host, name, slug string) (Target, error) {
	h, err := lookupHost(hosts, name)
	if err != nil {
		return Target{}, fmt.Errorf("crew: remote-run: %w", err)
	}
	keys := make([]string, 0, len(h.Repos))
	for k := range h.Repos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.EqualFold(k, slug) {
			return Target{SSH: h.SSH, Repo: h.Repos[k]}, nil
		}
	}
	return Target{}, fmt.Errorf("crew: remote-run: host '%s' has no clone mapped for %s (settings hosts.%s.repos)", name, slug, name)
}

// SSHArgv is ssh's argv after the program name. Forwarding is forced off
// whatever ssh_config says, so no dispatcher-side credential reaches the
// remote, and the remote command is the fixed literal `crew remote-exec`.
func SSHArgv(dest string) []string {
	return []string{
		"-T",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"--", dest, "crew", "remote-exec",
	}
}

// CheckEnv refuses a key outside EnvAllow or a value failing its pattern.
func CheckEnv(key, value string) error {
	re, ok := EnvAllow[key]
	if !ok {
		return fmt.Errorf("env key %s is not allowed", key)
	}
	if !re.MatchString(value) {
		return fmt.Errorf("env %s value %q does not match %s", key, value, re)
	}
	return nil
}

// parseEnv checks KEY=VALUE pairs against EnvAllow.
func parseEnv(env []string) (map[string]string, error) {
	vars := map[string]string{}
	for _, kv := range env {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("--env %q is not KEY=VALUE", kv)
		}
		if err := CheckEnv(key, value); err != nil {
			return nil, fmt.Errorf("--%v", err)
		}
		vars[key] = value
	}
	return vars, nil
}

// BuildRequest encodes a request. env holds KEY=VALUE pairs; spec and migrate
// are nil when there is none.
func BuildRequest(repo, slug string, argv, env []string, spec *string, migrate *Migrate) ([]byte, error) {
	req, err := repoRequest(repo, slug, argv, env, spec, migrate)
	if err != nil {
		return nil, err
	}
	return json.Marshal(req)
}

// repoRequest is a repo-scope request: v2 only when it carries CREW_LAYOUT, so
// every other request stays readable by a v1-only remote.
func repoRequest(repo, slug string, argv, env []string, spec *string, migrate *Migrate) (Request, error) {
	if len(argv) == 0 {
		return Request{}, errors.New("crew: remote-run: no command given after --")
	}
	vars, err := parseEnv(env)
	if err != nil {
		return Request{}, fmt.Errorf("crew: remote-run: %v", err)
	}
	v := 1
	if _, ok := vars[layoutEnv]; ok {
		v = 2
	}
	return Request{V: v, Repo: repo, Slug: slug, Argv: argv, Env: vars, Spec: spec, Migrate: migrate}, nil
}

// BuildCrewRequest encodes a crew-scope request: env must be exactly CREW_ID
// and DISPATCH_ORIGIN_HOST, and argv must pass checkCrewArgv.
func BuildCrewRequest(argv, env []string) ([]byte, error) {
	req, err := crewScopeRequest(argv, env)
	if err != nil {
		return nil, err
	}
	return json.Marshal(req)
}

func crewScopeRequest(argv, env []string) (Request, error) {
	vars, err := parseEnv(env)
	if err != nil {
		return Request{}, err
	}
	if err := checkCrewEnv(vars); err != nil {
		return Request{}, err
	}
	if err := checkCrewArgv(argv, vars["CREW_ID"]); err != nil {
		return Request{}, err
	}
	return Request{V: 2, Scope: scopeCrew, Argv: argv, Env: vars}, nil
}

// BuildHostRequest encodes a host-scope request for argv, which must match
// HostArgv or HostExactArgv.
func BuildHostRequest(argv []string) ([]byte, error) {
	if !allowedHostArgv(argv) {
		return nil, fmt.Errorf("argv not allowed in host scope: %q", argv[:min(len(argv), 3)])
	}
	return json.Marshal(Request{V: 1, Scope: scopeHost, Argv: argv, Env: map[string]string{}})
}

// dispatchRow is the part of a bus row the route reads.
func dispatchRow(e bus.Event, crew string) (map[string]any, bool) {
	if e.Kind != bus.KindDispatch || e.CrewID != crew {
		return nil, false
	}
	doc, ok := e.Doc.(map[string]any)
	return doc, ok
}

func isRemote(doc map[string]any) (string, bool) {
	host, _ := doc["host"].(string)
	return host, doc["remote"] == true
}

// Route is the host a branch's calls go to: the host of its newest dispatch row
// in crew, when that row is remote:true, else "" (a local worker).
func Route(rows []bus.Event, branch, crew string) string {
	for i := len(rows) - 1; i >= 0; i-- {
		doc, ok := dispatchRow(rows[i], crew)
		if !ok || rows[i].Branch != branch {
			continue
		}
		if host, remote := isRemote(doc); remote {
			return host
		}
		return ""
	}
	return ""
}

// BranchLayout is the layout of a branch's worker: 2 when the newest dispatch
// row of branch in crew carries crew_layout as the JSON number 2, else 1.
func BranchLayout(rows []bus.Event, branch, crew string) int {
	for i := len(rows) - 1; i >= 0; i-- {
		doc, ok := dispatchRow(rows[i], crew)
		if !ok || rows[i].Branch != branch {
			continue
		}
		if doc["crew_layout"] == json.Number("2") {
			return 2
		}
		return 1
	}
	return 1
}

// WindowBound reports whether a tmux window is the one branch's work runs in
// per the newest dispatch, resume or window row for it in crew. Window options
// are set by whoever holds the tmux server, a worker included, so a state-only
// caller (no checkout to compare against) trusts a window only when the
// dispatcher's own row backs it: by the window id that row recorded.
//
// A row with a window_id key at all (even null or empty: a dispatch row whose
// window is not yet open, a window the tmux server reported no id for) binds
// nothing but that id. Only a row with no such key, written by an older binary,
// falls back to its repo plus /crew matching windowDir; a dir is readable by the
// worker, so that binding is caught only while the real window lives (callers
// refuse two windows for one branch).
//
// An id is unique within one tmux server's lifetime, not across restarts: after
// one, a window can be handed the id a row recorded before it. So server is the
// identity (pid:start_time) of the live tmux server the window came from: a row
// that recorded a tmux_server other than server binds nothing, even when the id
// is equal. A row without tmux_server (an older writer wrote it) keeps the
// id-only binding; a row without a window_id key keeps the dir binding, which no
// server identity says anything about.
func WindowBound(rows []bus.Event, branch, crew, windowID, windowDir, server string) bool {
	for i := len(rows) - 1; i >= 0; i-- {
		e := rows[i]
		if e.CrewID != crew || e.Branch != branch {
			continue
		}
		if e.Kind != bus.KindDispatch && e.Kind != bus.KindResume && e.Kind != bus.KindWindow {
			continue
		}
		doc, _ := e.Doc.(map[string]any)
		if v, ok := doc["window_id"]; ok {
			id, _ := v.(string)
			if id == "" || windowID != id {
				return false
			}
			srv, _ := doc["tmux_server"].(string)
			return srv == "" || srv == server
		}
		repo, _ := doc["repo"].(string)
		return repo != "" && sameDir(repo+"/crew", windowDir)
	}
	return false
}

// BoundRows is the crew log a state-only caller binds windows against. A missing
// log binds nothing; a log it cannot read whole is an error, since the rows
// before a torn line could name a window the rows after it have moved.
func BoundRows(log string) ([]bus.Event, error) {
	events, err := bus.ReadEventsTolerant(log)
	if err != nil && !errors.Is(err, bus.ErrNoLog) {
		return nil, err
	}
	return events, nil
}

// sameDir compares two paths as the same directory: equal once cleaned, else
// equal once symlinks are resolved (a stamp is not always the realpath a row holds).
func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// RouteAny is Route for a caller with no crew: the host and crew of the one
// crew whose newest dispatch row for branch is remote:true. When several crews
// dispatched the branch and one of them is remote, the target could be either
// crew's worker, so it is refused rather than guessed.
func RouteAny(rows []bus.Event, branch string) (host, crew string, err error) {
	newest := map[string]map[string]any{}
	for _, e := range rows {
		if e.CrewID == "" || e.Branch != branch {
			continue
		}
		if doc, ok := dispatchRow(e, e.CrewID); ok {
			newest[e.CrewID] = doc
		}
	}
	for c, doc := range newest {
		if h, remote := isRemote(doc); remote && h != "" {
			host, crew = h, c
		}
	}
	if host == "" {
		return "", "", nil
	}
	if len(newest) > 1 {
		crews := slices.Sorted(maps.Keys(newest))
		return "", "", fmt.Errorf("%s is dispatched in crews %s, one of them on a remote host — pass --crew <id>", branch, strings.Join(crews, ", "))
	}
	return host, crew, nil
}

// Call is one remote-run invocation. SpecFile and MigrateDir are "" for none;
// a relative path is read from Cwd. CrewScope sends a crew-scope request,
// which needs no checkout at Cwd.
type Call struct {
	Host       string
	Cwd        string
	Env        []string
	SpecFile   string
	MigrateDir string
	CrewScope  bool
	Argv       []string
}

// maxStderrTail is how much of ssh's stderr Run keeps to spot an old remote.
const maxStderrTail = 4 << 10

// oldRemoteRefusal is how a remote-exec that speaks v1 only refuses a v2 request.
const oldRemoteRefusal = "crew: remote-exec: unsupported request version 2"

// tailBuffer keeps the last maxStderrTail bytes written to it.
type tailBuffer struct{ buf []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - maxStderrTail; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string { return string(b.buf) }

// Run is `crew remote-run`: it sends c to its host over ssh and returns ssh's
// status, or 2 for a refusal before any ssh.
func Run(ctx context.Context, c Call, stdout, stderr io.Writer) int {
	target, req, err := prepare(ctx, c, stderr)
	if err == nil {
		var data []byte
		if data, err = json.Marshal(req); err == nil {
			return runRequest(ctx, c.Host, target.SSH, req.V, data, stdout, stderr)
		}
	}
	if !errors.Is(err, gitguard.ErrRefused) {
		_, _ = fmt.Fprintln(stderr, err)
	}
	return exitUsage
}

// runRequest sends data over ssh. For a v2 request it also watches ssh's
// stderr, passed through unchanged, for a remote too old to read it.
func runRequest(ctx context.Context, host, dest string, v int, data []byte, stdout, stderr io.Writer) int {
	const prefix = "crew: remote-run: "
	if v == 1 {
		return viaSSH(ctx, host, dest, data, stdout, stderr, prefix)
	}
	var tail tailBuffer
	rc := viaSSH(ctx, host, dest, data, stdout, io.MultiWriter(stderr, &tail), prefix)
	if rc == exitUsage && strings.Contains(tail.String(), oldRemoteRefusal) {
		_, _ = fmt.Fprintf(stderr, "%shost '%s' runs a crew remote-exec that speaks request v1 only, which predates layout 2 — upgrade crew on %s, or dispatch from a layout-1 crew\n", prefix, host, host)
	}
	return rc
}

// RunHost sends a host-scope request for argv to host over ssh and returns
// ssh's status, or 2 for a refusal before any ssh. Its own messages carry no
// command prefix, so a caller can print them as its own.
func RunHost(ctx context.Context, host string, argv []string, stdout, stderr io.Writer) int {
	hosts, err := Load(ctx, ConfigBin(), stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitUsage
	}
	h, err := lookupHost(hosts, host)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitUsage
	}
	req, err := BuildHostRequest(argv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitUsage
	}
	return viaSSH(ctx, host, h.SSH, req, stdout, stderr, "")
}

// viaSSH runs `crew remote-exec` at dest with req on its stdin; prefix leads
// each message it writes itself.
func viaSSH(ctx context.Context, host, dest string, req []byte, stdout, stderr io.Writer, prefix string) int {
	cmd := exec.CommandContext(ctx, "ssh", SSHArgv(dest)...)
	cmd.Stdin = bytes.NewReader(req)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	rc := reportStatus(cmd.Run(), stderr, prefix+"ssh")
	if rc == 255 {
		_, _ = fmt.Fprintf(stderr, "%sssh to host '%s' (%s) failed (exit 255)\n", prefix, host, dest)
	}
	return rc
}

// paneBranch is the @crew_branch of a tmux pane; a test seam.
var paneBranch = func(ctx context.Context, pane string) string {
	return tmux.Output(ctx, tmux.Exec{}, "display-message", "-p", "-t", pane, "#{@crew_branch}")
}

// chromeFromWorker reports a dispatch --chrome call made from a worker or role
// pane. A tripwire on the sanctioned path, not authentication (the env can be
// unset): it mirrors dispatch's local refusal, which the remote cannot repeat
// because it cannot see the caller's env. The scan stops at the first `--` so a
// title is never read as a flag; a `--` that is itself a flag value is not handled.
func chromeFromWorker(ctx context.Context, argv []string) bool {
	if len(argv) == 0 || argv[0] != "dispatch" {
		return false
	}
	end := slices.Index(argv, "--")
	if end < 0 {
		end = len(argv)
	}
	if !slices.Contains(argv[:end], "--chrome") {
		return false
	}
	if os.Getenv("CREW_WORKER_ID") != "" || os.Getenv("CREW_ROLE_ID") != "" {
		return true
	}
	pane := os.Getenv("TMUX_PANE")
	return pane != "" && paneBranch(ctx, pane) != ""
}

func prepare(ctx context.Context, c Call, stderr io.Writer) (Target, Request, error) {
	if chromeFromWorker(ctx, c.Argv) {
		return Target{}, Request{}, errors.New("crew: remote-run: --chrome is dispatcher-only — a worker or role pane cannot grant a session the owner's browser")
	}
	hosts, err := Load(ctx, ConfigBin(), stderr)
	if err != nil {
		return Target{}, Request{}, fmt.Errorf("crew: remote-run: %w", err)
	}
	h, err := lookupHost(hosts, c.Host)
	if err != nil {
		return Target{}, Request{}, fmt.Errorf("crew: remote-run: %w", err)
	}
	if c.CrewScope {
		req, err := prepareCrew(c)
		return Target{SSH: h.SSH}, req, err
	}
	paths, err := bus.Locate(ctx, c.Cwd)
	if err != nil {
		return Target{}, Request{}, fmt.Errorf("crew: remote-run: %s is not inside a git checkout", c.Cwd)
	}
	// A worker worktree's planted .git would pick the slug, and so the clone the
	// call lands in (#633).
	if _, err := wtgit.TrustedCwd(paths.Common, c.Cwd, stderr); err != nil {
		if errors.Is(err, gitguard.ErrRefused) {
			return Target{}, Request{}, err
		}
		return Target{}, Request{}, fmt.Errorf("crew: remote-run: %v", err)
	}
	slug, err := originSlug(ctx, paths.Common)
	if err != nil {
		return Target{}, Request{}, err
	}
	target, err := Resolve(hosts, c.Host, slug)
	if err != nil {
		return Target{}, Request{}, err
	}
	var spec *string
	if c.SpecFile != "" {
		data, err := os.ReadFile(fromCwd(c.Cwd, c.SpecFile))
		if err != nil {
			return Target{}, Request{}, fmt.Errorf("crew: remote-run: --spec-file: %v", err)
		}
		text := string(data)
		spec = &text
	}
	var migrate *Migrate
	if c.MigrateDir != "" {
		if migrate, err = readMigrateDir(fromCwd(c.Cwd, c.MigrateDir)); err != nil {
			return Target{}, Request{}, fmt.Errorf("crew: remote-run: --migrate-dir: %v", err)
		}
	}
	req, err := repoRequest(target.Repo, slug, c.Argv, c.Env, spec, migrate)
	return target, req, err
}

// prepareCrew builds c's crew-scope request; a crew scope carries no spec or
// migrate bundle.
func prepareCrew(c Call) (Request, error) {
	switch {
	case c.SpecFile != "":
		return Request{}, errors.New("crew: remote-run: --spec-file is not allowed with --crew-scope")
	case c.MigrateDir != "":
		return Request{}, errors.New("crew: remote-run: --migrate-dir is not allowed with --crew-scope")
	}
	req, err := crewScopeRequest(c.Argv, c.Env)
	if err != nil {
		return Request{}, fmt.Errorf("crew: remote-run: %v", err)
	}
	return req, nil
}

func fromCwd(cwd, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(cwd, path)
}

// readMigrateDir packs a migrate bundle dir: meta.json, checked as the remote
// will check it, and the optional patch and transcript.jsonl.
func readMigrateDir(dir string) (*Migrate, error) {
	raw, err := readRegular(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil, err
	}
	patch, err := gzipFile(filepath.Join(dir, "patch"))
	if err != nil {
		return nil, err
	}
	transcript, err := gzipFile(filepath.Join(dir, "transcript.jsonl"))
	if err != nil {
		return nil, err
	}
	meta, err := DecodeMigrateMeta(raw, transcript != "")
	if err != nil {
		return nil, err
	}
	m := &Migrate{PatchGz: patch, TranscriptGz: transcript}
	if m.Meta, err = json.Marshal(meta); err != nil {
		return nil, err
	}
	return m, nil
}

// readRegular is the content of path, which must be a regular file: a
// symlink is not followed, so a bundle never carries what one points at.
func readRegular(path string) ([]byte, error) {
	notRegular := fmt.Errorf("%s is not a regular file", path)
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, notRegular
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err = f.Stat(); err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, notRegular
	}
	return io.ReadAll(f)
}

// gzipFile is path's content gzipped then base64-encoded, "" when it does
// not exist.
func gzipFile(path string) (string, error) {
	data, err := readRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// CloneSlug is the owner/repo of the checkout whose common dir is common,
// derived the way the claims index derives it; "" when its origin has none.
func CloneSlug(ctx context.Context, common string) string {
	return claimindex.Slug(originURL(ctx, common))
}

func originSlug(ctx context.Context, common string) (string, error) {
	slug := CloneSlug(ctx, common)
	if slug == "" {
		return "", fmt.Errorf("crew: remote-run: no owner/repo in this checkout's origin (%q)", originURL(ctx, common))
	}
	return slug, nil
}

// originURL is the configured remote.origin.url, "" when unset.
func originURL(ctx context.Context, common string) string {
	url, err := git.Origin(ctx, git.Exec{}, common)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(url)
}

// reportStatus maps a finished command to a shell-style status: its exit code,
// or 128+n when signal n killed it. A command that could not start is
// reported on stderr as 127 (not found) or 126.
func reportStatus(err error, stderr io.Writer, what string) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", what, err)
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return 127
	}
	return 126
}
