package hosts

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/fleet"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

// ProbeDoc is what `crew hosts --probe` prints for the machine it runs on.
type ProbeDoc struct {
	SelfName    *string            `json:"self_name"`
	Cores       *int               `json:"cores"`
	Load1       *float64           `json:"load1"`
	MemFreeMB   *int64             `json:"mem_free_mb"`
	MemTotalMB  *int64             `json:"mem_total_mb"`
	Engines     []Engine           `json:"engines"`
	LocalModels []fleet.LocalModel `json:"local_models"`
	Repos       []ProbeRepo        `json:"repos"`
	Workers     []Worker           `json:"workers"`
	// Error is set when the engine list could not be enumerated, so an empty
	// Engines is not read as "none installed".
	Error *string `json:"error"`
}

// ProbeRepo is one requested path and whether it is a directory there.
type ProbeRepo struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

// LoadFunc measures the machine's capacity and live leads.
type LoadFunc func(ctx context.Context) fleet.LoadDoc

// ProbeOptions injects the host's commands and files. Zero fields take the
// production default, except Self and Load: unset, they leave their fields null.
type ProbeOptions struct {
	Cmd        func(ctx context.Context, name string, args ...string) (string, error)
	ReadFile   func(string) ([]byte, error)
	Stat       func(string) (os.FileInfo, error)
	GOOS       string
	Self       func() (string, error)
	Load       LoadFunc
	BudgetFile string
	Now        func() time.Time
	// Budget bounds the whole probe (default 8s).
	Budget time.Duration
}

func (o ProbeOptions) withDefaults() ProbeOptions {
	if o.Cmd == nil {
		o.Cmd = func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).Output()
			return string(out), err
		}
	}
	if o.ReadFile == nil {
		o.ReadFile = os.ReadFile
	}
	if o.Stat == nil {
		o.Stat = os.Stat
	}
	if o.GOOS == "" {
		o.GOOS = runtime.GOOS
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Budget == 0 {
		o.Budget = 8 * time.Second
	}
	return o
}

// ParseProbeArgs accepts only zero or more `--repo <abs-path>` pairs and
// returns the paths.
func ParseProbeArgs(args []string) ([]string, error) {
	repos := []string{}
	for i := 0; i < len(args); i += 2 {
		if args[i] != "--repo" {
			return nil, errors.New("hosts --probe takes only --repo <abs-path> pairs, got " + strconv.Quote(args[i]))
		}
		if i+1 == len(args) {
			return nil, errors.New("--repo needs a path")
		}
		if !remote.RepoPathRe.MatchString(args[i+1]) {
			return nil, errors.New("--repo path must be absolute: " + strconv.Quote(args[i+1]))
		}
		repos = append(repos, args[i+1])
	}
	return repos, nil
}

type memory struct{ free, total *int64 }

