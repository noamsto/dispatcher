package classes

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/noamsto/dispatcher/crew/internal/engines"
)

// tierOrder is the only tier vocabulary there is; TiersOf walks it so callers
// get a stable order instead of Go's map order.
var tierOrder = []string{"trivial", "standard", "deep"}

// Settings is the slice of dispatch-config's merged JSON the class machinery
// reads. Raw is kept verbatim because model-resolve takes the whole document on
// stdin and applies its own checks to it.
type Settings struct {
	Raw     []byte                   // the merged settings JSON, fed to model-resolve on stdin
	Classes map[string]EngineClasses // engine → class config
}

// EngineClasses is classes.<engine>. The cheap/standard/premium match lists are
// not decoded: their shape varies (globs, objects with a requirement) and
// model-resolve owns them.
type EngineClasses struct {
	AutoPromote *bool                `json:"autoPromote"`
	AutoRoute   *bool                `json:"autoRoute"`
	Tiers       map[string]TierClass `json:"tiers"`
}

// TierClass maps a tier onto the class whose default it takes.
type TierClass struct {
	Class     string   `json:"class"`
	Admits    []string `json:"admits"`
	AutoRoute *bool    `json:"autoRoute"`
}

// ParseSettings decodes the merged settings JSON. It errors only when the
// document is not an object of the expected shape.
func ParseSettings(raw []byte) (Settings, error) {
	var doc struct {
		Classes map[string]EngineClasses `json:"classes"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Settings{}, fmt.Errorf("parse settings: %w", err)
	}
	return Settings{Raw: raw, Classes: canonicalClasses(doc.Classes)}, nil
}

// canonicalClasses stores grok under its current id. A leftover cursor key is
// accepted as grok; when both keys exist, grok wins.
func canonicalClasses(in map[string]EngineClasses) map[string]EngineClasses {
	if in == nil {
		return nil
	}
	out := make(map[string]EngineClasses, len(in))
	for engine, cfg := range in {
		key := engines.Canonical(engine)
		if key != engine {
			if _, exists := in[key]; exists {
				continue
			}
		}
		out[key] = cfg
	}
	return out
}

// engineClasses is the class config for engine, with cursor accepted as grok.
func (s Settings) engineClasses(engine string) EngineClasses {
	engine = engines.Canonical(engine)
	if cfg, ok := s.Classes[engine]; ok {
		return cfg
	}
	if engine == "grok" {
		return s.Classes["cursor"]
	}
	return EngineClasses{}
}

// TiersOf lists the tiers that take their model from class, in trivial,
// standard, deep order.
func (s Settings) TiersOf(engine, class string) []string {
	var out []string
	tiers := s.engineClasses(engine).Tiers
	for _, tier := range tierOrder {
		if tc, ok := tiers[tier]; ok && tc.Class == class {
			out = append(out, tier)
		}
	}
	return out
}

// AutoPromote reports whether the engine may switch a class default on its own.
// Absent means yes: promotion is opt-out.
func (s Settings) AutoPromote(engine string) bool {
	p := s.engineClasses(engine).AutoPromote
	return p == nil || *p
}

// AutoRoute reports whether a concluded routing trial may write its route on
// its own. Absent means yes; the tier row's setting overrides the engine's.
func (s Settings) AutoRoute(engine, tier string) bool {
	ec := s.engineClasses(engine)
	if p := ec.Tiers[tier].AutoRoute; p != nil {
		return *p
	}
	return ec.AutoRoute == nil || *ec.AutoRoute
}

// ClassWeight is the burn weight of a class, the order cheap < standard <
// premium; ok is false for any other name.
func ClassWeight(class string) (weight int, ok bool) {
	for _, fw := range floorWeights {
		if fw.Class == class {
			return fw.Weight, true
		}
	}
	return 0, false
}

// floorWeights is the burn weight an unpriced model takes from its selection
// class, in the resolver's most-expensive-first order.
var floorWeights = []struct {
	Class  string
	Weight int
}{{"premium", 4}, {"standard", 2}, {"cheap", 1}}

// FloorClass returns the most expensive class whose patterns match model for
// engine, with that class's floor burn weight. ok is false when no pattern
// matches. Patterns follow model-resolve's glob: `*` and `?` wildcards, every
// other character literal.
func FloorClass(raw []byte, engine, model string) (class string, weight int, ok bool) {
	var doc struct {
		Classes map[string]map[string]json.RawMessage `json:"classes"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", 0, false
	}
	engine = engines.Canonical(engine)
	cfg := doc.Classes[engine]
	if cfg == nil && engine == "grok" {
		cfg = doc.Classes["cursor"]
	}
	for _, fw := range floorWeights {
		var pats []json.RawMessage
		if json.Unmarshal(cfg[fw.Class], &pats) != nil {
			continue
		}
		for _, p := range pats {
			var glob string
			var obj struct {
				Glob string `json:"glob"`
			}
			switch {
			case json.Unmarshal(p, &glob) == nil:
			case json.Unmarshal(p, &obj) == nil:
				glob = obj.Glob
			}
			if glob != "" && wildMatch(glob, model) {
				return fw.Class, fw.Weight, true
			}
		}
	}
	return "", 0, false
}

func wildMatch(pat, s string) bool {
	for len(pat) > 0 {
		switch pat[0] {
		case '*':
			for i := 0; i <= len(s); i++ {
				if wildMatch(pat[1:], s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if s == "" {
				return false
			}
		default:
			if s == "" || s[0] != pat[0] {
				return false
			}
		}
		pat, s = pat[1:], s[1:]
	}
	return s == ""
}

// Engines lists the engines that have class config, sorted.
func (s Settings) Engines() []string {
	out := make([]string, 0, len(s.Classes))
	for e := range s.Classes {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}
