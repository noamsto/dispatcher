package hosts

import (
	"fmt"
	"strconv"
	"strings"
)

// Change is one difference between two maps worth telling the super agent.
// Change is down, up, installed, removed, exhausted or restored.
type Change struct {
	Host   string
	Change string
	Engine string
	Error  string
}

// Diff lists the changes of hosts present in both maps. A nil prev has none.
// Engine changes compare an error-free row with the host's last error-free
// engines, and a budget flip to or from unknown is not one.
func Diff(prev, next *Map) []Change {
	if prev == nil || next == nil {
		return nil
	}
	before := map[string]Host{}
	for _, h := range prev.Hosts {
		before[h.Name] = h
	}
	var out []Change
	for _, n := range next.Hosts {
		p, ok := before[n.Name]
		if !ok {
			continue
		}
		switch {
		case p.Reachable && !n.Reachable:
			c := Change{Host: n.Name, Change: "down"}
			if n.Error != nil {
				c.Error = *n.Error
			}
			out = append(out, c)
		case !p.Reachable && n.Reachable:
			out = append(out, Change{Host: n.Name, Change: "up"})
		}
		if n.Error != nil {
			continue
		}
		baseline := p.Engines
		if p.Error != nil {
			baseline = p.LastGoodEngines
			if baseline == nil {
				continue
			}
		}
		out = append(out, engineChanges(n.Name, baseline, n.Engines)...)
	}
	return out
}

func engineChanges(host string, prev, next []Engine) []Change {
	before := map[string]Engine{}
	for _, e := range prev {
		before[e.Name] = e
	}
	after := map[string]bool{}
	var out []Change
	for _, e := range next {
		after[e.Name] = true
		p, ok := before[e.Name]
		switch {
		case !ok:
			out = append(out, Change{Host: host, Change: "installed", Engine: e.Name})
		case p.InBudget == nil || e.InBudget == nil || *p.InBudget == *e.InBudget:
		case *e.InBudget:
			out = append(out, Change{Host: host, Change: "restored", Engine: e.Name})
		default:
			out = append(out, Change{Host: host, Change: "exhausted", Engine: e.Name})
		}
	}
	for _, e := range prev {
		if !after[e.Name] {
			out = append(out, Change{Host: host, Change: "removed", Engine: e.Name})
		}
	}
	return out
}

// Summary is the one-line bus body for changes.
func Summary(changes []Change) string {
	items := make([]string, 0, len(changes))
	for _, c := range changes {
		switch c.Change {
		case "down":
			item := c.Host + " down"
			// Quoted: the error is far text, and a bare "; " in it would forge items.
			if c.Error != "" {
				item += " " + strconv.Quote(c.Error)
			}
			items = append(items, item)
		case "up":
			items = append(items, c.Host+" up")
		case "installed":
			items = append(items, c.Host+" +"+c.Engine)
		case "removed":
			items = append(items, c.Host+" -"+c.Engine)
		default:
			items = append(items, fmt.Sprintf("%s %s %s", c.Host, c.Engine, c.Change))
		}
	}
	return "host map: " + strings.Join(items, "; ") + " — a report; crew hosts for detail"
}