// RunProbe gathers the doc under one shared deadline. Each source runs in its
// own goroutine and is awaited against that deadline, so one that ignores ctx
// cannot hold the probe past its budget; a failed or late field stays null or
// empty.
func RunProbe(ctx context.Context, o ProbeOptions, repos []string) ProbeDoc {
	o = o.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, o.Budget)
	defer cancel()

	installed := async(func() engineList { return installedEngines(ctx, o) })
	report := async(func() string { out, _ := o.Cmd(ctx, "refresh-budget", "--report"); return out })
	mem := async(func() memory { return readMemory(ctx, o) })
	var load <-chan fleet.LoadDoc
	if o.Load != nil {
		load = async(func() fleet.LoadDoc { return o.Load(ctx) })
	}

	d := ProbeDoc{
		Engines:     []Engine{},
		LocalModels: []fleet.LocalModel{},
		Repos:       []ProbeRepo{},
		Workers:     []Worker{},
	}
	if o.Self != nil {
		if name, err := o.Self(); err == nil {
			d.SelfName = &name
		}
	}
	for _, p := range repos {
		fi, err := o.Stat(p)
		d.Repos = append(d.Repos, ProbeRepo{Path: p, Exists: err == nil && fi.IsDir()})
	}

	listed, ok := await(ctx, installed)
	switch {
	case !ok || listed.err != nil && ctx.Err() != nil:
		msg := "dispatch --engines: no answer within " + o.Budget.String()
		d.Error = &msg
	case listed.err != nil:
		msg := "dispatch --engines failed: " + sanitize(listed.err.Error())
		d.Error = &msg
	}
	reportOut, _ := await(ctx, report)
	if m, ok := await(ctx, mem); ok {
		d.MemFreeMB, d.MemTotalMB = m.free, m.total
	}
	var doc fleet.LoadDoc
	loaded := false
	if load != nil {
		doc, loaded = await(ctx, load)
	}
	if loaded {
		d.Cores, d.Load1 = doc.Cores, doc.Load1
		if doc.LocalModels != nil {
			d.LocalModels = doc.LocalModels
		}
		for _, l := range doc.Leads {
			d.Workers = append(d.Workers, Worker{Repo: l.Repo, Branch: l.Branch, Name: l.Name, Tier: l.Tier})
		}
	}

	trusted, entries := fleet.BudgetEntries(o.BudgetFile, o.Now().Unix())
	for _, name := range listed.names {
		e := Engine{Name: name, Budget: budgetLines(reportOut, name)}
		if loaded && trusted && entries[name] {
			inBudget := doc.Engines[name].InBudget
			e.InBudget = &inBudget
		}
		d.Engines = append(d.Engines, e)
	}
	return d
}

// async runs f with a cap-1 result channel, so an abandoned goroutine's late
// send never blocks.
func async[T any](f func() T) <-chan T {
	ch := make(chan T, 1)
	go func() { ch <- f() }()
	return ch
}

// await prefers a value that is already there: after the deadline a select
// between a ready channel and ctx.Done() would pick at random.
func await[T any](ctx context.Context, ch <-chan T) (T, bool) {
	select {
	case v := <-ch:
		return v, true
	default:
	}
	select {
	case v := <-ch:
		return v, true
	case <-ctx.Done():
		var zero T
		return zero, false
	}
}

type engineList struct {
	names []string
	err   error
}

func installedEngines(ctx context.Context, o ProbeOptions) engineList {
	out, err := o.Cmd(ctx, "dispatch", "--engines")
	if err != nil {
		return engineList{err: err}
	}
	var names []string
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return engineList{names: names}
}

func budgetLines(report, engine string) []string {
	lines := []string{}
	for line := range strings.SplitSeq(report, "\n") {
		if strings.HasPrefix(line, engine+": ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func readMemory(ctx context.Context, o ProbeOptions) memory {
	if o.GOOS == "darwin" {
		return darwinMemory(ctx, o)
	}
	data, err := o.ReadFile("/proc/meminfo")
	if err != nil {
		return memory{}
	}
	var m memory
	for line := range strings.SplitSeq(string(data), "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		kb, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		mb := kb / 1024
		switch key {
		case "MemTotal":
			m.total = &mb
		case "MemAvailable":
			m.free = &mb
		}
	}
	return m
}

var (
	vmPageSize = regexp.MustCompile(`page size of (\d+) bytes`)
	vmPages    = regexp.MustCompile(`^Pages (free|inactive|speculative):\s+(\d+)\.`)
)

func darwinMemory(ctx context.Context, o ProbeOptions) memory {
	var m memory
	if out, err := o.Cmd(ctx, "sysctl", "-n", "hw.memsize"); err == nil {
		if b, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64); err == nil {
			mb := b >> 20
			m.total = &mb
		}
	}
	out, err := o.Cmd(ctx, "vm_stat")
	if err != nil {
		return m
	}
	sm := vmPageSize.FindStringSubmatch(out)
	if sm == nil {
		return m
	}
	size, _ := strconv.ParseInt(sm[1], 10, 64)
	var pages int64
	for line := range strings.SplitSeq(out, "\n") {
		if pm := vmPages.FindStringSubmatch(line); pm != nil {
			n, _ := strconv.ParseInt(pm[2], 10, 64)
			pages += n
		}
	}
	mb := pages * size >> 20
	m.free = &mb
	return m
}
