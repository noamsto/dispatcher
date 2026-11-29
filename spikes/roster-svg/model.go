package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
)

var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (s *Snapshot) validate() error {
	for _, w := range s.Workers {
		if !colorRe.MatchString(w.Color) {
			return fmt.Errorf("worker %q: bad color %q", w.Codename, w.Color)
		}
		if !slices.Contains(stateOrder, w.State) {
			return fmt.Errorf("worker %q: unknown state %q", w.Codename, w.State)
		}
		switch w.CI {
		case "", "pass", "fail", "pending", "run":
		default:
			return fmt.Errorf("worker %q: unknown ci %q", w.Codename, w.CI)
		}
	}
	return nil
}

// Snapshot is the roster data a diagram shows, shaped after `crew roster`.
type Snapshot struct {
	Crew    string       `json:"crew"`
	Strip   []StripEntry `json:"strip"`
	Budget  *Budget      `json:"budget,omitempty"`
	Workers []Worker     `json:"workers"`
	Holds   []Hold       `json:"holds,omitempty"`
	Queued  []Queued     `json:"queued,omitempty"`
}

// StripEntry is one engine quota window reading.
type StripEntry struct {
	Engine string  `json:"engine"`
	Window string  `json:"window"`
	Pct    float64 `json:"pct"`
}

// Budget is the crew's live weight against the fleet maximum.
type Budget struct {
	Weight int `json:"weight"`
	Max    int `json:"max"`
}

// Worker is one dispatched task. State is working|blocked|pr_open|failed|done;
// CI is pass|fail|pending or empty. ChangedAgoS is the seconds since the state
// last changed. Base is the parent branch of a stacked PR.
type Worker struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Codename    string `json:"codename"`
	Color       string `json:"color"`
	Issue       string `json:"issue"`
	Title       string `json:"title"`
	State       string `json:"state"`
	Tier        string `json:"tier"`
	Engine      string `json:"engine"`
	Model       string `json:"model"`
	Host        string `json:"host,omitempty"`
	Base        string `json:"base,omitempty"`
	CI          string `json:"ci,omitempty"`
	Rounds      int    `json:"rounds,omitempty"`
	Activity    string `json:"activity,omitempty"`
	ChangedAgoS int    `json:"changed_ago_s"`
	Roles       []Role `json:"roles,omitempty"`
}

// Role is a role pane (reviewer, critic, ...) attached to a worker.
type Role struct {
	Name   string `json:"name"`
	Engine string `json:"engine"`
	State  string `json:"state"`
}

// Hold is a task held until a budget window frees up.
type Hold struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Window string `json:"window"`
}

// Queued is a task waiting on other tasks.
type Queued struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	After []string `json:"after,omitempty"`
}

// Load reads and strictly decodes a snapshot file.
func Load(path string) (*Snapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var s Snapshot
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}
