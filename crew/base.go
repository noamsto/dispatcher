package main

import (
	"context"
	"io"

	"github.com/noamsto/dispatcher/crew/internal/base"
)

func runBase(ctx context.Context, c baseCmd, cwd string, stdout, stderr io.Writer) int {
	r, err := base.Resolve(ctx, base.Options{Dir: cwd})
	if err != nil {
		say(stderr, "%s\n", err)
		return exitFailure
	}
	switch {
	case c.Ref:
		say(stdout, "%s\n", r.Ref)
	case c.SHA:
		say(stdout, "%s\n", r.SHA)
	default:
		say(stdout, "base_ref=%s\nbase=%s\n", r.Ref, r.SHA)
	}
	return 0
}
