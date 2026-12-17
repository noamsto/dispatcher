package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"os/user"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/budgetcap"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

// runBudgetCap runs `crew budget cap`: a listing, or a set/clear of one
// engine's (or agy pool's) dispatch ceiling.
func runBudgetCap(ctx context.Context, c budgetCapCmd, now time.Time, stdout, stderr io.Writer) int {
	path := budgetcap.Path(os.Getenv)
	if c.Target == "" || c.Target == "list" {
		if err := budgetcap.List(stdout, path, readStaticCeilings(ctx)); err != nil {
			say(stderr, "crew: budget: %v\n", err)
			return exitFailure
		}
		return 0
	}
	if err := budgetcap.Set(path, c.Target, c.Value, c.Pace, ownerName(), now); err != nil {
		say(stderr, "crew: budget: %v\n", err)
		return exitFailure
	}
	say(stdout, "budget cap %s: %s\n", c.Target, c.Value)
	return 0
}

func ownerName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

// readStaticCeilings is the settings' budgetCeilingPct; an unreadable
// settings resolver reads as none, since the listing is advisory.
func readStaticCeilings(ctx context.Context) map[string]int {
	out, err := exec.CommandContext(ctx, remote.ConfigBin()).Output()
	if err != nil {
		return nil
	}
	var s struct {
		Ceilings map[string]int `json:"budgetCeilingPct"`
	}
	if json.Unmarshal(out, &s) != nil {
		return nil
	}
	return s.Ceilings
}
