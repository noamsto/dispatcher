package data

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/dash/internal/engines"
)

// Config resolves every source Collect calls: crew is the resolved argv
// prefix (["crew"], ["/path/crew"], or ["bash","-euo","pipefail","/path"])
// so Runner.Run's single-command-name signature still fits every
// resolution rule from crew.sh's own delegation.
type Config struct {
	Crew              []string
	DispatchConfigBin string
	RefreshBudget     string
	Git               string
	Now               int64
	// CrewID scopes the roster to one crew; CrewIDSource is "flag" or "env".
	CrewID       string
	CrewIDSource string
	// Super is true when the dash runs under CREW_SUPER.
	Super bool
	// Pane is the dash's own tmux pane ($TMUX_PANE), used to infer the scope.
	Pane string
	// Dirs caches crew where --dir lookups; nil disables caching.
	Dirs *CrewDirs
	// Pi locates pi session files and the model catalog; empty uses defaults.
	Pi PiPaths
	// SettingsCache and CrewList are process-lifetime mtime caches.
	// Nil leaves CollectSettings and crew crews on today's path.
	SettingsCache *SettingsCache
	CrewList      *CrewListCache
}

// SuperCrew reports whether the dash is scoped to the super agent's own crew:
// CREW_SUPER set and the crew taken from $CREW_ID, not a flag or a window probe.
func (c Config) SuperCrew() bool {
	return c.Super && c.CrewID != "" && c.CrewIDSource == "env"
}

