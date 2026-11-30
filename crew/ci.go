package main

import (
	"context"
	"io"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/ciwait"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
)

// runCIWait parses the durations itself: kong binds them as strings so a bad
// one is this command's refusal, not a grammar failure.
func runCIWait(ctx context.Context, c ciWaitCmd, cwd string, stdout, stderr io.Writer) int {
	req := ciwait.Request{PR: c.PR, Repo: str(c.Repo), Head: str(c.Head), Ignore: c.Ignore, Timeout: ciwait.DefaultTimeout, Interval: ciwait.DefaultInterval}
	for _, d := range []struct {
		name string
		v    *string
		to   *time.Duration
	}{{"--timeout", c.Timeout, &req.Timeout}, {"--interval", c.Interval, &req.Interval}} {
		if d.v == nil {
			continue
		}
		v, err := time.ParseDuration(*d.v)
		if err != nil || v <= 0 {
			say(stderr, "crew: ci wait: %s needs a positive duration like 90s or 30m\n", d.name)
			return exitFailure
		}
		*d.to = v
	}
	return ciwait.Run(ctx, req, stdout, stderr, ciwait.Options{GH: gh.Exec{}, Git: git.Exec{}, Dir: cwd})
}
