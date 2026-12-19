// Package budgetcap is the owner's per-engine dispatch ceiling: "dispatch may
// use <engine> up to N% of its window". The caps live in a crew state file that
// dispatch re-reads at every launch, so a change needs no relaunch; only the
// owner's terminal writes it (workers are refused).
package budgetcap

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/engines"
)

// Engines are the engines a cap can name; Pools are agy's quota pools.
// "cursor" is accepted as a deprecated alias of "grok" and stored as grok.
var (
	Engines = []string{"claude", "codex", "grok", "pi", "agy"}
	Pools   = []string{"gemini", "claude_gpt"}
)

const Usage = "usage: crew budget cap [list] | crew budget cap <engine[:pool]> <pct|off> [--pace N]"

// ErrWorker is the refusal a worker gets: the ceiling is the owner's lever.
var ErrWorker = errors.New("a worker cannot change a dispatch budget cap (it is the owner's lever)")

// Cap is one stored ceiling. A nil Pct is an explicit "off" that also
// overrides a static default.
type Cap struct {
	Pct  *int   `json:"pct"`
	Pace *int   `json:"pace,omitempty"`
	By   string `json:"by,omitempty"`
	At   int64  `json:"at,omitempty"`
}

type file struct {
	Caps map[string]Cap `json:"caps"`
}

// Path is `${XDG_DATA_HOME:-$HOME/.local/share}/crew/budget-caps.json`.
func Path(getenv func(string) string) string {
	data := getenv("XDG_DATA_HOME")
	if data == "" {
		data = getenv("HOME") + "/.local/share"
	}
	return data + "/crew/budget-caps.json"
}

func WorkerRefusal(getenv func(string) string) string {
	if getenv("CREW_WORKER_ID") == "" {
		return ""
	}
	return "crew: budget: " + ErrWorker.Error()
}

// Load reads the caps; a missing file is no caps.
func Load(path string) (map[string]Cap, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Cap{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Caps == nil {
		f.Caps = map[string]Cap{}
	}
	return remapCaps(f.Caps), nil
}

// remapCaps maps a historical "cursor" key onto grok. When both keys exist,
// the grok entry wins.
func remapCaps(caps map[string]Cap) map[string]Cap {
	out := make(map[string]Cap, len(caps))
	for k, c := range caps {
		if canonicalCapKey(k) == k {
			out[k] = c
		}
	}
	for k, c := range caps {
		ck := canonicalCapKey(k)
		if ck == k {
			continue
		}
		if _, exists := out[ck]; !exists {
			out[ck] = c
		}
	}
	return out
}

func canonicalCapKey(k string) string {
	engine, pool, hasPool := strings.Cut(k, ":")
	engine = engines.Canonical(engine)
	if hasPool {
		return engine + ":" + pool
	}
	return engine
}

func save(path string, caps map[string]Cap) error {
	data, err := json.MarshalIndent(file{Caps: caps}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".budget-caps-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(data, '\n'))
	if err := errors.Join(werr, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

func Key(target string) (string, error) {
	engine, pool, hasPool := strings.Cut(target, ":")
	canon := engines.Canonical(engine)
	if !slices.Contains(Engines, canon) {
		return "", fmt.Errorf("unknown engine %q (one of %s)", engine, strings.Join(Engines, ", "))
	}
	if hasPool && (canon != "agy" || !slices.Contains(Pools, pool)) {
		return "", fmt.Errorf("only agy has pools (%s): %q", strings.Join(Pools, ", "), target)
	}
	if hasPool {
		return canon + ":" + pool, nil
	}
	return canon, nil
}

// Set stores a ceiling (pct 1..100, pace nil or 1..100) for target, recording
// who set it and when. value "off" stores an explicit off.
func Set(path, target, value string, pace *int, by string, now time.Time) error {
	key, err := Key(target)
	if err != nil {
		return err
	}
	c := Cap{By: by, At: now.Unix()}
	if value != "off" {
		pct, err := strconv.Atoi(value)
		if err != nil || pct < 1 || pct > 100 {
			return fmt.Errorf("ceiling %q must be 1..100 or off", value)
		}
		if pace != nil && (*pace < 1 || *pace > 100) {
			return fmt.Errorf("--pace %d must be 1..100", *pace)
		}
		c.Pct, c.Pace = &pct, pace
	} else if pace != nil {
		return errors.New("--pace needs a ceiling, not off")
	}
	caps, err := Load(path)
	if err != nil {
		return err
	}
	caps[key] = c
	return save(path, caps)
}

// List prints each cap, stored caps first and then static defaults a stored
// entry does not override, one line each.
func List(w io.Writer, path string, static map[string]int) error {
	caps, err := Load(path)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(caps)+len(static))
	for k := range caps {
		keys = append(keys, k)
	}
	for k := range static {
		if _, ok := caps[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		_, err := fmt.Fprintln(w, "no dispatch budget caps set")
		return err
	}
	for _, k := range keys {
		if c, ok := caps[k]; ok {
			if _, err := fmt.Fprintf(w, "%s: %s (set by %s at %s)\n", k, describe(c), byOrUnknown(c.By),
				time.Unix(c.At, 0).UTC().Format(time.RFC3339)); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(w, "%s: %d%% (settings budgetCeilingPct)\n", k, static[k]); err != nil {
			return err
		}
	}
	return nil
}

func describe(c Cap) string {
	if c.Pct == nil {
		return "off"
	}
	s := strconv.Itoa(*c.Pct) + "%"
	if c.Pace != nil {
		s += fmt.Sprintf(", pace %d points", *c.Pace)
	}
	return s
}

func byOrUnknown(by string) string {
	if by == "" {
		return "unknown"
	}
	return by
}
