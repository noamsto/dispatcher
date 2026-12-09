package rosterrender

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/roster"
)

// passProbes is one pass's outside reads. The worktree list is shared because
// the fold re-reads it for every `exited` row, and `sync.OnceValues` memoizes the
// failure with the result, so `resolveExited` and the liveness rule see one probe
// outcome per pass.
//
// The tmux window list is the pass's too, so every repo shares one probe.
func (o Options) passProbes(ctx context.Context, common string, windows func() map[string]bool) (roster.Probes, roster.Liveness) {
	wt := sync.OnceValues(func() (string, error) {
		if common == "" {
			return "", nil
		}
		return git.Worktrees(ctx, o.Git, "", common)
	})
	return roster.Probes{Tmux: o.Probes.Tmux, Worktrees: wt},
		roster.Liveness{Windows: windows, Worktrees: wt}
}

type frame struct {
	b     tree
	slots slotState
	live  int64
	cards *busFold
}

// add sums the worker counts of another repo's legend.
func (l *legend) add(o legend) {
	l.working += o.working
	l.blocked += o.blocked
	l.prOpen += o.prOpen
	l.done += o.done
	l.failed += o.failed
	l.holds += o.holds
	l.queued += o.queued
}

// buildFrame reads every repo bus the crew has rows on into a frame without
// writing anything. The reads are fallible and the arrangement is not, so an
// error means nothing was drawn. A repo joined besides the local one that cannot
// be read keeps its last good result when the discovery record has one, and is
// skipped otherwise, with a note either way; the local one's failure fails the
// frame. The budget strip's engine readings are always resolved; the fleet
// budget only when withBudget is set (the map, a fresh process per selection,
// skips it).
func buildFrame(ctx context.Context, o Options, paths bus.Paths, cdir, crew string, localRoles []string, withBudget bool) (frame, error) {
	now := float64(o.wallSec())
	windows := sync.OnceValue(func() map[string]bool { return roster.Windows(ctx, o.Probes.Tmux) })
	panes := sync.OnceValue(func() string { return o.rolePanes(ctx) })

	var (
		ps     []planet
		lg     legend
		live   int64
		wants  []ciWant
		holds  []queuedHold
		queued []queuedTask
		cards  *busFold
	)
	for i, src := range o.sources(ctx, paths, crew) {
		roles := localRoles
		if i > 0 {
			roles = roleRows(panes(), src.paths.Dir, crew)
		}
		res, fold, err := o.sourcePlanets(ctx, src, crew, now, roles, windows)
		if err != nil && i == 0 {
			return frame{}, err
		}
		if i == 0 {
			cards = fold
		}
		if err != nil {
			last, ok := o.disc.recall(src.paths.Common)
			if !ok {
				say(o.Stderr, "crew: roster-render: %s: skipped (%s)\n", src.paths.Common, oneLine(err))
				continue
			}
			say(o.Stderr, "crew: roster-render: %s: skipped (%s); showing its last good frame\n", src.paths.Common, oneLine(err))
			res = last
			// A rediscovery may have renamed the lane since the frame was saved.
			for j := range res.planets {
				res.planets[j].repoLabel = src.lane
			}
			for j := range res.queued {
				res.queued[j].repoLabel = src.lane
			}
		} else if i > 0 {
			o.disc.remember(src.paths.Common, res)
		}
		for _, p := range res.planets {
			if p.class == classPROpen && src.slug != "" && prOf(p.prURL, src.slug) {
				wants = append(wants, ciWant{URL: p.prURL, Repo: src.slug})
			}
		}
		for j := range res.planets {
			res.planets[j].home = i == 0
		}
		ps = append(ps, res.planets...)
		lg.add(res.lg)
		live += res.live
		holds = append(holds, res.holds...)
		queued = append(queued, res.queued...)
	}
	at := o.Clock.Now()
	applyCI(ps, refreshCI(ctx, o.Gh, cdir, wants, at, o.Forged, o.Stderr), at)
	tally(ps, &lg)
	for _, p := range ps {
		if p.host == "" && (p.class == classWorking || p.class == classBlocked) {
			lg.weight += tierWeight(p.tier)
		}
	}
	lg.engines = o.engineReadings(now)
	if withBudget {
		lg.budget = o.disc.fleetBudget(ctx, at, o.Budget)
	}
	b, slots := buildTree(ps, holds, queued, loadSlots(filepath.Join(cdir, fileSlots)), lg, now)
	return frame{b: b, slots: slots, live: live, cards: cards}, nil
}

// engineReadings is the budget strip's quota windows: the cache's when a file is
// configured, otherwise every fixed engine as unknown.
func (o Options) engineReadings(now float64) []engineReading {
	if o.BudgetFile != "" {
		return readEngineWindows(o.BudgetFile, int64(now))
	}
	out := make([]engineReading, len(engines))
	for i, name := range engines {
		out[i] = engineReading{name: name}
	}
	return out
}

// sourcePlanets is one repo's planets, each carrying the repo it came from, with
// its legend counts and live count, and the bus fold they were built from.
func (o Options) sourcePlanets(ctx context.Context, src source, crew string, now float64, roles []string, windows func() map[string]bool) (sourceResult, *busFold, error) {
	rp, rule := o.passProbes(ctx, src.paths.Common, windows)
	m, fold, err := model(ctx, src.paths, crew, now, roles, rp, rule)
	if err != nil {
		return sourceResult{}, nil, err
	}
	live, err := liveCount(m)
	if err != nil {
		return sourceResult{}, nil, err
	}
	ps, lg := buildPlanets(m, now)
	for i := range ps {
		ps[i].repo, ps[i].repoLabel = src.paths.Common, src.lane
	}
	queued := buildQueued(m)
	for i := range queued {
		queued[i].repo, queued[i].repoLabel = src.paths.Common, src.lane
	}
	return sourceResult{planets: ps, lg: lg, live: live, holds: buildHolds(m), queued: queued}, fold, nil
}

