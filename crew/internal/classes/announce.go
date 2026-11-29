package classes

import (
	"fmt"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/peer"
)

// WithDefaults fills the nil fields of env that have a default.
func (e Env) WithDefaults() Env { return e.withDefaults() }

// LoadSettings reads and decodes the merged settings document.
func (e Env) LoadSettings() (Settings, error) { return e.settings() }

// NewResolver is the resolver over s that `crew class` uses.
func (e Env) NewResolver(s Settings) Resolver { return e.resolver(s) }

// CleanID makes an untrusted id safe to print and announce.
func CleanID(s string) string { return cleanID(s) }

// Target is the crew whose bus announcements go to, or the reason this session
// may not announce: no crew id, an invalid one, or a failed sender check.
func (e Env) Target() (bus.Crew, error) {
	if e.CrewID == "" {
		return bus.Crew{}, errNoCrew
	}
	c, err := e.Paths.Crew(e.CrewID)
	if bus.IsRefusal(err) {
		return bus.Crew{}, err
	}
	if err != nil {
		return bus.Crew{}, fmt.Errorf("%w %s", errBadCrew, e.CrewID)
	}
	if reason := e.senderRefusal(); reason != "" {
		return bus.Crew{}, fmt.Errorf("refusing sender 'dispatcher:%s' — %s", e.CrewID, reason)
	}
	return c, nil
}

// DropReason is why peers would drop a decision row carrying body, "" when
// they would keep it.
func (e Env) DropReason(body string) string {
	now := e.Now()
	return peer.ExportDrop(peer.DecisionRow(now.UnixMilli(), e.CrewID, body), "peer", now)
}

// Announce appends body to c's log as a msg from `from` to the dispatcher and
// as a decision row.
func Announce(env Env, c bus.Crew, from, body string) error {
	ts := env.Now().UnixMilli()
	msg := func(b string) string {
		return encodeLine(msgRow{TS: ts, CrewID: env.CrewID, From: from, To: "dispatcher:" + env.CrewID, Kind: bus.KindMsg, Body: b})
	}
	decision := func(b string) string { return peer.DecisionRow(ts, env.CrewID, b) }
	return announce(c, msg, decision, body)
}
