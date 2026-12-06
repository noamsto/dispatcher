package hosts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/fleet"
)

func TestParseProbeArgs(t *testing.T) {
	ok := []struct {
		args []string
		want []string
	}{
		{nil, []string{}},
		{[]string{"--repo", "/a"}, []string{"/a"}},
		{[]string{"--repo", "/a", "--repo", "/b c"}, []string{"/a", "/b c"}},
	}
	for _, c := range ok {
		got, err := ParseProbeArgs(c.args)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseProbeArgs(%q) = %q, %v; want %q", c.args, got, err, c.want)
		}
	}
	bad := [][]string{
		{"--refresh"},
		{"--json"},
		{"--quiet"},
		{"--repo=/x"},
		{"--repo"},
		{"--repo", "/a", "--repo"},
		{"--repo", "rel/path"},
		{"--repo", "/a", "c"},
		{"/a"},
		{"--probe"},
	}
	for _, args := range bad {
		if got, err := ParseProbeArgs(args); err == nil {
			t.Errorf("ParseProbeArgs(%q) = %q, nil; want error", args, got)
		}
	}
}

const meminfo = "MemTotal:       16777216 kB\nMemFree:          100000 kB\nMemAvailable:    8388608 kB\n"

func writeBudget(t *testing.T, now time.Time, engines ...string) string {
	t.Helper()
	m := map[string]any{}
	for _, e := range engines {
		m[e] = map[string]any{}
	}
	data, err := json.Marshal(map[string]any{"fetched_epoch": now.Unix() - 10, "engines": m})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "engine-budget.json")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func stubCmd(answers map[string]string) func(context.Context, string, ...string) (string, error) {
	return func(_ context.Context, name string, args ...string) (string, error) {
		key := strings.Join(append([]string{name}, args...), " ")
		if out, ok := answers[key]; ok {
			return out, nil
		}
		return "", errors.New("no stub for " + key)
	}
}

func probeOpts(t *testing.T, now time.Time) ProbeOptions {
	t.Helper()
	return ProbeOptions{
		Cmd: stubCmd(map[string]string{
			"dispatch --engines":      "claude\npi\n",
			"refresh-budget --report": "claude: 7d 12% used\npi: a\npi: b\ncodex: unknown\n",
		}),
		ReadFile: func(p string) ([]byte, error) {
			if p == "/proc/meminfo" {
				return []byte(meminfo), nil
			}
			return nil, os.ErrNotExist
		},
		Stat: func(p string) (os.FileInfo, error) {
			if p == "/a" {
				return os.Stat(t.TempDir())
			}
			return nil, os.ErrNotExist
		},
		GOOS: "linux",
		Self: func() (string, error) { return "desk", nil },
		Load: func(context.Context) fleet.LoadDoc {
			return fleet.LoadDoc{
				Cores:       ptr(8),
				Load1:       ptr(1.5),
				Leads:       []fleet.Lead{{Repo: "o/r", Branch: "b", Name: "n", Tier: "standard", Weight: 2}},
				Engines:     map[string]fleet.Engine{"claude": {InBudget: true}, "pi": {InBudget: false}},
				LocalModels: []fleet.LocalModel{{ID: "qwen", MaxConcurrent: 2, InUse: 0}},
			}
		},
		BudgetFile: writeBudget(t, now, "claude", "pi"),
		Now:        func() time.Time { return now },
	}
}

func TestProbeFields(t *testing.T) {
	now := time.Unix(1796551200, 0)
	d := RunProbe(context.Background(), probeOpts(t, now), []string{"/a", "/b"})
	want := ProbeDoc{
		SelfName:   ptr("desk"),
		Cores:      ptr(8),
		Load1:      ptr(1.5),
		MemFreeMB:  ptr(int64(8192)),
		MemTotalMB: ptr(int64(16384)),
		Engines: []Engine{
			{Name: "claude", InBudget: ptr(true), Budget: []string{"claude: 7d 12% used"}},
			{Name: "pi", InBudget: ptr(false), Budget: []string{"pi: a", "pi: b"}},
		},
		LocalModels: []fleet.LocalModel{{ID: "qwen", MaxConcurrent: 2, InUse: 0}},
		Repos:       []ProbeRepo{{Path: "/a", Exists: true}, {Path: "/b", Exists: false}},
		Workers:     []Worker{{Repo: "o/r", Branch: "b", Name: "n", Tier: "standard"}},
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("probe doc\n got: %+v\nwant: %+v", d, want)
	}
}

func TestProbeNullBudget(t *testing.T) {
	now := time.Unix(1796551200, 0)
	o := probeOpts(t, now)
	o.BudgetFile = filepath.Join(t.TempDir(), "missing.json")
	d := RunProbe(context.Background(), o, nil)
	if len(d.Engines) != 2 {
		t.Fatalf("engines = %+v", d.Engines)
	}
	for _, e := range d.Engines {
		if e.InBudget != nil {
			t.Errorf("%s in_budget = %v, want nil", e.Name, *e.InBudget)
		}
	}
}

func TestProbeBudgetBounded(t *testing.T) {
	now := time.Unix(1796551200, 0)
	o := probeOpts(t, now)
	o.Budget = 100 * time.Millisecond
	o.Cmd = func(ctx context.Context, _ string, _ ...string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	o.ReadFile = func(string) ([]byte, error) {
		time.Sleep(2 * time.Second)
		return nil, os.ErrNotExist
	}
	o.Load = func(context.Context) fleet.LoadDoc {
		time.Sleep(2 * time.Second)
		return fleet.LoadDoc{}
	}
	start := time.Now()
	d := RunProbe(context.Background(), o, nil)
	if el := time.Since(start); el > time.Second {
		t.Errorf("RunProbe took %v", el)
	}
	if len(d.Engines) != 0 || d.MemFreeMB != nil || d.MemTotalMB != nil || d.Cores != nil {
		t.Errorf("late fields not null: %+v", d)
	}
	out, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "null,\"engines\":null") || strings.Contains(string(out), "\"engines\":null") {
		t.Errorf("slices must encode as []: %s", out)
	}
}

const vmStat = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                               1000.
Pages active:                             5000.
Pages inactive:                           2000.
Pages speculative:                        500.
Pages wired down:                         3000.
`

func TestProbeDarwinMemory(t *testing.T) {
	now := time.Unix(1796551200, 0)
	o := probeOpts(t, now)
	o.GOOS = "darwin"
	o.Cmd = stubCmd(map[string]string{
		"sysctl -n hw.memsize": "17179869184\n",
		"vm_stat":              vmStat,
	})
	d := RunProbe(context.Background(), o, nil)
	// (1000+2000+500) pages × 16384 bytes = 57344000 bytes
	if d.MemTotalMB == nil || *d.MemTotalMB != 16384 {
		t.Errorf("total = %v, want 16384", d.MemTotalMB)
	}
	if d.MemFreeMB == nil || *d.MemFreeMB != 54 {
		t.Errorf("free = %v, want 54", d.MemFreeMB)
	}
}

// TestProbeKeepsLoadPastDeadline: a source that finished must not be dropped
// because another one ran the shared deadline out.
func TestProbeKeepsLoadPastDeadline(t *testing.T) {
	now := time.Unix(1796551200, 0)
	o := probeOpts(t, now)
	o.Budget = 100 * time.Millisecond
	o.Cmd = func(ctx context.Context, _ string, _ ...string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	for range 20 {
		d := RunProbe(context.Background(), o, nil)
		if d.Cores == nil || len(d.Workers) != 1 {
			t.Fatalf("finished load dropped: cores=%v workers=%v", d.Cores, d.Workers)
		}
	}
}
