package liveness

import (
	"sync"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// Status is the Monitor's verdict.
type Status string

const (
	StatusIdle   Status = "idle"   // no turn open
	StatusActive Status = "active" // turn open, events recent or work legitimately outstanding
	StatusStale  Status = "stale"  // turn open, silent for Silence
	StatusExited Status = "exited"
)

// Monitor reports a turn as stale when no event has arrived for Silence while
// the turn is open. A running tool or an unanswered permission request is
// legitimate silence, so either keeps the turn active. The zero value is
// usable: real clock, never stale.
type Monitor struct {
	Clock   func() time.Time
	Silence time.Duration

	mu      sync.Mutex
	last    time.Time
	open    bool
	exited  bool
	tools   map[string]struct{}
	pending int
}

func (m *Monitor) now() time.Time {
	if m.Clock != nil {
		return m.Clock()
	}
	return time.Now()
}

func (m *Monitor) Begin() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.open = true
	m.last = m.now()
}

// SetPending records how many permission requests await a decision.
func (m *Monitor) SetPending(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pending = n
	m.last = m.now()
}

func (m *Monitor) Observe(ev event.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last = m.now()
	switch ev.Kind {
	case event.KindTurnStart:
		m.open = true
	case event.KindToolStart:
		if m.tools == nil {
			m.tools = map[string]struct{}{}
		}
		m.tools[ev.ToolUseID] = struct{}{}
	case event.KindToolResult:
		delete(m.tools, ev.ToolUseID)
	case event.KindTurnEnd:
		m.open = false
		clear(m.tools)
	case event.KindExit:
		m.open = false
		m.exited = true
		clear(m.tools)
	case event.KindInit, event.KindText, event.KindPermission, event.KindRetry, event.KindError, event.KindUnknownRequest, event.KindBlocked:
	}
}

func (m *Monitor) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.exited:
		return StatusExited
	case !m.open:
		return StatusIdle
	case len(m.tools) > 0 || m.pending > 0:
		return StatusActive
	case m.Silence > 0 && m.now().Sub(m.last) >= m.Silence:
		return StatusStale
	}
	return StatusActive
}
