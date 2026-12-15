package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/fleet"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

// Transport runs argv on host h and returns the far exit code, or an error
// when the command never ran to an exit (it could not start, or a signal
// ended it); production is sshProbe.
type Transport func(ctx context.Context, h remote.Host, argv []string, stdout, stderr io.Writer) (int, error)

// RefreshOptions injects everything a refresh touches. Timeout defaults to
// 30s, Now to time.Now and Transport to sshProbe.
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
		o.Transport = sshProbe
	}
	return o
}

// sshProbe sends a host-scope request for argv to h.SSH, the destination
// Refresh already holds, so a probe never reloads the settings.
func sshProbe(ctx context.Context, h remote.Host, argv []string, stdout, stderr io.Writer) (int, error) {
	req, err := remote.BuildHostRequest(argv)
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, "ssh", remote.SSHArgv(h.SSH)...)
	cmd.Stdin = bytes.NewReader(req)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() >= 0 {
		return ee.ExitCode(), nil
	}
	return 0, err
}

var ansiCSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

const errorMax = 200

// clean strips ANSI escapes, control characters and invisible code points from
// a far host's string.
func clean(s string) string {
	s = ansiCSI.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return invisible.Drop(s)
}

var engineName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// scrubDoc cleans every string a far host chose and drops engines whose name
// is not a plausible engine id.
func scrubDoc(d *ProbeDoc) {
	if d.SelfName != nil {
		d.SelfName = new(field(*d.SelfName))
	}
	if d.Error != nil {
		d.Error = new(sanitize(*d.Error))
	}
	engines := d.Engines[:0]
	for _, e := range d.Engines {
		if !engineName.MatchString(e.Name) {
			continue
		}
		for i, l := range e.Budget {
			e.Budget[i] = field(l)
		}
		engines = append(engines, e)
	}
	d.Engines = engines
	for i, m := range d.LocalModels {
		d.LocalModels[i].ID = field(m.ID)
	}
	for i, w := range d.Workers {
		d.Workers[i] = Worker{Repo: field(w.Repo), Branch: field(w.Branch), Name: field(w.Name), Tier: field(w.Tier)}
	}
}

// cut bounds s to errorMax runes.
func cut(s string) string {
	if r := []rune(s); len(r) > errorMax {
		return string(r[:errorMax])
	}
	return s
}

// field is a far host's string cleaned and cut to errorMax runes.
func field(s string) string { return cut(clean(s)) }

// sanitize makes s one line: ANSI escapes and control characters gone,
// whitespace collapsed, invisible code points dropped, cut to errorMax runes.
func sanitize(s string) string {
	return cut(strings.Join(strings.Fields(clean(s)), " "))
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
		results[name] = o.probeRemote(ctx, h)
	}

	home := settings[self]
	homeDoc := o.LocalProbe(ctx, repoPaths(home.Repos))
	rows := []Host{newRow(self, true, home, probeResult{doc: homeDoc, reachable: true}, now, seen[self])}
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
func (o RefreshOptions) probeRemote(ctx context.Context, h remote.Host) <-chan probeResult {
	out := make(chan probeResult, 1)
	argv := []string{"crew", "hosts", "--probe"}
	for _, p := range repoPaths(h.Repos) {
		argv = append(argv, "--repo", p)
	}
	hctx, cancel := context.WithTimeout(ctx, o.Timeout)
	done := make(chan probeResult, 1)
	go func() {
		stdout, stderr := &cappedWriter{max: answerCap}, &cappedWriter{max: answerCap}
		rc, err := o.Transport(hctx, h, argv, stdout, stderr)
		done <- classify(rc, err, stdout, stderr.buf.String())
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

// answerCap bounds what one far probe may write to each stream.
const answerCap = 1 << 20

// cappedWriter keeps the first max bytes written to it and drops the rest, so a
// far host cannot grow this one's memory without bound. It never fails a
// write: an error would end exec's copy and turn a reached host's answer into a
// local failure.
type cappedWriter struct {
	max  int
	buf  bytes.Buffer
	over bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	keep := p
	if room := w.max - w.buf.Len(); len(p) > room {
		w.over = true
		keep = p[:max(room, 0)]
	}
	w.buf.Write(keep)
	return len(p), nil
}

// classify sorts a probe into unreachable (ssh never ran to an exit, or ssh
// itself failed with nothing on stdout), reachable with an error, or reachable
// with a doc.
func classify(rc int, runErr error, stdout *cappedWriter, stderr string) probeResult {
	switch {
	case runErr != nil:
		return unreachable(sanitize("ssh: " + runErr.Error()))
	case stdout.over:
		return reachableWith("probe answer over cap")
	case rc == 255 && stdout.buf.Len() == 0:
		if msg := stderrReason(stderr); msg != "" {
			return unreachable(msg)
		}
		return unreachable("ssh failed (exit 255)")
	case rc == 0:
		d := emptyDoc()
		if err := json.Unmarshal(stdout.buf.Bytes(), &d); err != nil {
			return reachableWith("probe answered no host doc")
		}
		scrubDoc(&d)
		return probeResult{doc: d, reachable: true}
	}
	if msg := stderrReason(stderr); msg != "" {
		return reachableWith(msg)
	}
	return reachableWith(fmt.Sprintf("probe exited %d", rc))
}

func reachableWith(msg string) probeResult {
	return probeResult{doc: emptyDoc(), reachable: true, err: &msg}
}

// stderrReason is the last non-empty sanitized stderr line.
func stderrReason(stderr string) string {
	var last string
	for line := range strings.SplitSeq(stderr, "\n") {
		if s := sanitize(line); s != "" {
			last = s
		}
	}
	return last
}

func emptyDoc() ProbeDoc {
	return ProbeDoc{Engines: []Engine{}, LocalModels: []fleet.LocalModel{}, Repos: []ProbeRepo{}, Workers: []Worker{}}
}

// carryEngines is the engine list a failing row carries: the engines of the
// host's newest error-free probe, or the list an earlier failing row carried.
func carryEngines(before Host) []Engine {
	if before.Error == nil && before.LastSeenEpoch != nil {
		return before.Engines
	}
	return before.LastGoodEngines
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
		row.LastGoodEngines = carryEngines(before)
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
		row.LastGoodEngines = carryEngines(before)
		return row
	}
	row.Error = d.Error
	exists := map[string]bool{}
	for _, pr := range d.Repos {
		exists[pr.Path] = pr.Exists
	}
	for _, k := range slices.Sorted(maps.Keys(h.Repos)) {
		row.Repos = append(row.Repos, HostRepo{Repo: k, Path: h.Repos[k], Exists: exists[h.Repos[k]]})
	}
	if row.Error != nil {
		row.LastGoodEngines = carryEngines(before)
	}
	return row
}
