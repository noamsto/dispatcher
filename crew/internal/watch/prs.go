package watch

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

// PRFollow is the PR follow's seam. A nil field is prmon's default; GH nil is
// gh.Exec{}, and a zero RetryEvery is prmon.ScanEvery.
type PRFollow struct {
	GH                 gh.Client
	Origin             func(common string) string
	Subscribe          func(ctx context.Context) prmon.Subscriber
	ScanTick, PollTick <-chan time.Time
	RetryEvery         time.Duration
}

// followPRs reports whether this park follows the crew's PRs. A stream-spawned
// inner watch (CREW_WATCH_PARENT set) never does: its stream already runs one.
func followPRs(req Request, getenv func(string) string) bool {
	return !req.NoPRs && getenv("CREW_WATCH_PARENT") == ""
}

// lockedWriter serializes the park's writes with the follow's reports.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// startPRs runs the crew's PR monitor in the background; stop cancels it and
// waits for it to return. Each distinct report reaches stderr once.
func startPRs(cdir, crew, log string, paths bus.Paths, o PRFollow, now func() int64, stderr io.Writer) (stop func()) {
	if paths.State == "" {
		return func() {}
	}
	client := o.GH
	if client == nil {
		client = gh.Exec{}
	}
	retry := o.RetryEvery
	if retry == 0 {
		retry = prmon.ScanEvery
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	opts := prmon.Options{
		Crew:           crew,
		Log:            log,
		StateFile:      filepath.Join(cdir, "prmon.json"),
		StateRoot:      paths.State,
		FallbackCommon: paths.Common,
		GH:             &gh.Backoff{Client: client, Now: time.Now, Unknown: 5 * time.Minute},
		Origin:         o.Origin,
		Subscribe:      o.Subscribe,
		ScanTick:       o.ScanTick,
		PollTick:       o.PollTick,
		Now:            now,
		Report: func(cause, detail string) {
			key := cause + "\x00" + detail
			mu.Lock()
			fresh := !seen[key]
			seen[key] = true
			mu.Unlock()
			if fresh {
				say(stderr, "%s\n", reportLine(detail))
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		prmon.RunLocked(ctx, opts, filepath.Join(cdir, "prmon.lock.d"), strconv.Itoa(os.Getpid()), retry)
	})
	return func() {
		cancel()
		wg.Wait()
	}
}

// reportLine renders a report as one stderr line. The detail can carry bus- or
// GitHub-sourced text that reaches the dispatcher model, so line breaks, other
// control characters and hidden code points are made visible.
func reportLine(detail string) string {
	detail = strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(detail)
	detail = invisible.Escape(detail)
	var b strings.Builder
	for _, r := range detail {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			fmt.Fprintf(&b, `\x%02x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return "crew: watch: " + b.String()
}
