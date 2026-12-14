package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/fleet"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

var update = flag.Bool("update", false, "rewrite testdata golden files")

func ptr[T any](v T) *T { return &v }

func goldenMap() Map {
	return Map{
		SchemaVersion:  1,
		RefreshedAt:    "2026-12-06T10:00:00Z",
		RefreshedEpoch: 1796551200,
		Home:           "desk",
		Hosts: []Host{
			{
				Name:          "desk",
				Home:          true,
				Reachable:     true,
				LastSeenAt:    ptr("2026-12-06T10:00:00Z"),
				LastSeenEpoch: ptr(int64(1796551200)),
				Engines:       []Engine{},
				LocalModels:   []fleet.LocalModel{},
				Repos:         []HostRepo{},
				Workers:       []Worker{},
			},
			{
				Name:          "mbp",
				Reachable:     true,
				LastSeenAt:    ptr("2026-12-06T10:00:00Z"),
				LastSeenEpoch: ptr(int64(1796551200)),
				SelfName:      ptr("mbp-m4-pro"),
				Cores:         ptr(12),
				Load1:         ptr(1.5),
				MemFreeMB:     ptr(int64(8192)),
				MemTotalMB:    ptr(int64(16384)),
				Engines: []Engine{
					{Name: "claude", InBudget: ptr(true), Budget: []string{"claude: 7d 12% used"}},
					{Name: "pi", InBudget: nil, Budget: []string{}},
				},
				LocalModels: []fleet.LocalModel{{ID: "qwen", MaxConcurrent: 2, InUse: 1}},
				Repos:       []HostRepo{{Repo: "owner/repo", Path: "/src/repo", Exists: true}},
				Chrome:      ptr(true),
				Workers:     []Worker{{Repo: "owner/repo", Branch: "feat/x", Name: "w1", Tier: "standard"}},
			},
			{
				Name:          "air",
				Reachable:     true,
				LastSeenAt:    ptr("2026-12-06T10:00:00Z"),
				LastSeenEpoch: ptr(int64(1796551200)),
				Error:         ptr("probe exited 1"),
				Engines:       []Engine{},
				LocalModels:   []fleet.LocalModel{},
				Repos:         []HostRepo{},
				Workers:       []Worker{},
			},
			{
				Name:        "nas",
				Error:       ptr("ssh: connect to host nas port 22: Connection refused"),
				Engines:     []Engine{},
				LocalModels: []fleet.LocalModel{},
				Repos:       []HostRepo{},
				Workers:     []Worker{},
			},
		},
	}
}

func TestCacheSchemaGolden(t *testing.T) {
	getenv := func(k string) string {
		if k == "XDG_DATA_HOME" {
			return t.TempDir()
		}
		return ""
	}
	path := Path(getenv)
	want := goldenMap()
	if err := Write(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "host-map.golden.json")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exp, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(exp) {
		t.Errorf("cache differs from golden\n got: %s\nwant: %s", got, exp)
	}
	back, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, want) {
		t.Errorf("round trip differs\n got: %+v\nwant: %+v", back, want)
	}
}

type refreshStub struct {
	hosts     map[string]remote.Host
	transport func(ctx context.Context, h remote.Host, argv []string, stdout, stderr io.Writer) (int, error)
	local     func(ctx context.Context, repos []string) ProbeDoc
	now       time.Time
	timeout   time.Duration
}

func (s refreshStub) options() RefreshOptions {
	o := RefreshOptions{
		Self:      func() (string, error) { return "desk", nil },
		Hosts:     func(context.Context) (map[string]remote.Host, error) { return s.hosts, nil },
		Transport: s.transport,
		LocalProbe: func(ctx context.Context, repos []string) ProbeDoc {
			if s.local != nil {
				return s.local(ctx, repos)
			}
			return emptyProbe()
		},
		Timeout: s.timeout,
		Now:     func() time.Time { return s.now },
	}
	if o.Timeout == 0 {
		o.Timeout = 200 * time.Millisecond
	}
	if s.now.IsZero() {
		o.Now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	}
	return o
}

func emptyProbe() ProbeDoc {
	return ProbeDoc{Engines: []Engine{}, LocalModels: []fleet.LocalModel{}, Repos: []ProbeRepo{}, Workers: []Worker{}}
}

