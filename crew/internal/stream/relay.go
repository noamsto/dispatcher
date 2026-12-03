// Relay sources: for each host a remote:true dispatch row on the loop's bus
// names, one `crew relay` on that host, reached through `crew remote-run`, whose
// batches the loop forwards tagged with the host. A host is followed only while
// it has a session not retired (remote.ActiveHosts): the relay stops once the
// last one posts reaped or migrated, and starts again on a new dispatch row.
//
// Relayed events exist only as stream lines. Nothing here appends to the local
// bus, so a remote row satisfies no local gate (waiver, sender, claim): the relay
// parses each line as JSON and only adds fields to it.
package stream

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/ascii"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

const (
	// defaultRelayHeartbeat is the remote `crew relay`'s own default --heartbeat.
	defaultRelayHeartbeat = 30 * time.Second
	// retiredExt names a host's record of retiring statuses, in cdir/relay.
	retiredExt = ".retired"
	// watchdogBeats missed heartbeats read as a lost link.
	watchdogBeats = 3
	// relayDrain bounds the wait for a killed relay's pipes: a descendant that
	// left the process group could otherwise hold them open forever.
	relayDrain   = time.Second
	maxRelayLine = bus.RelayLineMax
)

// relayTiming is the relays' clock, in Options so a test can shrink it. Zero
// fields take the defaults: the remote's heartbeat, the stream's --retry and
// the stream's reap cadence (which a non-zero reapEvery replaces only while
// that cadence is on).
type relayTiming struct {
	heartbeat, retry, reapEvery time.Duration
}

// relays is a loop's relay sources. hosts and the log's last size and mtime
// are touched only by sync, which after the first call runs on start's own
// goroutine; each relay runs in its own goroutine and writes only through out,
// which is the loop's shared, line-locked writer. wg counts the sync goroutine
// as well as the relays, so every relay's Add happens while it is non-zero.
type relays struct {
	out          io.Writer
	procs        children
	log, cdir    string
	crew, states string
	repo         string
	owner        string
	retry        time.Duration
	heartbeat    time.Duration
	reapEvery    time.Duration
	heartbeatMS  int64
	now          func() int64

	hosts map[string]*relay
	stop  chan struct{}
	wg    sync.WaitGroup

	// resync asks the next sync to re-read the log whatever it did.
	resync atomic.Bool

	size   int64
	mtime  time.Time
	missed bool // a host the last sync could not start, retried whatever the log does
}

// newRelays is l's relay sources over the bus log, keeping their locks and
// cursors under cdir/relay. A fleet loop's c.reapEvery is forced to 0, yet the
// remote host has no other reaper, so it reaps on the default cadence instead.
func newRelays(l *loop, log, cdir string) *relays {
	t := l.o.relay
	reapEvery := time.Duration(l.c.reapEvery) * time.Second
	if l.repo != "" {
		reapEvery = defaultReapEvery * time.Second
	}
	if reapEvery != 0 && t.reapEvery != 0 {
		reapEvery = t.reapEvery
	}
	retry := time.Duration(l.c.retry) * time.Second
	if t.retry != 0 {
		retry = t.retry
	}
	heartbeat := defaultRelayHeartbeat
	if t.heartbeat != 0 {
		heartbeat = t.heartbeat
	}
	return &relays{
		out:         l.stdout,
		procs:       l.procs,
		log:         log,
		cdir:        cdir,
		crew:        l.c.crew,
		states:      l.c.statesText,
		repo:        l.repo,
		owner:       strconv.Itoa(os.Getpid()),
		retry:       retry,
		heartbeat:   heartbeat,
		reapEvery:   reapEvery,
		heartbeatMS: l.heartbeatMS(),
		now:         l.nowMS,
		hosts:       map[string]*relay{},
		stop:        make(chan struct{}),
	}
}

// start syncs now and then every interval until shutdown, on its own
// goroutine: the loop spends most of its time parked, and a new remote host
// must not wait out the park for its relay.
func (rs *relays) start(interval time.Duration) {
	rs.sync()
	rs.wg.Add(1)
	go func() {
		defer rs.wg.Done()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-rs.stop:
				return
			case <-t.C:
				rs.sync()
			}
		}
	}()
}

