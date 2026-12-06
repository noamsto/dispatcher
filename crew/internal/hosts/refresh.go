package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/fleet"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

// Transport runs argv on a host; production is remote.RunHost.
type Transport func(ctx context.Context, host string, argv []string, stdout, stderr io.Writer) int

// RefreshOptions injects everything a refresh touches. Timeout defaults to
// 30s, Now to time.Now and Transport to remote.RunHost.
type RefreshOptions struct {
	Self       func() (string, error)
	Hosts      func(ctx context.Context) (map[string]remote.Host, error)
	Transport  Transport
	LocalProbe func(ctx context.Context, repos []string) ProbeDoc
	// Timeout bounds each remote probe.
	Timeout time.Duration
	Now     func() time.Time
}

func (o RefreshOptions) withDefaults() RefreshOptions {
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Transport == nil {
		o.Transport = remote.RunHost
	}
	return o
}

// sshTrailer is the line remote.RunHost appends after ssh's own stderr when ssh
// fails; it names the host but not the reason.
var sshTrailer = regexp.MustCompile(`^ssh to host '.*' \(.*\) failed \(exit 255\)$`)

var ansiCSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

const errorMax = 200

// sanitize makes s one line: ANSI escapes and control characters gone,
// whitespace collapsed, cut to errorMax runes.
func sanitize(s string) string {
	s = ansiCSI.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > errorMax {
		s = string(r[:errorMax])
	}
	return s
}

// Refresh probes the home host in-process and every settings host through the
// transport, in parallel, and returns the new map. An unreachable host is a row
// with its error, never a failure.
func Refresh(ctx context.Context, o RefreshOptions, prev *Map) (Map, error) {
	o = o.withDefaults()
	self, err := o.Self()
	if err != nil {
		return Map{}, err
	}
	settings, err := o.Hosts(ctx)
	if err != nil {
		return Map{}, err
	}
	now := o.Now().UTC()
	seen := map[string]Host{}
	if prev != nil {
		for _, h := range prev.Hosts {
			seen[h.Name] = h
		}
	}

	results := map[string]<-chan probeResult{}
	for name, h := range settings {
		if name == self {
			continue
		}
		results[name] = o.probeRemote(ctx, name, h)
	}

	home := settings[self]
	homeDoc := o.LocalProbe(ctx, repoPaths(home.Repos))
	rows := []Host{newRow(self, true, home, probeResult{doc: homeDoc, reachable: true}, now, Host{})}
	for _, name := range slices.Sorted(maps.Keys(results)) {
		r := <-results[name]
		rows = append(rows, newRow(name, false, settings[name], r, now, seen[name]))
	}
	return Map{
		SchemaVersion:  1,
		RefreshedAt:    now.Format(time.RFC3339),
		RefreshedEpoch: now.Unix(),
		Home:           self,
		Hosts:          rows,
	}, nil
}

type probeResult struct {
	doc       ProbeDoc
	reachable bool
	err       *string
}

// repoPaths is the host's repo paths ordered by repo key.
func repoPaths(repos map[string]string) []string {
	var paths []string
	for _, k := range slices.Sorted(maps.Keys(repos)) {
		paths = append(paths, repos[k])
	}
	return paths
}

// probeRemote runs the probe on its own goroutine, buffers and deadline and
// returns a channel that always yields within o.Timeout: a transport that never
// returns is abandoned, its late result going to a channel nobody reads.
func (o RefreshOptions) probeRemote(ctx context.Context, name string, h remote.Host) <-chan probeResult {
	out := make(chan probeResult, 1)
	argv := []string{"crew", "hosts", "--probe"}
	for _, p := range repoPaths(h.Repos) {
		argv = append(argv, "--repo", p)
	}
	hctx, cancel := context.WithTimeout(ctx, o.Timeout)
	done := make(chan probeResult, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		rc := o.Transport(hctx, name, argv, &stdout, &stderr)
		done <- classify(rc, stdout.Bytes(), stderr.String())
	}()
	go func() {
		defer cancel()
		var r probeResult
		select {
		case r = <-done:
		case <-hctx.Done():
		}
		switch err := hctx.Err(); {
		case err == context.DeadlineExceeded:
			r = unreachable(fmt.Sprintf("no answer within %s", o.Timeout))
		case err != nil && r.err == nil && !r.reachable:
			r = unreachable("refresh cancelled")
		}
		out <- r
	}()
	return out
}

func unreachable(msg string) probeResult { return probeResult{err: &msg} }

func classify(rc int, stdout []byte, stderr string) probeResult {
	switch rc {
	case 0:
		d := emptyDoc()
		if err := json.Unmarshal(stdout, &d); err != nil {
			return reachableWith("probe answered no host doc")
		}
		return probeResult{doc: d, reachable: true}
	case 255:
		return unreachable(stderrReason(stderr, true))
	}
	if msg := stderrReason(stderr, false); msg != "" {
		return reachableWith(msg)
	}
	return reachableWith(fmt.Sprintf("probe exited %d", rc))
}

func reachableWith(msg string) probeResult {
	return probeResult{doc: emptyDoc(), reachable: true, err: &msg}
}

// stderrReason is the last non-empty sanitized stderr line. With skipTrailer the
// ssh trailer is passed over unless nothing else is there.
func stderrReason(stderr string, skipTrailer bool) string {
	var last, trailer string
	for line := range strings.SplitSeq(stderr, "\n") {
		s := sanitize(line)
		switch {
		case s == "":
		case skipTrailer && sshTrailer.MatchString(s):
			trailer = s
		default:
			last = s
		}
	}
	if last == "" {
		return trailer
	}
	return last
}

func emptyDoc() ProbeDoc {
	return ProbeDoc{Engines: []Engine{}, LocalModels: []fleet.LocalModel{}, Repos: []ProbeRepo{}, Workers: []Worker{}}
}

// newRow builds a cache row. An unreachable host's probe fields stay empty and
// its last-seen is carried from before.
func newRow(name string, home bool, h remote.Host, r probeResult, now time.Time, before Host) Host {
	row := Host{
		Name:        name,
		Home:        home,
		Reachable:   r.reachable,
		Error:       r.err,
		Chrome:      h.Chrome,
		Engines:     []Engine{},
		LocalModels: []fleet.LocalModel{},
		Repos:       []HostRepo{},
		Workers:     []Worker{},
	}
	if !r.reachable {
		row.LastSeenAt, row.LastSeenEpoch = before.LastSeenAt, before.LastSeenEpoch
		return row
	}
	at, epoch := now.Format(time.RFC3339), now.Unix()
	row.LastSeenAt, row.LastSeenEpoch = &at, &epoch
	d := r.doc
	row.SelfName, row.Cores, row.Load1 = d.SelfName, d.Cores, d.Load1
	row.MemFreeMB, row.MemTotalMB = d.MemFreeMB, d.MemTotalMB
	if d.Engines != nil {
		row.Engines = d.Engines
	}
	if d.LocalModels != nil {
		row.LocalModels = d.LocalModels
	}
	if d.Workers != nil {
		row.Workers = d.Workers
	}
	if r.err != nil {
		return row
	}
	exists := map[string]bool{}
	for _, pr := range d.Repos {
		exists[pr.Path] = pr.Exists
	}
	for _, k := range slices.Sorted(maps.Keys(h.Repos)) {
		row.Repos = append(row.Repos, HostRepo{Repo: k, Path: h.Repos[k], Exists: exists[h.Repos[k]]})
	}
	return row
}