// Collect runs every read-only source through r concurrently and folds the
// results into one Snapshot. A source failure degrades only its own pane —
// Collect itself never errors.
func Collect(ctx context.Context, r Runner, cfg Config) Snapshot {
	snap := Snapshot{Now: cfg.Now}
	var retro, ratings RunsSection
	var wg sync.WaitGroup
	for _, fn := range []func(){
		func() { snap.Settings = CollectSettings(ctx, r, cfg) },
		func() { snap.Budget = CollectBudget(ctx, r, cfg) },
		func() { retro = CollectRetro(ctx, r, cfg) },
		func() { ratings = CollectRatings(ctx, r, cfg) },
		func() { snap.Roster = CollectRoster(ctx, r, cfg) },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	wg.Wait()
	snap.Runs = RunsSection{
		Retro:         retro.Retro,
		RetroError:    retro.RetroError,
		Ratings:       ratings.Ratings,
		RatingsGroups: ratings.RatingsGroups,
		RatingsError:  ratings.RatingsError,
	}
	EnrichPi(&snap, cfg.Pi)
	return snap
}

// CollectSources is Collect for the views that read only the settings and,
// with budget, the budget report: the other sources stay empty.
func CollectSources(ctx context.Context, r Runner, cfg Config, budget bool) Snapshot {
	snap := Snapshot{Now: cfg.Now}
	var wg sync.WaitGroup
	if budget {
		wg.Go(func() { snap.Budget = CollectBudget(ctx, r, cfg) })
	}
	snap.Settings = CollectSettings(ctx, r, cfg)
	wg.Wait()
	return snap
}

// sourceResult is run_src()'s {data, error, warnings} triple.
type sourceResult struct {
	Data     json.RawMessage
	Warnings []string
	Error    *string
}

// runSource runs one JSON-emitting source and classifies its result: rc 0
// with parseable JSON stdout is success (stderr lines become warnings);
// retro's "no events.jsonl at all" case (rc 0, empty stdout) reads as the
// empty report, not a failure; anything else degrades to {error: first
// stderr line or "exit <rc>"}.
func runSource(ctx context.Context, r Runner, cmdName string, args []string, retroEmptyOK bool) sourceResult {
	out, errb, err := r.Run(ctx, cmdName, args...)
	rc := exitCode(err)
	warnLines := splitNonEmpty(errb)
	trimmed := bytes.TrimSpace(out)
	if rc == 0 {
		if len(trimmed) > 0 && json.Valid(trimmed) {
			return sourceResult{Data: json.RawMessage(trimmed), Warnings: warnLines}
		}
		if retroEmptyOK && len(trimmed) == 0 {
			return sourceResult{Data: json.RawMessage(`{"tags":[],"unknown":[],"rows":[]}`), Warnings: warnLines}
		}
	}
	msg := "exit " + strconv.Itoa(rc)
	if len(warnLines) > 0 {
		msg = warnLines[0]
	}
	return sourceResult{Error: &msg}
}

func splitNonEmpty(b []byte) []string {
	out := []string{}
	for _, line := range strings.Split(string(b), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// sortedUnique matches jq's `unique`: sorted, deduplicated, never nil (so it
// marshals as [] rather than null).
func sortedUnique(lists ...[]string) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, l := range lists {
		for _, s := range l {
			if _, ok := seen[s]; !ok {
				seen[s] = struct{}{}
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

func CollectSettings(ctx context.Context, r Runner, cfg Config) (sec SettingsSection) {
	var prior []fileStamp
	var priorOK bool
	if cfg.SettingsCache != nil {
		if hit, ok := cfg.SettingsCache.Get(); ok {
			return hit
		}
		defer func() { cfg.SettingsCache.Put(sec, prior, priorOK) }()
	}
	var showOrigin, layersRes sourceResult
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		layersRes = runSource(ctx, r, cfg.DispatchConfigBin, []string{"--layers"}, false)
	}()
	showOrigin = runSource(ctx, r, cfg.DispatchConfigBin, []string{"--show-origin"}, false)
	wg.Wait()

	sec = SettingsSection{
		Warnings: sortedUnique(showOrigin.Warnings, layersRes.Warnings),
		Rows:     []SettingRow{},
	}
	if layersRes.Data != nil {
		var layers Layers
		if err := json.Unmarshal(layersRes.Data, &layers); err == nil {
			sec.Layers = &layers
			if stamps, ok := layerStamps(&layers); ok {
				prior, priorOK = stamps, true
			}
		} else {
			sec.Warnings = append(sec.Warnings, "layers: "+err.Error())
		}
	}
	if showOrigin.Error != nil {
		sec.Error = showOrigin.Error
		return sec
	}
	rows, err := settingsRows(showOrigin.Data)
	if err != nil {
		msg := err.Error()
		sec.Error = &msg
		return sec
	}
	sec.Rows = rows
	return sec
}

func CollectBudget(ctx context.Context, r Runner, cfg Config) BudgetSection {
	res := runSource(ctx, r, cfg.RefreshBudget, []string{"--report", "--json"}, false)
	sec := BudgetSection{Warnings: nonNil(res.Warnings), Error: res.Error}
	if res.Error != nil {
		return sec
	}
	var report BudgetReport
	if err := json.Unmarshal(res.Data, &report); err != nil {
		msg := err.Error()
		sec.Error = &msg
		return sec
	}
	sec.Report = &report
	return sec
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// CollectRetro fills only RunsSection.Retro/RetroError.
func CollectRetro(ctx context.Context, r Runner, cfg Config) RunsSection {
	var sec RunsSection

	retroRes := runSource(ctx, r, cfg.Crew[0], crewArgs(cfg, crewScopeArgs(cfg, "retro", "--report", "--json")...), true)
	sec.RetroError = retroRes.Error
	if retroRes.Error == nil {
		var rr RetroReport
		if err := json.Unmarshal(retroRes.Data, &rr); err != nil {
			msg := err.Error()
			sec.RetroError = &msg
		} else {
			if rr.Rows == nil {
				rr.Rows = []RetroRow{}
			}
			if rr.Unknown == nil {
				rr.Unknown = []string{}
			}
			for i := range rr.Rows {
				if rr.Rows[i].Notes == nil {
					rr.Rows[i].Notes = []Note{}
				}
			}
			sec.Retro = &rr
		}
	}

	return sec
}

// CollectRatings fills only RunsSection.Ratings/RatingsGroups/RatingsError.
func CollectRatings(ctx context.Context, r Runner, cfg Config) RunsSection {
	var sec RunsSection
	rateRes := runSource(ctx, r, cfg.Crew[0], crewArgs(cfg, crewScopeArgs(cfg, "rate", "--report", "--json")...), false)
	sec.RatingsError = rateRes.Error
	sec.Ratings = rateRes.Data
	sec.decodeRatings()
	return sec
}

// crewArgs builds the argv tail after cfg.Crew[0] — the rest of the
// resolved crew invocation prefix, then the subcommand and its own args.
func crewArgs(cfg Config, subArgs ...string) []string {
	out := make([]string, 0, len(cfg.Crew)-1+len(subArgs))
	out = append(out, cfg.Crew[1:]...)
	out = append(out, subArgs...)
	return out
}

// stampSince fills Since on every here-dispatcher from its crew pid file, which
// crew register and adopt rewrite on each (re)launch. crewsDir is the resolved
// layout-1 crews directory ("" when unresolvable), shared with crewEngine.
func stampSince(ctx context.Context, r Runner, cfg Config, ids []string, locs map[string]*DispatcherLoc, crewsDir string) {
	for _, id := range ids {
		if locs[id].Where != "here" {
			continue
		}
		locs[id].Since = crewPidSince(ctx, r, cfg, crewsDir, "/", id)
		locs[id].PID, locs[id].Pane, locs[id].Alive = crewRegistration(ctx, r, cfg, crewsDir, id)
	}
}

// crewPidSince stats the layout-1 pid file under crewsDir (skipped when
// empty), then on a miss asks crew where, run from repoDir, for the crew dir.
func crewPidSince(ctx context.Context, r Runner, cfg Config, crewsDir, repoDir, id string) *int64 {
	if crewsDir != "" {
		if since := pidSince(crewsDir, id); since != nil {
			return since
		}
	}
	dir, err := cfg.Dirs.Resolve(ctx, r, cfg, repoDir, id)
	if err != nil {
		return nil
	}
	return pidSince(filepath.Dir(dir), filepath.Base(dir))
}

// crewRegistration reads the pid and pane files `crew register` wrote, from
// the same dir crewPidSince stats, and probes the pid. Each result is nil when
// its source is missing or unreadable.
func crewRegistration(ctx context.Context, r Runner, cfg Config, crewsDir, id string) (pid *int, pane *string, alive *bool) {
	dir := ""
	if crewsDir != "" {
		if _, err := os.Stat(filepath.Join(crewsDir, id, "pid")); err == nil {
			dir = filepath.Join(crewsDir, id)
		}
	}
	if dir == "" {
		d, err := cfg.Dirs.Resolve(ctx, r, cfg, "/", id)
		if err != nil {
			return nil, nil, nil
		}
		dir = d
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
			pid = &n
			a := pidAlive(n)
			alive = &a
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pane")); err == nil {
		if p := strings.TrimSpace(string(b)); p != "" {
			pane = &p
		}
	}
	return pid, pane, alive
}

// pidAlive is a signal-0 probe: EPERM still means the process exists.
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// pidSince is the mtime of a crew's pid file in unix seconds, nil when unreadable.
func pidSince(crewsDir, id string) *int64 {
	fi, err := os.Stat(filepath.Join(crewsDir, id, "pid"))
	if err != nil {
		return nil
	}
	since := fi.ModTime().Unix()
	return &since
}

// parkLaneEngines are the dispatcher engines that park on a blocking
// `crew watch` instead of arming a `crew stream` lane (DISPATCHER_PROTOCOL:
// "codex / pi — blocking park", "grok — background park"). Their crews'
// lanes are legitimately never taken, so a dead lane probe on a live one
// reads as `parked`, not `dead`.
var parkLaneEngines = []string{"codex", "grok", "pi"}

func parkLaneEngine(engine string) bool {
	return slices.Contains(parkLaneEngines, engines.Canonical(engine))
}

// crewEngine reads the dispatcher engine `crew register` recorded beside the
// pid file: the layout-1 crew dirs under crewsDir first, then on a miss the
// cached `crew where --dir` answer (the same resolution as crewPidSince).
// "" when no engine was recorded or nothing could be read — never guessed
// from process names.
func crewEngine(ctx context.Context, r Runner, cfg Config, crewsDir, id string) string {
	if engine := engineFile(crewsDir, id); engine != "" {
		return engine
	}
	dir, err := cfg.Dirs.Resolve(ctx, r, cfg, "/", id)
	if err != nil {
		return ""
	}
	return engineFile(filepath.Dir(dir), filepath.Base(dir))
}

func engineFile(crewsDir, id string) string {
	if crewsDir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(crewsDir, id, "engine"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// CollectRoster re-runs only the roster sources (crew crews / roster / hold
// list) — the re-collect a live bus-change triggers, without touching
// settings/budget/runs. It returns the final section, after remote rows merge.
func CollectRoster(ctx context.Context, r Runner, cfg Config) RosterSection {
	return CollectRosterStream(ctx, r, cfg, nil)
}

// CollectRosterStream lists crews and resolves scope the same way CollectRoster
// does. It emits the here rows from `crew roster --live`, then the local
// `crew roster <id> --peers` merge. foreignCrews runs alongside that peer
// call; foreign rows are appended to the returned section and are not emitted.
// A nil emit skips both sections. Local workers stay if the peer command fails
// or ctx ends. A workers error from that call does not replace a local roster
// that loaded.
func CollectRosterStream(ctx context.Context, r Runner, cfg Config, emit func(RosterSection)) RosterSection {
	var out, errb []byte
	var err error
	fromCache := false
	if cfg.CrewList != nil {
		if cached, ok := cfg.CrewList.Get(); ok {
			out = cached
			fromCache = true
		}
	}
	if !fromCache {
		out, errb, err = r.Run(ctx, cfg.Crew[0], crewArgs(cfg, "crews")...)
		rc := exitCode(err)
		if rc != 0 {
			msg := firstLineOrExit(errb, rc)
			sc := explicitScope(cfg)
			if sc.Crew == "" {
				sc.Source = "none"
			} else {
				sc.Known = true
			}
			return RosterSection{Crews: []RosterCrew{}, Error: &msg, Scope: sc}
		}
	}

	rows := parseCrewRows(out)
	sc := resolveScope(ctx, r, cfg, rows)
	localIDs, locs := localRosterIDs(rows, sc)
	crewsDir := rosterCrewsDir(ctx, r, cfg, localIDs, locs)
	if !fromCache && cfg.CrewList != nil && crewsDir != "" {
		cfg.CrewList.Put(ctx, r, cfg, out, crewsDir, localIDs, locs)
	}
	stampSince(ctx, r, cfg, localIDs, locs, crewsDir)

	localCrews, localPeerRows := collectCrews(ctx, r, cfg, localIDs, locs, crewsDir, liveRosterArgs)
	// --live rows carry a live bool that roster --peers does not. Drop it
	// before anyone paints the section, so WorkerRowOf stays on today's shape.
	dropLiveKeys(localCrews)
	if emit != nil {
		emit(rosterSection(localCrews, localPeerRows, nil, sc))
	}

	var candidates []crewRow
	for _, row := range rows {
		if row.alive != "yes" && row.workers > 0 && (sc.Crew == "" || row.id == sc.Crew) {
			candidates = append(candidates, row)
		}
	}
	type foreignResult struct {
		elsewhere map[string]*DispatcherLoc
		err       *string
	}
	foreignDone := make(chan foreignResult, 1)
	go func() {
		elsewhere, foreignErr := foreignCrews(ctx, r, cfg, candidates)
		foreignDone <- foreignResult{elsewhere, foreignErr}
	}()

	peerCrews, peerRows := collectCrews(ctx, r, cfg, localIDs, locs, crewsDir, peersRosterArgs)
	crews, mergedPeers := mergeRemoteRoster(localCrews, peerCrews, peerRows)
	if emit != nil {
		emit(rosterSection(crews, mergedPeers, nil, sc))
	}

	fr := <-foreignDone
	ids, finalLocs := finalRosterIDs(rows, sc, locs, fr.elsewhere)
	localSet := map[string]bool{}
	for _, id := range localIDs {
		localSet[id] = true
	}
	var foreignIDs []string
	foreignLocs := map[string]*DispatcherLoc{}
	for _, id := range ids {
		if localSet[id] {
			continue
		}
		foreignIDs = append(foreignIDs, id)
		foreignLocs[id] = finalLocs[id]
	}
	fCrews, fPeers := collectCrews(ctx, r, cfg, foreignIDs, foreignLocs, crewsDir, peersRosterArgs)

	// Copy before appending: the peers emit holds the local slice.
	outCrews := make([]RosterCrew, len(crews), len(crews)+len(fCrews))
	copy(outCrews, crews)
	for i := range outCrews {
		if loc := finalLocs[outCrews[i].ID]; loc != nil && loc.Where == "elsewhere" {
			outCrews[i].Dispatcher = loc
		}
	}
	outPeers := make([][]map[string]any, len(mergedPeers), len(mergedPeers)+len(fPeers))
	copy(outPeers, mergedPeers)
	seen := map[string]bool{}
	for _, c := range localCrews {
		for _, w := range c.Workers {
			seen[crewBranchKey(c.ID, branchOf(w))] = true
		}
	}
	for i, rc := range fCrews {
		outCrews = append(outCrews, rc)
		outPeers = append(outPeers, rowsNotSeen(fPeers[i], seen))
	}
	return rosterSection(outCrews, outPeers, fr.err, sc)
}

// localRosterIDs is the here half, known before foreignCrews. A scoped dash
// lists that crew (here when it is alive, otherwise none). An unscoped dash
// lists alive==yes rows.
func localRosterIDs(rows []crewRow, sc Scope) ([]string, map[string]*DispatcherLoc) {
	locs := map[string]*DispatcherLoc{}
	if sc.Crew != "" {
		locs[sc.Crew] = &DispatcherLoc{Where: "none"}
		for _, row := range rows {
			if row.id == sc.Crew && row.alive == "yes" {
				locs[sc.Crew] = &DispatcherLoc{Where: "here"}
			}
		}
		return []string{sc.Crew}, locs
	}
	var ids []string
	for _, row := range rows {
		if row.alive == "yes" {
			ids = append(ids, row.id)
			locs[row.id] = &DispatcherLoc{Where: "here"}
		}
	}
	return ids, locs
}

// finalRosterIDs is the here-versus-elsewhere choice CollectRoster used to
// make before any roster call. Here locs keep the pointers stampSince filled.
func finalRosterIDs(rows []crewRow, sc Scope, here, elsewhere map[string]*DispatcherLoc) ([]string, map[string]*DispatcherLoc) {
	locs := map[string]*DispatcherLoc{}
	if sc.Crew != "" {
		locs[sc.Crew] = here[sc.Crew]
		if loc, ok := elsewhere[sc.Crew]; ok {
			locs[sc.Crew] = loc
		}
		return []string{sc.Crew}, locs
	}
	var ids []string
	for _, row := range rows {
		if row.alive == "yes" {
			ids = append(ids, row.id)
			locs[row.id] = here[row.id]
		} else if loc, ok := elsewhere[row.id]; ok {
			ids = append(ids, row.id)
			locs[row.id] = loc
		}
	}
	return ids, locs
}

func rosterCrewsDir(ctx context.Context, r Runner, cfg Config, ids []string, locs map[string]*DispatcherLoc) string {
	if !slices.ContainsFunc(ids, func(id string) bool { return locs[id].Where == "here" }) {
		return ""
	}
	events, err := EventsPath(ctx, r, cfg.Git)
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(events), "crews")
}

// liveRosterArgs is flag then id: the roster parser takes --live before the
// positional crew, and that is the argv key "crew roster --live <id>".
func liveRosterArgs(id string) []string { return []string{"roster", "--live", id} }

func peersRosterArgs(id string) []string { return []string{"roster", id, "--peers"} }

func dropLiveKeys(crews []RosterCrew) {
	for _, c := range crews {
		for _, w := range c.Workers {
			delete(w, "live")
		}
	}
}

func collectCrews(ctx context.Context, r Runner, cfg Config, ids []string, locs map[string]*DispatcherLoc, crewsDir string, rosterArgs func(string) []string) ([]RosterCrew, [][]map[string]any) {
	crews := make([]RosterCrew, len(ids))
	peerRows := make([][]map[string]any, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			crews[i], peerRows[i] = collectCrew(ctx, r, cfg, id, locs[id], crewsDir, rosterArgs(id))
		}()
	}
	wg.Wait()
	return crews, peerRows
}

func rosterSection(crews []RosterCrew, peerRows [][]map[string]any, foreignErr *string, sc Scope) RosterSection {
	peers := mergePeers(peerRows)
	if sc.Crew != "" {
		peers = slices.DeleteFunc(peers, func(row map[string]any) bool {
			crew, _ := row["crew_id"].(string)
			return crew != sc.Crew
		})
	}
	sc.Crews = len(crews)
	return RosterSection{Crews: crews, Peers: peers, ForeignError: foreignErr, Scope: sc}
}

// mergeRemoteRoster appends remote and peer rows whose crew id and branch are
// not already in the local set. A failed peer roster keeps workers that
// loaded and does not set WorkersError when the local roster succeeded.
// Holds and queued are copied only when that remote fetch succeeded.
func mergeRemoteRoster(local, remote []RosterCrew, remotePeers [][]map[string]any) ([]RosterCrew, [][]map[string]any) {
	byID := map[string]RosterCrew{}
	seen := map[string]bool{}
	for _, c := range local {
		byID[c.ID] = c
		for _, w := range c.Workers {
			seen[crewBranchKey(c.ID, branchOf(w))] = true
		}
	}
	crews := make([]RosterCrew, len(remote))
	peerRows := make([][]map[string]any, len(remote))
	for i, rc := range remote {
		prev, ok := byID[rc.ID]
		if !ok {
			crews[i] = rc
		} else if rc.WorkersError != nil {
			if prev.WorkersError != nil {
				prev.WorkersError = rc.WorkersError
			}
			if rc.HoldsError == nil {
				prev.Holds, prev.HoldsError = rc.Holds, rc.HoldsError
			}
			if rc.QueuedError == nil {
				prev.Queued, prev.QueuedError = rc.Queued, rc.QueuedError
			}
			if rc.Lane != nil {
				prev.Lane = rc.Lane
			}
			prev.Dispatcher = rc.Dispatcher
			crews[i] = prev
		} else {
			workers := append([]map[string]any{}, prev.Workers...)
			for _, w := range rc.Workers {
				if seen[crewBranchKey(rc.ID, branchOf(w))] {
					continue
				}
				workers = append(workers, w)
			}
			prev.Workers = workers
			prev.WorkersError = nil
			prev.Holds, prev.HoldsError = rc.Holds, rc.HoldsError
			prev.Queued, prev.QueuedError = rc.Queued, rc.QueuedError
			prev.Lane, prev.Dispatcher = rc.Lane, rc.Dispatcher
			crews[i] = prev
		}
		peerRows[i] = rowsNotSeen(remotePeers[i], seen)
	}
	return crews, peerRows
}

func branchOf(row map[string]any) string {
	b, _ := row["branch"].(string)
	return b
}

func crewBranchKey(crew, branch string) string {
	return crew + "\x00" + branch
}

func rowsNotSeen(rows []map[string]any, seen map[string]bool) []map[string]any {
	var out []map[string]any
	for _, row := range rows {
		crew, _ := row["crew_id"].(string)
		if seen[crewBranchKey(crew, branchOf(row))] {
			continue
		}
		out = append(out, row)
	}
	return out
}

// fleetStatusTimeout bounds the fleet-status lookup so a stuck call cannot
// stall every roster refresh.
var fleetStatusTimeout = 10 * time.Second

// foreignMaxAge is the cache age in seconds foreignCrews accepts from fleet status.
const foreignMaxAge = 60

// foreignCrews finds the candidates whose dispatcher is live in another repo's
// bus: crews with workers on this bus but no live pid here, not homed here,
// that `crew fleet status` lists under a repo with a live dispatcher. Either
// lookup failing drops the candidates and returns the reason.
func foreignCrews(ctx context.Context, r Runner, cfg Config, candidates []crewRow) (map[string]*DispatcherLoc, *string) {
	if len(candidates) == 0 {
		return nil, nil
	}
	out, errb, err := r.Run(ctx, cfg.Crew[0], crewArgs(cfg, "crews", "--home")...)
	if rc := exitCode(err); rc != 0 {
		msg := "foreign crews: " + firstLineOrExit(errb, rc)
		return nil, &msg
	}
	homed := map[string]bool{}
	for _, row := range parseCrewRows(out) {
		homed[row.id] = true
	}
	var pending []string
	for _, c := range candidates {
		if !homed[c.id] {
			pending = append(pending, c.id)
		}
	}
	if len(pending) == 0 {
		return nil, nil
	}
	fleetCtx, cancel := context.WithTimeout(ctx, fleetStatusTimeout)
	defer cancel()
	st, errMsg := CollectFleetStatus(fleetCtx, r, cfg, foreignMaxAge)
	if errMsg != nil {
		msg := "foreign crews: " + *errMsg
		if ctx.Err() == nil && errors.Is(fleetCtx.Err(), context.DeadlineExceeded) {
			msg = "foreign crews: timed out after " + fleetStatusTimeout.String()
		}
		return nil, &msg
	}
	found := map[string]*DispatcherLoc{}
	for _, repo := range st.Repos {
		for _, c := range repo.Crews {
			if _, done := found[c.CrewID]; done || c.Dispatcher.State != "live" || !slices.Contains(pending, c.CrewID) {
				continue
			}
			found[c.CrewID] = &DispatcherLoc{Where: "elsewhere", Repo: &repo.Repo, Common: &repo.Common}
		}
	}
	return found, nil
}

// mergePeers dedupes peer rows (every crew's roster repeats them) by
// host|crew_id|branch, ordered by host, crew_id, branch.
func mergePeers(perCrew [][]map[string]any) []map[string]any {
	seen := map[string]bool{}
	var out []map[string]any
	for _, rows := range perCrew {
		for _, row := range rows {
			key := peerKey(row)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, row)
		}
	}
	slices.SortStableFunc(out, func(a, b map[string]any) int {
		return strings.Compare(peerKey(a), peerKey(b))
	})
	return out
}

func peerKey(row map[string]any) string {
	host, _ := row["host"].(string)
	crew, _ := row["crew_id"].(string)
	branch, _ := row["branch"].(string)
	return host + "|" + crew + "|" + branch
}

// collectCrew runs one crew's roster, hold list and lane probe concurrently.
// The roster's peer rows come back separately from the crew's own workers.
// A crew whose dispatcher lives elsewhere skips the lane probe: this bus has no
// pid for it, so the probe would read a false dead lane — that gate is also
// the dispatcher-liveness precondition of the parked mapping in probeLane.
func collectCrew(ctx context.Context, r Runner, cfg Config, id string, loc *DispatcherLoc, crewsDir string, rosterArgs []string) (RosterCrew, []map[string]any) {
	var holds []map[string]any
	var hErr, qErr *string
	var queued []QueuedTask
	var lane *LaneStatus
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		holds, hErr = fetchRosterList(ctx, r, cfg, crewArgs(cfg, "hold", "list", "--crew", id, "--json"))
	}()
	go func() {
		defer wg.Done()
		queued, qErr = fetchQueued(ctx, r, cfg, id)
	}()
	if loc.Where == "here" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lane = probeLane(ctx, r, cfg, id, crewsDir)
		}()
	}
	rows, wErr := fetchRosterList(ctx, r, cfg, crewArgs(cfg, rosterArgs...))
	wg.Wait()
	stampRepo(ctx, r, cfg, id, crewsDir, rows)

	workers := []map[string]any{}
	var peers []map[string]any
	for _, w := range rows {
		if ts, ok := w["ts"].(float64); ok {
			w["age_s"] = cfg.Now - int64(math.Floor(ts/1000))
		}
		if isPeer, _ := w["peer"].(bool); isPeer {
			peers = append(peers, w)
			continue
		}
		workers = append(workers, w)
	}
	if holds == nil {
		holds = []map[string]any{}
	}
	if queued == nil {
		queued = []QueuedTask{}
	}
	return RosterCrew{ID: id, Workers: workers, Holds: holds, WorkersError: wErr, HoldsError: hErr, Queued: queued, QueuedError: qErr, Lane: lane, Dispatcher: loc}, peers
}

// stampRepo sets repo on each worker row without one to the repo of the
// branch's latest dispatch in the crew's log: a crew spans repos and the
// roster fold does not carry the repo. Only a layout-2 crew has a log of its
// own: a layout-1 crew shares its repo's log, so scanning it per crew each tick
// would be N full scans.
func stampRepo(ctx context.Context, r Runner, cfg Config, id, crewsDir string, rows []map[string]any) {
	if len(rows) == 0 {
		return
	}
	if crewsDir != "" {
		if _, err := os.Stat(filepath.Join(crewsDir, id)); err == nil {
			return
		}
	}
	bus, err := ResolveCrewBus(ctx, r, cfg, id)
	if err != nil || bus.Layout != 2 || bus.Log == "" {
		return
	}
	repos := dispatchRepos(bus.Log, id)
	for _, w := range rows {
		branch, _ := w["branch"].(string)
		if _, has := w["repo"]; !has && repos[branch] != "" {
			w["repo"] = repos[branch]
		}
	}
}

// probeLane reads `crew stream --crew <id> --status`. The command exits 2 for
// a dead lane, so the state is taken from stdout whenever it parses,
// regardless of the exit code. A dead lane whose dispatcher recorded a
// park-lane engine collects as `parked`: this probe only runs for a
// live local dispatcher (see collectCrew), so the engine file — never a
// process-name guess — is the only extra evidence needed.
func probeLane(ctx context.Context, r Runner, cfg Config, id, crewsDir string) *LaneStatus {
	out, errb, err := r.Run(ctx, cfg.Crew[0], crewArgs(cfg, "stream", "--crew", id, "--status")...)
	var parsed struct {
		State string `json:"state"`
	}
	if json.Unmarshal(out, &parsed) == nil && parsed.State != "" {
		if parsed.State == "dead" && parkLaneEngine(crewEngine(ctx, r, cfg, crewsDir, id)) {
			return &LaneStatus{State: "parked"}
		}
		return &LaneStatus{State: parsed.State}
	}
	msg := firstLineOrExit(errb, exitCode(err))
	return &LaneStatus{State: "unknown", Error: &msg}
}

// fetchRosterList runs one per-crew roster/hold source and classifies it the
// same way runSource does: rc != 0 or unparseable JSON is a failure
// (nil, error message); the parsed rows otherwise.
func fetchRosterList(ctx context.Context, r Runner, cfg Config, args []string) ([]map[string]any, *string) {
	out, errb, err := r.Run(ctx, cfg.Crew[0], args...)
	rc := exitCode(err)
	if rc != 0 {
		msg := firstLineOrExit(errb, rc)
		return nil, &msg
	}
	var parsed []map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		msg := err.Error()
		return nil, &msg
	}
	return parsed, nil
}

// fetchQueued reads one crew's `crew queue list --json`, classified like
// fetchRosterList.
func fetchQueued(ctx context.Context, r Runner, cfg Config, id string) ([]QueuedTask, *string) {
	out, errb, err := r.Run(ctx, cfg.Crew[0], crewArgs(cfg, "queue", "list", "--crew", id, "--json")...)
	if rc := exitCode(err); rc != 0 {
		msg := firstLineOrExit(errb, rc)
		return nil, &msg
	}
	var parsed []QueuedTask
	if err := json.Unmarshal(out, &parsed); err != nil {
		msg := err.Error()
		return nil, &msg
	}
	return parsed, nil
}

// firstLineOrExit mirrors `${first_err:-exit $rc}` over `head -n1`: the
// first line of stderr, or "exit <rc>" when that line is empty (blank or no
// stderr at all).
func firstLineOrExit(errb []byte, rc int) string {
	first, _, _ := strings.Cut(string(errb), "\n")
	if first == "" {
		return "exit " + strconv.Itoa(rc)
	}
	return first
}

// crewRow is one `crew crews` TSV row.
type crewRow struct {
	id      string
	workers int
	alive   string
}

// parseCrewRows parses `crew crews`' TSV (header + crew_id/last/first/
// workers/pid/alive rows) in order.
func parseCrewRows(out []byte) []crewRow {
	var rows []crewRow
	for i, line := range strings.Split(string(out), "\n") {
		if i == 0 || line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 6 {
			continue
		}
		workers, _ := strconv.Atoi(fields[3])
		rows = append(rows, crewRow{id: fields[0], workers: workers, alive: fields[5]})
	}
	return rows
}

// crewScopeArgs appends --crew <id> when the dash is scoped to a crew: a
// layout-2 crew has no home repo, so the report verbs need the id to resolve
// its log and repos outside a git checkout.
func crewScopeArgs(cfg Config, args ...string) []string {
	if cfg.CrewID == "" {
		return args
	}
	return append(args, "--crew", cfg.CrewID)
}