// sync starts a relay for each active remote host on the bus that has none yet,
// and stops the relay of a host that has gone inactive. The bus is append-only,
// so a log whose size and mtime have not moved is not read again, unless a host
// whose lock another loop held is waiting for a retry, or a relay has just
// observed a retiring status or ended.
func (rs *relays) sync() {
	st, err := os.Stat(rs.log)
	resync := rs.resync.Swap(false)
	if err != nil || !resync && !rs.missed && st.Size() == rs.size && st.ModTime().Equal(rs.mtime) {
		return
	}
	rs.size, rs.mtime, rs.missed = st.Size(), st.ModTime(), false
	events, _ := bus.ReadEventsTolerant(rs.log)
	layouts := remote.ActiveHosts(events, rs.crew, rs.readSeen())
	for h, r := range rs.hosts {
		switch {
		case r.finished.Load():
			delete(rs.hosts, h)
		case layouts[h] == 0 && !r.quitting:
			// Kept in hosts until it ends: its lock is still held, and a new relay
			// for the host would otherwise share it.
			r.quitting = true
			close(r.quit)
		}
	}
	hosts := make([]string, 0, len(layouts))
	for h := range layouts {
		hosts = append(hosts, h)
	}
	slices.Sort(hosts)
	for _, h := range hosts {
		if rs.hosts[h] != nil || !remote.HostNameRe.MatchString(h) {
			continue
		}
		dir := filepath.Join(rs.cdir, "relay")
		if os.MkdirAll(dir, 0o755) != nil {
			rs.missed = true
			continue
		}
		lockd := filepath.Join(dir, h+".lock.d")
		if !lock.Acquire(lockd, rs.owner) {
			rs.missed = true
			continue
		}
		r := &relay{
			rs:        rs,
			host:      h,
			crewScope: layouts[h] == 2,
			quit:      make(chan struct{}),
			lockd:     lockd,
			cursor:    filepath.Join(dir, h+".cursor"),
			sup:       &suppress{key: map[string]string{}, ts: map[string]int64{}},
			reapSup:   &suppress{key: map[string]string{}, ts: map[string]int64{}},
		}
		rs.hosts[h] = r
		rs.wg.Add(1)
		go r.run()
	}
}

// shutdown stops the syncs, kills every relay child's process group and waits
// for each relay to release its lock. A remote reap in flight is left to
// finish, as a local one is.
func (rs *relays) shutdown() {
	close(rs.stop)
	rs.wg.Wait()
}