func probeJSON(t *testing.T, d ProbeDoc) string {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writes(stdout, stderr string, rc int) func(context.Context, remote.Host, []string, io.Writer, io.Writer) (int, error) {
	return func(_ context.Context, _ remote.Host, _ []string, o, e io.Writer) (int, error) {
		_, _ = io.WriteString(o, stdout)
		_, _ = io.WriteString(e, stderr)
		return rc, nil
	}
}

func rowNamed(t *testing.T, m Map, name string) Host {
	t.Helper()
	for _, h := range m.Hosts {
		if h.Name == name {
			return h
		}
	}
	t.Fatalf("no row %q in %+v", name, m.Hosts)
	return Host{}
}

func oneHost(name string) map[string]remote.Host {
	return map[string]remote.Host{name: {SSH: name}}
}

func TestRefreshUnreachableRow(t *testing.T) {
	stderr := "ssh: connect to host mbp port 22: Connection refused\x1b[0m\n\n"
	s := refreshStub{hosts: oneHost("mbp"), transport: writes("", stderr, 255)}
	m, err := Refresh(t.Context(), s.options(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := rowNamed(t, m, "mbp")
	if r.Reachable || r.Error == nil || *r.Error != "ssh: connect to host mbp port 22: Connection refused" {
		t.Errorf("row = %+v err=%v", r, r.Error)
	}
	if r.Cores != nil || r.Load1 != nil || r.SelfName != nil || r.Engines == nil || r.Repos == nil || r.Workers == nil || r.LocalModels == nil {
		t.Errorf("probe fields not null/empty: %+v", r)
	}
	if r.LastSeenAt != nil || r.LastSeenEpoch != nil {
		t.Errorf("never seen but last_seen set: %+v", r)
	}
}

func TestRefreshTransportIgnoresDeadline(t *testing.T) {
	s := refreshStub{hosts: oneHost("mbp"), timeout: 100 * time.Millisecond,
		transport: func(context.Context, remote.Host, []string, io.Writer, io.Writer) (int, error) {
			time.Sleep(2 * time.Second)
			return 0, nil
		}}
	start := time.Now()
	m, err := Refresh(t.Context(), s.options(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 600*time.Millisecond {
		t.Errorf("took %v", d)
	}
	r := rowNamed(t, m, "mbp")
	if r.Reachable || r.Error == nil || !strings.Contains(*r.Error, "no answer within") {
		t.Errorf("row = %+v err=%v", r, r.Error)
	}
}

func TestRefreshProbeRefused(t *testing.T) {
	s := refreshStub{hosts: oneHost("mbp"), transport: writes("", "crew: argv not allowed\n", 2)}
	m, _ := Refresh(t.Context(), s.options(), nil)
	r := rowNamed(t, m, "mbp")
	if !r.Reachable || r.Error == nil || *r.Error != "crew: argv not allowed" {
		t.Errorf("row = %+v err=%v", r, r.Error)
	}
}

func TestRefreshReposNeedProbe(t *testing.T) {
	settings := map[string]remote.Host{"mbp": {SSH: "mbp", Repos: map[string]string{"o/r": "/src/r"}}}
	unreachable := refreshStub{hosts: settings, transport: writes("", "ssh: no route\n", 255)}
	m, _ := Refresh(t.Context(), unreachable.options(), nil)
	if r := rowNamed(t, m, "mbp"); len(r.Repos) != 0 {
		t.Errorf("unreachable row claims repos: %+v", r.Repos)
	}
	refused := refreshStub{hosts: settings, transport: writes("", "crew: argv not allowed\n", 2)}
	m, _ = Refresh(t.Context(), refused.options(), nil)
	if r := rowNamed(t, m, "mbp"); len(r.Repos) != 0 {
		t.Errorf("probe-refused row claims repos: %+v", r.Repos)
	}
	d := emptyProbe()
	d.Repos = []ProbeRepo{{Path: "/src/r", Exists: true}}
	ok := refreshStub{hosts: settings, transport: writes(probeJSON(t, d), "", 0)}
	m, _ = Refresh(t.Context(), ok.options(), nil)
	want := []HostRepo{{Repo: "o/r", Path: "/src/r", Exists: true}}
	if r := rowNamed(t, m, "mbp"); !reflect.DeepEqual(r.Repos, want) {
		t.Errorf("repos = %+v, want %+v", r.Repos, want)
	}
}

func TestRefreshProbeExitWithoutStderr(t *testing.T) {
	s := refreshStub{hosts: oneHost("mbp"), transport: writes("", "", 3)}
	m, _ := Refresh(t.Context(), s.options(), nil)
	if r := rowNamed(t, m, "mbp"); !r.Reachable || r.Error == nil || *r.Error != "probe exited 3" {
		t.Errorf("row = %+v err=%v", r, r.Error)
	}
}

func TestRefreshGarbledProbe(t *testing.T) {
	s := refreshStub{hosts: oneHost("mbp"), transport: writes("not json", "", 0)}
	m, _ := Refresh(t.Context(), s.options(), nil)
	r := rowNamed(t, m, "mbp")
	if !r.Reachable || r.Error == nil || *r.Error != "probe answered no host doc" {
		t.Errorf("row = %+v err=%v", r, r.Error)
	}
}

func TestRefreshBounded(t *testing.T) {
	block := func(ctx context.Context, _ remote.Host, _ []string, _, _ io.Writer) (int, error) {
		<-ctx.Done()
		return 255, nil
	}
	s := refreshStub{hosts: map[string]remote.Host{"a": {}, "b": {}, "c": {}}, transport: block}
	start := time.Now()
	m, err := Refresh(t.Context(), s.options(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 600*time.Millisecond {
		t.Errorf("took %v", d)
	}
	for _, n := range []string{"a", "b", "c"} {
		r := rowNamed(t, m, n)
		if r.Reachable || r.Error == nil || !strings.Contains(*r.Error, "no answer within") {
			t.Errorf("%s = %+v err=%v", n, r, r.Error)
		}
	}
}

func TestRefreshKeysBySettingsKey(t *testing.T) {
	d := emptyProbe()
	d.SelfName = ptr("mbp-m4-pro")
	d.Cores = ptr(10)
	s := refreshStub{hosts: oneHost("mbp"), transport: writes(probeJSON(t, d), "", 0)}
	m, _ := Refresh(t.Context(), s.options(), nil)
	r := rowNamed(t, m, "mbp")
	if !r.Reachable || r.Error != nil || r.SelfName == nil || *r.SelfName != "mbp-m4-pro" || r.Cores == nil || *r.Cores != 10 {
		t.Errorf("row = %+v", r)
	}
	if r.LastSeenAt == nil || *r.LastSeenAt != "2026-12-06T12:00:00Z" || r.LastSeenEpoch == nil {
		t.Errorf("last seen = %v %v", r.LastSeenAt, r.LastSeenEpoch)
	}
}

func TestRefreshHomeMerge(t *testing.T) {
	var sent []string
	var localRepos []string
	s := refreshStub{
		hosts: map[string]remote.Host{
			"desk": {SSH: "desk", Repos: map[string]string{"o/r": "/src/r"}, Chrome: ptr(true)},
			"mbp":  {SSH: "mbp"},
		},
		transport: func(_ context.Context, h remote.Host, _ []string, o, _ io.Writer) (int, error) {
			sent = append(sent, h.SSH)
			_, _ = io.WriteString(o, probeJSON(t, emptyProbe()))
			return 0, nil
		},
		local: func(_ context.Context, repos []string) ProbeDoc {
			localRepos = repos
			d := emptyProbe()
			d.Repos = []ProbeRepo{{Path: "/src/r", Exists: true}}
			return d
		},
	}
	m, err := Refresh(t.Context(), s.options(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sent, []string{"mbp"}) {
		t.Errorf("transport hosts = %v", sent)
	}
	if !reflect.DeepEqual(localRepos, []string{"/src/r"}) {
		t.Errorf("local repos = %v", localRepos)
	}
	if m.Home != "desk" || m.Hosts[0].Name != "desk" || !m.Hosts[0].Home || !m.Hosts[0].Reachable {
		t.Errorf("home row = %+v", m.Hosts[0])
	}
	if h := m.Hosts[0]; h.Chrome == nil || !*h.Chrome || !reflect.DeepEqual(h.Repos, []HostRepo{{Repo: "o/r", Path: "/src/r", Exists: true}}) {
		t.Errorf("home merge = %+v", h)
	}
	if len(m.Hosts) != 2 || m.Hosts[1].Name != "mbp" {
		t.Errorf("rows = %+v", m.Hosts)
	}
}

func TestRefreshArgv(t *testing.T) {
	var argv []string
	d := emptyProbe()
	d.Repos = []ProbeRepo{{Path: "/p1", Exists: true}, {Path: "/p2", Exists: false}}
	s := refreshStub{
		hosts: map[string]remote.Host{"mbp": {Repos: map[string]string{"z/two": "/p2", "a/one": "/p1"}}},
		transport: func(_ context.Context, _ remote.Host, a []string, o, _ io.Writer) (int, error) {
			argv = a
			_, _ = io.WriteString(o, probeJSON(t, d))
			return 0, nil
		},
	}
	m, _ := Refresh(t.Context(), s.options(), nil)
	want := []string{"crew", "hosts", "--probe", "--repo", "/p1", "--repo", "/p2"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %v", argv)
	}
	wantRepos := []HostRepo{{Repo: "a/one", Path: "/p1", Exists: true}, {Repo: "z/two", Path: "/p2", Exists: false}}
	if got := rowNamed(t, m, "mbp").Repos; !reflect.DeepEqual(got, wantRepos) {
		t.Errorf("repos = %+v", got)
	}
}

func TestRefreshLastSeenCarry(t *testing.T) {
	t0 := "2026-12-05T08:00:00Z"
	prev := &Map{Hosts: []Host{{Name: "mbp", Reachable: true, LastSeenAt: ptr(t0), LastSeenEpoch: ptr(int64(42))}}}
	s := refreshStub{hosts: map[string]remote.Host{"mbp": {}, "nas": {}}, transport: writes("", "boom\n", 255)}
	m, _ := Refresh(t.Context(), s.options(), prev)
	r := rowNamed(t, m, "mbp")
	if r.LastSeenAt == nil || *r.LastSeenAt != t0 || r.LastSeenEpoch == nil || *r.LastSeenEpoch != 42 {
		t.Errorf("mbp = %+v", r)
	}
	if n := rowNamed(t, m, "nas"); n.LastSeenAt != nil || n.LastSeenEpoch != nil {
		t.Errorf("nas = %+v", n)
	}
}

func TestRefreshSelfError(t *testing.T) {
	o := refreshStub{}.options()
	o.Self = func() (string, error) { return "", errors.New("no name") }
	if _, err := Refresh(t.Context(), o, nil); err == nil {
		t.Error("want error")
	}
}

func TestSanitize(t *testing.T) {
	got := sanitize("a\x1b[31;1mred\x1b[0m\tb\x00\n  c " + strings.Repeat("x", 300))
	if strings.ContainsAny(got, "\x1b\x00\t\n") || !strings.HasPrefix(got, "ared b c ") || len([]rune(got)) != 200 {
		t.Errorf("sanitize = %q", got)
	}
}

type runFix struct {
	t         *testing.T
	data      string
	state     string
	transport func(context.Context, remote.Host, []string, io.Writer, io.Writer) (int, error)
	hosts     map[string]remote.Host
	hostsErr  error
	local     func(ctx context.Context, repos []string) ProbeDoc
}

func newRunFix(t *testing.T) *runFix {
	return &runFix{t: t, data: t.TempDir(), state: t.TempDir(), hosts: oneHost("mbp"),
		transport: func(_ context.Context, _ remote.Host, _ []string, o, _ io.Writer) (int, error) {
			_, _ = io.WriteString(o, probeJSON(t, emptyProbe()))
			return 0, nil
		}}
}

func (f *runFix) options() Options {
	r := refreshStub{hosts: f.hosts, local: f.local, transport: func(ctx context.Context, h remote.Host, a []string, o, e io.Writer) (int, error) {
		return f.transport(ctx, h, a, o, e)
	}}.options()
	r.Hosts = func(context.Context) (map[string]remote.Host, error) { return f.hosts, f.hostsErr }
	return Options{
		Getenv: func(k string) string {
			switch k {
			case "XDG_DATA_HOME":
				return f.data
			case "XDG_STATE_HOME":
				return f.state
			}
			return ""
		},
		Refresh: r,
		Probe:   ProbeOptions{Cmd: stubCmd(nil), Budget: time.Second},
	}
}

func (f *runFix) run(req Request) (int, string, string) {
	f.t.Helper()
	var out, errb bytes.Buffer
	rc := Run(f.t.Context(), req, &out, &errb, f.options())
	return rc, out.String(), errb.String()
}

func (f *runFix) crew(id, launch string) string {
	f.t.Helper()
	return crewWithLaunch(f.t, filepath.Join(f.state, "crew"), id, launch, false)
}

func rowCount(t *testing.T, dir string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

func TestRunProbeExclusive(t *testing.T) {
	for _, req := range []Request{
		{Probe: true, Refresh: true}, {Probe: true, JSON: true}, {Probe: true, Quiet: true},
		{Repos: []string{"/a"}},
	} {
		rc, out, errs := newRunFix(t).run(req)
		if rc != 2 || out != "" || errs == "" {
			t.Errorf("%+v: rc=%d out=%q err=%q", req, rc, out, errs)
		}
	}
}

func TestRunProbePrintsDoc(t *testing.T) {
	rc, out, _ := newRunFix(t).run(Request{Probe: true, Repos: []string{"/nonexistent-probe-dir"}})
	var d ProbeDoc
	if rc != 0 || json.Unmarshal([]byte(out), &d) != nil || len(d.Repos) != 1 || d.Repos[0].Exists {
		t.Errorf("rc=%d out=%q", rc, out)
	}
}

func TestRunReadMissingRefreshes(t *testing.T) {
	f := newRunFix(t)
	rc, out, errs := f.run(Request{})
	if rc != 0 {
		t.Fatalf("rc=%d err=%q", rc, errs)
	}
	if _, err := os.Stat(Path(f.options().Getenv)); err != nil {
		t.Errorf("cache not written: %v", err)
	}
	if !strings.Contains(out, "mbp") || !strings.Contains(out, "HOST") {
		t.Errorf("out = %q", out)
	}
}

func TestRunReadCachePrints(t *testing.T) {
	f := newRunFix(t)
	if err := Write(Path(f.options().Getenv), goldenMap()); err != nil {
		t.Fatal(err)
	}
	f.transport = func(context.Context, remote.Host, []string, io.Writer, io.Writer) (int, error) {
		t.Error("plain read with a cache must not probe")
		return 0, nil
	}
	rc, out, _ := f.run(Request{})
	if rc != 0 || !strings.Contains(out, "desk") || !strings.Contains(out, "nas") || !strings.Contains(out, "local: qwen 1/2 in use") {
		t.Errorf("rc=%d out=%q", rc, out)
	}
}

func TestRunJSONIsCache(t *testing.T) {
	f := newRunFix(t)
	rc, out, _ := f.run(Request{Refresh: true, JSON: true})
	data, err := os.ReadFile(Path(f.options().Getenv))
	if err != nil || rc != 0 || out != string(data) {
		t.Errorf("rc=%d err=%v out=%q file=%q", rc, err, out, data)
	}
}

func TestRunQuiet(t *testing.T) {
	rc, out, _ := newRunFix(t).run(Request{Refresh: true, Quiet: true})
	if rc != 0 || out != "" {
		t.Errorf("rc=%d out=%q", rc, out)
	}
}

func TestRunSettingsFailure(t *testing.T) {
	f := newRunFix(t)
	f.hostsErr = errors.New("settings unreadable")
	if rc, _, errs := f.run(Request{Refresh: true}); rc != 1 || errs == "" {
		t.Errorf("rc=%d err=%q", rc, errs)
	}
}

func TestRunLockBusySkips(t *testing.T) {
	f := newRunFix(t)
	dir := filepath.Join(filepath.Dir(Path(f.options().Getenv)), "host-map.lock")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if !lock.Acquire(dir, "another-refresher") {
		t.Fatal("setup lock")
	}
	defer lock.Release(dir)
	start := time.Now()
	rc, out, errs := f.run(Request{})
	if rc != 0 || out != "" || !strings.Contains(errs, "no host map yet") {
		t.Errorf("rc=%d out=%q err=%q", rc, out, errs)
	}
	if time.Since(start) > time.Second {
		t.Errorf("took %v", time.Since(start))
	}
}

func downFix(t *testing.T) *runFix {
	f := newRunFix(t)
	prev := Map{SchemaVersion: 1, Home: "desk", Hosts: []Host{
		{Name: "desk", Home: true, Reachable: true, Engines: []Engine{}, LocalModels: []fleet.LocalModel{}, Repos: []HostRepo{}, Workers: []Worker{}},
		{Name: "mbp", Reachable: true, Engines: []Engine{}, LocalModels: []fleet.LocalModel{}, Repos: []HostRepo{}, Workers: []Worker{}},
	}}
	if err := Write(Path(f.options().Getenv), prev); err != nil {
		t.Fatal(err)
	}
	f.transport = writes("", "ssh: refused\n", 255)
	return f
}

func TestRefreshPostsOneMsgOnChange(t *testing.T) {
	f := downFix(t)
	sup := f.crew("sup", `{"super":true}`)
	plain := f.crew("plain", `{"agent":"claude"}`)
	if rc, _, errs := f.run(Request{Refresh: true, Quiet: true}); rc != 0 {
		t.Fatalf("rc=%d err=%q", rc, errs)
	}
	if n := rowCount(t, sup); n != 1 {
		t.Fatalf("super rows = %d", n)
	}
	data, _ := os.ReadFile(filepath.Join(sup, "events.jsonl"))
	var row struct{ Body string }
	if err := json.Unmarshal(data, &row); err != nil || !strings.Contains(row.Body, "mbp down") {
		t.Errorf("row = %s err=%v", data, err)
	}
	if n := rowCount(t, plain); n != 0 {
		t.Errorf("plain rows = %d", n)
	}
}

func TestRefreshNoChangeNoMsg(t *testing.T) {
	f := downFix(t)
	sup := f.crew("sup", `{"super":true}`)
	f.run(Request{Refresh: true, Quiet: true})
	f.run(Request{Refresh: true, Quiet: true})
	if n := rowCount(t, sup); n != 1 {
		t.Errorf("rows = %d, want only the first refresh's", n)
	}
}

func TestRefreshFirstRunNoMsg(t *testing.T) {
	f := newRunFix(t)
	sup := f.crew("sup", `{"super":true}`)
	f.transport = writes("", "ssh: refused\n", 255)
	f.run(Request{Refresh: true, Quiet: true})
	if n := rowCount(t, sup); n != 0 {
		t.Errorf("rows = %d", n)
	}
}

// TestEngineEnumerationFailureIsNotRemoval: a probe that could not list its
// engines changes nothing and posts nothing, and its row says why.
func TestEngineEnumerationFailureIsNotRemoval(t *testing.T) {
	f := downFix(t)
	prev, err := Read(Path(f.options().Getenv))
	if err != nil {
		t.Fatal(err)
	}
	prev.Hosts[1].Engines = []Engine{{Name: "claude", Budget: []string{}}, {Name: "pi", Budget: []string{}}}
	if err := Write(Path(f.options().Getenv), prev); err != nil {
		t.Fatal(err)
	}
	sup := f.crew("sup", `{"super":true}`)
	d := emptyProbe()
	d.Error = ptr("dispatch --engines failed: exit status 1")
	f.transport = writes(probeJSON(t, d), "", 0)
	if rc, _, errs := f.run(Request{Refresh: true, Quiet: true}); rc != 0 {
		t.Fatalf("rc=%d err=%q", rc, errs)
	}
	if n := rowCount(t, sup); n != 0 {
		t.Errorf("bus rows = %d, want none", n)
	}
	m, err := Read(Path(f.options().Getenv))
	if err != nil {
		t.Fatal(err)
	}
	if r := rowNamed(t, m, "mbp"); !r.Reachable || r.Error == nil || *r.Error != "dispatch --engines failed: exit status 1" {
		t.Errorf("row = %+v err=%v", r, r.Error)
	}
	if got := Diff(&prev, &m); len(got) != 0 {
		t.Errorf("changes = %+v", got)
	}
}

// TestRefreshHomeCarriesLastGoodEngines: when the home host's local probe
// fails engine enumeration, its row carries the engines of its newest good
// probe instead of losing them.
func TestRefreshHomeCarriesLastGoodEngines(t *testing.T) {
	f := downFix(t)
	prev, err := Read(Path(f.options().Getenv))
	if err != nil {
		t.Fatal(err)
	}
	want := []Engine{{Name: "claude", Budget: []string{}}, {Name: "pi", Budget: []string{}}}
	prev.Hosts[0].LastSeenAt = ptr("2026-12-05T08:00:00Z")
	prev.Hosts[0].LastSeenEpoch = ptr(int64(1796457600))
	prev.Hosts[0].Engines = want
	if err := Write(Path(f.options().Getenv), prev); err != nil {
		t.Fatal(err)
	}
	f.transport = writes(probeJSON(t, emptyProbe()), "", 0)
	d := emptyProbe()
	d.Error = ptr("dispatch --engines failed: exit status 1")
	f.local = func(context.Context, []string) ProbeDoc { return d }
	if rc, _, errs := f.run(Request{Refresh: true, Quiet: true}); rc != 0 {
		t.Fatalf("rc=%d err=%q", rc, errs)
	}
	m, err := Read(Path(f.options().Getenv))
	if err != nil {
		t.Fatal(err)
	}
	r := rowNamed(t, m, "desk")
	if r.Error == nil || *r.Error != "dispatch --engines failed: exit status 1" {
		t.Errorf("row = %+v err=%v", r, r.Error)
	}
	if !reflect.DeepEqual(r.LastGoodEngines, want) {
		t.Errorf("last good engines = %+v, want %+v", r.LastGoodEngines, want)
	}
}

func TestProbeRecordsEngineEnumerationFailure(t *testing.T) {
	now := time.Unix(1796551200, 0)
	o := probeOpts(t, now)
	o.Cmd = stubCmd(map[string]string{"refresh-budget --report": ""})
	d := RunProbe(context.Background(), o, nil)
	if d.Error == nil || !strings.HasPrefix(*d.Error, "dispatch --engines failed: ") {
		t.Errorf("error = %v", d.Error)
	}
	o.Budget = 100 * time.Millisecond
	o.Cmd = func(ctx context.Context, name string, _ ...string) (string, error) {
		if name == "dispatch" {
			time.Sleep(time.Second)
		}
		return "", nil
	}
	d = RunProbe(context.Background(), o, nil)
	if d.Error == nil || !strings.HasPrefix(*d.Error, "dispatch --engines: no answer within") {
		t.Errorf("error = %v", d.Error)
	}
}

// fakeSSH sends the default transport down the real exec path in isolation:
// PATH holds only a temp bin with cat, head and, unless body is empty, an ssh
// script that drains its request then runs body; DISPATCH_CONFIG_BIN prints
// settings naming mbp, and HOME and XDG dirs are temp dirs.
func fakeSSH(t *testing.T, body string) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, tool := range []string{"cat", "head"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	if body != "" {
		if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!"+sh+"\ncat >/dev/null\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(t.TempDir(), "dispatch-config")
	settings := `{"hosts":{"mbp":{"ssh":"mbp","repos":{}}}}`
	if err := os.WriteFile(config, []byte("#!"+sh+"\nprintf '%s\\n' '"+settings+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("DISPATCH_CONFIG_BIN", config)
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(k, t.TempDir())
	}
}

func errOf(h Host) string {
	if h.Error == nil {
		return "<nil>"
	}
	return *h.Error
}

func execRefresh(t *testing.T) Host {
	t.Helper()
	m, err := Refresh(t.Context(), refreshStub{hosts: oneHost("mbp"), timeout: 20 * time.Second}.options(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return rowNamed(t, m, "mbp")
}

func TestRefreshProbeAnswerOverCap(t *testing.T) {
	for _, rc := range []string{"0", "141"} {
		t.Run("exit "+rc, func(t *testing.T) {
			fakeSSH(t, "head -c 3000000 /dev/zero; exit "+rc)
			if r := execRefresh(t); !r.Reachable || r.Error == nil || *r.Error != "probe answer over cap" {
				t.Errorf("row reachable=%v err=%q, want reachable \"probe answer over cap\"", r.Reachable, errOf(r))
			}
		})
	}
}

func TestRefreshScrubsFarStrings(t *testing.T) {
	d := emptyProbe()
	d.SelfName = ptr("de\u202esk")
	d.Engines = []Engine{
		{Name: "cl\x1b]52;x\x07aude", Budget: []string{}},
		{Name: "Bad Name", Budget: []string{}},
		{Name: "pi", Budget: []string{"pi: 7d\u202e 5%\x1b[0m"}},
	}
	d.LocalModels = []fleet.LocalModel{{ID: "qw\u200ben"}}
	d.Workers = []Worker{{Repo: "o/\u202er", Branch: "\x1b[31mfeat", Name: "n\x1b[0m", Tier: "std\u200b"}}
	m, _ := Refresh(t.Context(), refreshStub{hosts: oneHost("mbp"), transport: writes(probeJSON(t, d), "", 0)}.options(), nil)
	r := rowNamed(t, m, "mbp")
	want := []Engine{{Name: "pi", Budget: []string{"pi: 7d 5%"}}}
	if !reflect.DeepEqual(r.Engines, want) {
		t.Errorf("engines = %+v, want %+v", r.Engines, want)
	}
	if r.SelfName == nil || *r.SelfName != "desk" || r.LocalModels[0].ID != "qwen" {
		t.Errorf("row = %+v", r)
	}
	if w := r.Workers[0]; w.Repo != "o/r" || w.Branch != "feat" || w.Name != "n" || w.Tier != "std" {
		t.Errorf("worker = %+v", w)
	}

	long := strings.Repeat("a", 10000)
	d = emptyProbe()
	d.SelfName = ptr(long)
	d.Engines = []Engine{{Name: long, Budget: []string{}}, {Name: "pi", Budget: []string{long}}}
	d.LocalModels = []fleet.LocalModel{{ID: long}}
	d.Workers = []Worker{{Repo: long, Branch: long, Name: long, Tier: long}}
	m, _ = Refresh(t.Context(), refreshStub{hosts: oneHost("mbp"), transport: writes(probeJSON(t, d), "", 0)}.options(), nil)
	r = rowNamed(t, m, "mbp")
	if len(r.Engines) != 1 || r.Engines[0].Name != "pi" {
		t.Fatalf("engines = %d, want only pi (the 10,000-char name dropped)", len(r.Engines))
	}
	w := r.Workers[0]
	for name, s := range map[string]string{"self_name": *r.SelfName, "budget": r.Engines[0].Budget[0], "model": r.LocalModels[0].ID,
		"repo": w.Repo, "branch": w.Branch, "worker": w.Name, "tier": w.Tier} {
		if n := len([]rune(s)); n > errorMax {
			t.Errorf("%s is %d runes, want <= %d", name, n, errorMax)
		}
	}
}

func TestRefreshFarExitIsReachable(t *testing.T) {
	for _, c := range []struct{ rc, line string }{
		{"127", "bash: line 1: crew: command not found"},
		{"126", "crew: remote-exec: crew: permission denied"},
	} {
		t.Run("exit "+c.rc, func(t *testing.T) {
			fakeSSH(t, "echo '"+c.line+"' >&2; exit "+c.rc)
			if r := execRefresh(t); !r.Reachable || r.Error == nil || *r.Error != c.line {
				t.Errorf("row reachable=%v err=%q, want reachable %q", r.Reachable, errOf(r), c.line)
			}
		})
	}
}

func TestRefreshMissingSSHIsUnreachable(t *testing.T) {
	fakeSSH(t, "")
	r := execRefresh(t)
	if r.Reachable || r.Error == nil || !strings.HasPrefix(*r.Error, "ssh: ") || r.LastSeenAt != nil {
		t.Errorf("row reachable=%v err=%q last_seen=%v, want unreachable \"ssh: …\" never seen", r.Reachable, errOf(r), r.LastSeenAt)
	}
}

// TestRefreshProbeNeedsNoSettingsReload: the probe goes to the destination
// Refresh already holds, so a dispatch-config failure cannot mark it refused.
func TestRefreshProbeNeedsNoSettingsReload(t *testing.T) {
	fakeSSH(t, "printf '%s' '"+probeJSON(t, emptyProbe())+"'")
	t.Setenv("DISPATCH_CONFIG_BIN", filepath.Join(t.TempDir(), "missing"))
	if r := execRefresh(t); !r.Reachable || r.Error != nil {
		t.Errorf("row reachable=%v err=%q, want reachable without error", r.Reachable, errOf(r))
	}
}
