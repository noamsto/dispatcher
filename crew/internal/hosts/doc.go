// Package hosts maps the machines a dispatcher can reach: a per-host probe,
// the cached map `crew hosts` prints, and the refresh that keeps it current.
package hosts

import "github.com/noamsto/dispatcher/crew/internal/fleet"

// Map is the cache document, host-map.json.
type Map struct {
	SchemaVersion  int    `json:"schema_version"`
	RefreshedAt    string `json:"refreshed_at"`
	RefreshedEpoch int64  `json:"refreshed_epoch"`
	Home           string `json:"home"`
	Hosts          []Host `json:"hosts"`
}

// Host is one cache row. Probe fields are null or empty when the host did not
// answer; slices are never nil so they encode as [], except LastGoodEngines,
// which is omitted when nil.
type Host struct {
	Name          string   `json:"name"`
	Home          bool     `json:"home"`
	Reachable     bool     `json:"reachable"`
	LastSeenAt    *string  `json:"last_seen_at"`
	LastSeenEpoch *int64   `json:"last_seen_epoch"`
	Error         *string  `json:"error"`
	SelfName      *string  `json:"self_name"`
	Cores         *int     `json:"cores"`
	Load1         *float64 `json:"load1"`
	MemFreeMB     *int64   `json:"mem_free_mb"`
	MemTotalMB    *int64   `json:"mem_total_mb"`
	Engines       []Engine `json:"engines"`
	// LastGoodEngines is the engines of the host's newest error-free probe,
	// carried while its probes fail; nil on an error-free row.
	LastGoodEngines []Engine           `json:"last_good_engines,omitempty"`
	LocalModels     []fleet.LocalModel `json:"local_models"`
	Repos           []HostRepo         `json:"repos"`
	Chrome          *bool              `json:"chrome"`
	Workers         []Worker           `json:"workers"`
}

// Engine is an engine installed on a host. InBudget is null when the host's
// quota cache is missing or untrusted, or has no entry for the engine.
type Engine struct {
	Name     string   `json:"name"`
	InBudget *bool    `json:"in_budget"`
	Budget   []string `json:"budget"`
}

// HostRepo is a settings repo mapped to its path on the host.
type HostRepo struct {
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

// Worker is a live lead pane on the host.
type Worker struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Name   string `json:"name"`
	Tier   string `json:"tier"`
}