// command is a child in its own process group, so killing the group also takes
// the ssh under remote-run, and the lane's own group signals never reach it.
func (rs *relays) command(args []string) *exec.Cmd {
	cmd := rs.procs.command(args)
	if rs.procs.dir != "" {
		cmd.Dir = rs.procs.dir
		cmd.Env = withoutGitDirs(os.Environ())
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

func (rs *relays) remoteArgs(host string, argv ...string) []string {
	return append([]string{"remote-run", "--host", host, "--env", "CREW_ID=" + rs.crew, "--", "crew"}, argv...)
}

// relay is one host's source. sup is its own goroutine's; reapSup belongs to
// the one reap allowed in flight.
type relay struct {
	rs   *relays
	host string
	// crewScope is a layout-2 host: its relay runs under the crew-scope request.
	crewScope bool
	// quit is closed by sync once the host has no session left to follow.
	// quitting is sync's own; finished is the relay's last word.
	quit     chan struct{}
	quitting bool
	finished atomic.Bool
	lockd    string
	cursor   string
	sup      *suppress
	reapSup  *suppress
	reaping  atomic.Bool
}

// relayArgs is the remote-run argv for the relay child. A crew-scope relay
// carries the origin host, read from the crew's meta at each start.
func (r *relay) relayArgs() ([]string, error) {
	rs := r.rs
	tail := []string{"relay", "--crew", rs.crew, "--since", r.readCursor(), "--states", relayStates(rs.states)}
	if !r.crewScope {
		return rs.remoteArgs(r.host, tail...), nil
	}
	m, err := bus.ReadMetaAt(rs.cdir, rs.crew)
	if err != nil {
		return nil, fmt.Errorf("crew %s meta: %w", rs.crew, err)
	}
	if m.HomeHost == "" {
		return nil, fmt.Errorf("crew %s has no readable home_host in its meta.json", rs.crew)
	}
	return append([]string{"remote-run", "--host", r.host, "--crew-scope",
		"--env", "CREW_ID=" + rs.crew, "--env", "DISPATCH_ORIGIN_HOST=" + m.HomeHost, "--", "crew"}, tail...), nil
}

func (r *relay) run() {
	defer r.rs.wg.Done()
	defer func() {
		r.finished.Store(true)
		r.rs.resync.Store(true)
	}()
	defer lock.Release(r.lockd)
	var reapTick <-chan time.Time
	if r.rs.reapEvery > 0 {
		t := time.NewTicker(r.rs.reapEvery)
		defer t.Stop()
		reapTick = t.C
	}
	for {
		rc, reason, stopped := r.connect(reapTick)
		if stopped {
			return
		}
		r.report("lost", int64(rc), "relay to "+r.host+" lost: "+reason)
		retry := time.NewTimer(r.rs.retry)
		select {
		case <-r.rs.stop:
			retry.Stop()
			return
		case <-r.quit:
			retry.Stop()
			return
		case <-retry.C:
		}
	}
}

// connect runs one relay child from the stored cursor until it exits, falls
// silent for watchdogBeats heartbeats, or the loop stops. It returns the
// child's status, why the link went, and whether the loop stopped it.
func (r *relay) connect(reapTick <-chan time.Time) (rc int, reason string, stopped bool) {
	args, err := r.relayArgs()
	if err != nil {
		return exitCantExec, err.Error(), false
	}
	cmd := r.rs.command(args)
	outR, outW, err := os.Pipe()
	if err != nil {
		return exitCantExec, err.Error(), false
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return exitCantExec, err.Error(), false
	}
	defer func() {
		_ = outR.Close()
		_ = errR.Close()
	}()
	cmd.Stdout, cmd.Stderr = outW, errW
	err = cmd.Start()
	_ = outW.Close()
	_ = errW.Close()
	if err != nil {
		return exitCantExec, err.Error(), false
	}
	pgid := cmd.Process.Pid

	lines := make(chan string)
	go scanLines(outR, lines)
	stderr := make(chan string, 1)
	go firstStderrLine(errR, stderr)
	exited := make(chan int, 1)
	go func() { exited <- waitStatus(cmd.Wait()) }()

	silence := watchdogBeats * r.rs.heartbeat
	watchdog := time.NewTimer(silence)
	defer watchdog.Stop()
	dog, stop, quit := watchdog.C, r.rs.stop, r.quit
	var drain <-chan time.Time
	killed := false
	kill := func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		if drain == nil {
			drain = time.After(relayDrain)
		}
	}
	for lines != nil || exited != nil {
		select {
		case line, ok := <-lines:
			if !ok {
				// Stdout gone is the link gone, whatever the child is still doing.
				lines = nil
				kill()
				continue
			}
			watchdog.Reset(silence)
			r.forward(line)
		case rc = <-exited:
			exited = nil
			// Sweeps whatever the child left in its group.
			kill()
		case <-dog:
			dog, killed = nil, true
			kill()
		case <-stop:
			stop, stopped = nil, true
			kill()
		case <-quit:
			quit, stopped = nil, true
			kill()
		case <-reapTick:
			r.reap()
		case <-drain:
			_ = outR.Close()
		}
	}
	if stopped {
		return rc, "", true
	}
	select {
	case reason = <-stderr:
	case <-time.After(relayDrain):
		_ = errR.Close()
		reason = <-stderr
	}
	switch {
	case killed:
		reason = "no line for " + silence.String()
	case reason == "":
		reason = fmt.Sprintf("exit %d", rc)
	}
	return rc, reason, false
}

func scanLines(r io.ReadCloser, lines chan<- string) {
	defer close(lines)
	defer func() { _ = r.Close() }()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxRelayLine)
	for sc.Scan() {
		lines <- sc.Text()
	}
}

// firstStderrLine reads the child's stderr to its end and keeps the first line,
// which is ssh's or remote-run's reason.
func firstStderrLine(r io.ReadCloser, first chan<- string) {
	sc := bufio.NewScanner(r)
	line := ""
	if sc.Scan() {
		line = sc.Text()
	}
	_, _ = io.Copy(io.Discard, r)
	first <- line
}

// forward passes one relayed batch through, tagged with the host (and the repo
// in a fleet loop), and only then stores its cursor. A heartbeat only fed the
// watchdog; a line that does not decode is reported and the cursor kept.
func (r *relay) forward(text string) {
	obj, err := decodeObject(text)
	if err == nil && scalarText(obj, "relay") == "heartbeat" {
		return
	}
	line, cursor, ok := r.label(text, obj, err)
	if !ok {
		r.report("line", 1, "relay from "+r.host+": undecodable line")
		return
	}
	if line != "" {
		if _, err := fmt.Fprintf(r.rs.out, "%s\n", line); err != nil {
			return
		}
	}
	r.rs.observe(r.host, text)
	r.writeCursor(cursor)
	if wantsReap(text) {
		r.reap()
	}
}

