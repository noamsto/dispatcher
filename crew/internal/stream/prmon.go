package stream

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

// prmonHooks are the PR monitor's seam, in Options so a test can supply it.
// A nil run is prmon.RunLocked on the crew's prmon.lock.d.
type prmonHooks struct {
	run func(ctx context.Context, o prmon.Options)
}

// prmonLink is the crew stream's PR monitor goroutine. The monitor reports
// failures through report, which writes only through the loop's line-locked
// emit; its suppress is its own because the loop's is not goroutine-safe.
type prmonLink struct {
	run    func(ctx context.Context, o prmon.Options)
	opts   prmon.Options
	cancel context.CancelFunc
	wg     sync.WaitGroup

	supMu sync.Mutex
	sup   *suppress
}

func newPRMonLink(l *loop, bc bus.Crew, paths bus.Paths) *prmonLink {
	run := l.o.prmon.run
	if run == nil {
		lockDir, owner := filepath.Join(l.cdir, "prmon.lock.d"), strconv.Itoa(os.Getpid())
		run = func(ctx context.Context, o prmon.Options) {
			prmon.RunLocked(ctx, o, lockDir, owner, prmon.ScanEvery)
		}
	}
	pl := &prmonLink{run: run, sup: &suppress{key: map[string]string{}, ts: map[string]int64{}}}
	pl.opts = prmon.Options{
		Crew:           l.c.crew,
		Log:            bc.Log,
		StateFile:      filepath.Join(l.cdir, "prmon.json"),
		StateRoot:      paths.State,
		FallbackCommon: paths.Common,
		GH:             gh.Exec{},
		Now:            l.o.Clock.RealMS,
		Report: func(cause, detail string) {
			ts := l.nowMS()
			key := cause
			if cause == "target" {
				key = detail
			}
			pl.supMu.Lock()
			fresh := pl.sup.repeat("prmon "+cause, key, ts, l.heartbeatMS())
			pl.supMu.Unlock()
			if !fresh {
				return
			}
			l.emit(errorLine{Stream: "error", Crew: l.c.crew, RC: 1, Detail: invisible.Escape(detail), TS: ts})
		},
	}
	return pl
}

func (pl *prmonLink) start() {
	ctx, cancel := context.WithCancel(context.Background())
	pl.cancel = cancel
	pl.wg.Go(func() { pl.run(ctx, pl.opts) })
}

// shutdown cancels the monitor and waits for it to return.
func (pl *prmonLink) shutdown() {
	pl.cancel()
	pl.wg.Wait()
}