// pass is `_rr_pass <crew> <cdir> <no_open> [role_rows]`: one render. Draw the
// tree when its svg changed, publish when written or when the
// recorded pane is not the one last published to, and return the live count and
// the real-clock ms at which the last one-shot animation drawn ends (0 when none).
// Only a pass with shots set marks them.
//
// The reads that build the picture are fallible and return before anything is
// written, so a malformed bus can never replace a good diagram. A refused `put`
// stops the publish and still returns the count, because an error here would
// freeze the daemon's quiet window.
func pass(ctx context.Context, o Options, paths bus.Paths, cdir, crew string, noOpen bool, roleRows []string) (int64, error) {
	live, _, _, err := passOrient(ctx, o, paths, cdir, crew, noOpen, roleRows, orientAuto, false)
	return live, err
}

// passOrient draws one pass. It also returns the bus fold the frame was built
// from, for the window cards, and the real-clock ms at which its last one-shot ends.
func passOrient(ctx context.Context, o Options, paths bus.Paths, cdir, crew string, noOpen bool, roleRows []string, orient orientation, shots bool) (live, redrawAt int64, fold *busFold, err error) {
	orient = resolveOrientation(ctx, o, cdir, orient)
	fr, err := buildFrame(ctx, o, paths, cdir, crew, roleRows, true)
	if err != nil {
		return 0, 0, nil, err
	}
	live = fr.live
	if shots {
		redrawAt = markShots(&fr.b, float64(o.Clock.RealMS()))
	}
	svg := renderTreeSVG(fr.b, layoutTreeFor(fr.b, orient), headerInfo{crew: crew}, selection{})

	t := target(paths.Common, crew, o.RosterDir, o.Clock.Now)
	pane := record(cdir, filePane)
	if !paneIDRe.MatchString(pane) {
		pane = ""
	}

	// A symlink never counts as the current diagram, so it falls through to the
	// write — which refuses it.
	prev, _ := os.ReadFile(filepath.Join(cdir, fileDrawn))
	if st, err := os.Lstat(t); err == nil && st.Mode().IsRegular() && string(prev) == svg {
		// Unchanged: publish only for a pane nobody has been published to yet.
		if pane != "" && pane != record(cdir, filePublished) {
			publish(ctx, o.Probes, cdir, t, pane, noOpen)
		}
		return live, redrawAt, fr.cards, nil
	}
	// A failed write while the last drawn diagram still holds a one-shot retries
	// in a second, so the effect does not replay on every viewer loop; otherwise
	// there is nothing stranded and no retry.
	retryAt := redrawAt
	if shots && strings.Contains(string(prev), `begin="-`) {
		retryAt = max(redrawAt, o.Clock.RealMS()+1000)
	}
	if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
		return live, retryAt, fr.cards, nil
	}
	if put(t, svg, o.Stderr) != nil ||
		put(filepath.Join(cdir, fileDrawn), svg, o.Stderr) != nil ||
		saveSlots(filepath.Join(cdir, fileSlots), fr.slots, o.Stderr) != nil {
		return live, retryAt, fr.cards, nil
	}
	dropLegacyLegend(t)
	if pane != "" {
		publish(ctx, o.Probes, cdir, t, pane, noOpen)
	}
	return live, redrawAt, fr.cards, nil
}

// cardsPass is a pass that only reads: the crew's own bus folded and checked for
// liveness, giving the live count and the fold the window cards come from. No
// forge, diagram or carousel is touched.
func (o Options) cardsPass(ctx context.Context, paths bus.Paths, crew string, roleRows []string) (int64, *busFold, error) {
	windows := sync.OnceValue(func() map[string]bool { return roster.Windows(ctx, o.Probes.Tmux) })
	res, fold, err := o.sourcePlanets(ctx, o.sources(ctx, paths, crew)[0], crew, float64(o.wallSec()), roleRows, windows)
	return res.live, fold, err
}

// dropLegacyLegend removes the `.legend.svg` key an earlier build left beside the
// diagram: the carousel watches that directory, so it would sit there frozen with
// the counts it last drew. Only a regular file goes.
func dropLegacyLegend(diagram string) {
	path := strings.TrimSuffix(diagram, ".svg") + ".legend.svg"
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
		_ = os.Remove(path)
	}
}

// busSize is the loop's `rr_size=0; [ ! -f "$log" ] || rr_size=$(wc -c <"$log")`:
// a bus that does not exist yet is a zero, not a missing signature part.
func busSize(paths bus.Paths, crew string) int64 {
	bc, err := paths.Crew(crew)
	if err != nil {
		return 0
	}
	st, err := os.Stat(bc.Log)
	if err != nil {
		return 0
	}
	return st.Size()
}

// loopSig is `rr_newsig="$rr_size|$(cat pane)|$rr_roles"`: the bus's size, the
// recorded pane and the role rows. A part of the diagram the bus never mentions
// — a role pane that started, a dispatcher pane that moved — changes it on its
// own, and the size catches everything the bus can say. Repos joined besides
// this one add their parts through joinedSig.
func loopSig(size int64, cdir string, roleRows []string) string {
	return fmt.Sprintf("%d|%s|%s", size, record(cdir, filePane), joinRows(roleRows))
}

func joinRows(rows []string) string {
	out := ""
	for i, r := range rows {
		if i > 0 {
			out += "\n"
		}
		out += r
	}
	return out
}