// label is the batch with host on it and on each event, and an id naming each
// event by its log offset on the remote when the remote stamped one (an older
// remote does not; its events pass through without an id). On a remote that
// predates offset stamping a row's own top-level "offset" is untrusted and is
// used as-is. Any id the remote sent is dropped. A "stream" key would
// make it read as one of the stream's own lines, so it is dropped, and repo is
// the loop's own label or nothing.
func (r *relay) label(text string, obj map[string]json.RawMessage, err error) (line, cursor string, ok bool) {
	if err != nil {
		return "", "", false
	}
	var b struct {
		Cursor json.Number      `json:"cursor"`
		Events []map[string]any `json:"events"`
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if dec.Decode(&b) != nil || !ascii.IsDigits(b.Cursor.String()) || b.Events == nil {
		return "", "", false
	}
	kept := b.Events[:0]
	for _, e := range b.Events {
		if e == nil {
			return "", "", false
		}
		if r.unasked(e) {
			continue
		}
		kept = append(kept, e)
		e["host"] = r.host
		delete(e, "id")
		if off, ok := e["offset"].(json.Number); ok && ascii.IsDigits(off.String()) {
			e["id"] = map[string]any{"host": r.host, "crew": r.rs.crew, "offset": off}
		}
	}
	if len(kept) == 0 && len(b.Events) > 0 {
		return "", b.Cursor.String(), true
	}
	b.Events = kept
	// An older remote crew prints its events unescaped.
	obj["events"] = json.RawMessage(encode(invisible.Value(b.Events)))
	obj["host"] = jsonString(r.host)
	delete(obj, "stream")
	delete(obj, "repo")
	if r.rs.repo != "" {
		obj["repo"] = jsonString(r.rs.repo)
	}
	return encode(obj), b.Cursor.String(), true
}

// report is an error line naming the host, one per cause per --heartbeat.
func (r *relay) report(kind string, rc int64, detail string) {
	r.reportWith(r.sup, kind, rc, detail)
}

func (r *relay) reportWith(sup *suppress, kind string, rc int64, detail string) {
	detail = invisible.Escape(detail)
	ts := r.rs.now()
	if !sup.repeat(kind, fmt.Sprintf("%d:%s", rc, digitsToN(detail)), ts, r.rs.heartbeatMS) {
		return
	}
	say(r.rs.out, "%s\n", encode(errorLine{
		Stream: "error",
		Crew:   r.rs.crew,
		Host:   r.host,
		RC:     rc,
		Detail: detail,
		TS:     ts,
		Repo:   r.rs.repo,
	}))
}

// reap runs the remote's own unmodified `crew reap` in the background, one at a
// time per host. Its group is its own, so the stream's exit never interrupts a
// removal on the remote.
func (r *relay) reap() {
	if r.rs.reapEvery == 0 || !r.reaping.CompareAndSwap(false, true) {
		return
	}
	cmd := r.rs.command(r.rs.remoteArgs(r.host, "reap", "--quiet"))
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = relayDrain
	go func() {
		defer r.reaping.Store(false)
		rc := waitStatus(cmd.Run())
		ts := r.rs.now()
		if text := strings.TrimRight(out.String(), "\n"); text != "" {
			say(r.rs.out, "%s\n", encode(reapLine{
				Stream: "reap",
				Crew:   r.rs.crew,
				Host:   r.host,
				Lines:  reapLines(text),
				TS:     ts,
			}))
		}
		if rc != 0 {
			first, _, _ := strings.Cut(errb.String(), "\n")
			r.reportWith(r.reapSup, "reap", int64(rc), "reap: "+first)
		}
	}()
}

func (r *relay) readCursor() string {
	if text := strings.TrimSpace(readFile(r.cursor)); ascii.IsDigits(text) {
		return text
	}
	return "0"
}

// writeCursor replaces the cursor file whole, so a crash never leaves a torn one.
func (r *relay) writeCursor(cursor string) { writeAtomic(r.cursor, cursor+"\n") }

// readSeen is every host's retiring statuses, as remote.ActiveHosts reads them:
// SeenKey(host, worker id or branch) to the local ts. A host's file has the one
// writer its host lock allows, so loops sharing the crew dir never overwrite
// each other's entries.
func (rs *relays) readSeen() map[string]int64 {
	seen := map[string]int64{}
	files, _ := filepath.Glob(filepath.Join(rs.cdir, "relay", "*"+retiredExt))
	for _, f := range files {
		host := strings.TrimSuffix(filepath.Base(f), retiredExt)
		var rec map[string]int64
		_ = json.Unmarshal([]byte(readFile(f)), &rec)
		for k, ts := range rec {
			seen[remote.SeenKey(host, k)] = ts
		}
	}
	return seen
}

// observe records the retiring statuses in one relayed batch from host, at the
// local time, under both the worker id and its branch (a dispatch row may name
// no worker id), and drops the worker's when a later status of it is not one.
// The record is stored before the batch's cursor, so a crash replays the batch
// rather than losing it.
func (rs *relays) observe(host, text string) {
	var b struct {
		Events []struct {
			From string          `json:"from"`
			Kind string          `json:"kind"`
			Body json.RawMessage `json:"body"`
		} `json:"events"`
	}
	if json.Unmarshal([]byte(text), &b) != nil {
		return
	}
	path := filepath.Join(rs.cdir, "relay", host+retiredExt)
	rec := map[string]int64{}
	_ = json.Unmarshal([]byte(readFile(path)), &rec)
	if rec == nil {
		rec = map[string]int64{}
	}
	changed := false
	for _, e := range b.Events {
		if e.Kind != string(bus.KindStatus) || !strings.HasPrefix(e.From, "worker:") {
			continue
		}
		var body struct {
			State string `json:"state"`
		}
		if json.Unmarshal(e.Body, &body) != nil {
			continue
		}
		if remote.Retiring(body.State) {
			// The local clock, the one a dispatch row's ts is on: the remote's may run ahead.
			rec[e.From], rec[remote.WorkerBranch(e.From)], changed = rs.now(), rs.now(), true
		} else if _, ok := rec[e.From]; ok {
			delete(rec, e.From)
			branch := remote.WorkerBranch(e.From)
			if !slices.ContainsFunc(slices.Collect(maps.Keys(rec)), func(k string) bool { return remote.SessionEpoch(k) >= 0 && remote.WorkerBranch(k) == branch }) {
				delete(rec, branch)
			}
			changed = true
		}
	}
	if !changed {
		return
	}
	pruneRetired(rec)
	if data, err := json.Marshal(rec); err == nil {
		writeAtomic(path, string(data)+"\n")
	}
	rs.resync.Store(true)
}

// writeAtomic replaces path whole, so a crash never leaves a torn file.
func writeAtomic(path, text string) {
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".")
	if err != nil {
		return
	}
	_, werr := f.WriteString(text)
	if cerr := f.Close(); werr != nil || cerr != nil || os.Rename(f.Name(), path) != nil {
		_ = os.Remove(f.Name())
	}
}

// relayStates is states plus the two a relay must carry for its stop: the
// retiring statuses, which a default states list leaves out.
func relayStates(states string) string {
	have := strings.Split(states, ",")
	for _, st := range []string{"reaped", "migrated"} {
		if !slices.Contains(have, st) {
			states += "," + st
		}
	}
	return strings.TrimPrefix(states, ",")
}

// unasked is a retiring status the relay asked its remote for only to stop on
// it, when the stream's own states leave it out: it is observed, not printed.
func (r *relay) unasked(e map[string]any) bool {
	if e["kind"] != string(bus.KindStatus) {
		return false
	}
	state := remote.StatusState(e)
	return remote.Retiring(state) && !slices.Contains(strings.Split(r.rs.states, ","), state)
}

// pruneRetired keeps, of each branch's worker entries, the newest session's: an
// older one can only be about a session a later one superseded. The branch
// entries stay, and so does a worker entry whose session id has no epoch.
func pruneRetired(rec map[string]int64) {
	newest := map[string]int64{}
	for key := range rec {
		if e := remote.SessionEpoch(key); e >= 0 {
			newest[remote.WorkerBranch(key)] = max(newest[remote.WorkerBranch(key)], e)
		}
	}
	for key := range rec {
		if e := remote.SessionEpoch(key); e >= 0 && e < newest[remote.WorkerBranch(key)] {
			delete(rec, key)
		}
	}
}
