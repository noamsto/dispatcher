package hosts

import (
	"fmt"
	"strings"
	"time"
)

var tableHeader = []string{"HOST", "STATE", "SEEN", "LOAD", "MEM", "ENGINES", "WORKERS", "REPOS", "CHROME"}

// render is the human table: one row per host, then an indented line for its
// error and for each local model's slots.
func render(m Map, now time.Time) string {
	type entry struct {
		cells  []string
		detail []string
	}
	entries := make([]entry, 0, len(m.Hosts))
	for _, h := range m.Hosts {
		e := entry{cells: []string{
			h.Name, state(h), seen(h, now), load(h), mem(h), engines(h),
			fmt.Sprint(len(h.Workers)), repos(h), chrome(h),
		}}
		if h.Error != nil {
			e.detail = append(e.detail, "error: "+*h.Error)
		}
		for _, l := range h.LocalModels {
			e.detail = append(e.detail, fmt.Sprintf("local: %s %d/%d in use", l.ID, l.InUse, l.MaxConcurrent))
		}
		entries = append(entries, e)
	}
	widths := make([]int, len(tableHeader))
	for i, c := range tableHeader {
		widths[i] = len(c)
	}
	for _, e := range entries {
		for i, c := range e.cells {
			widths[i] = max(widths[i], len([]rune(c)))
		}
	}
	var b strings.Builder
	line := func(cells []string) {
		var row strings.Builder
		for i, c := range cells {
			row.WriteString(c)
			if i < len(cells)-1 {
				row.WriteString(strings.Repeat(" ", widths[i]-len([]rune(c))+2))
			}
		}
		b.WriteString(row.String() + "\n")
	}
	line(tableHeader)
	for _, e := range entries {
		line(e.cells)
		for _, d := range e.detail {
			b.WriteString("  " + d + "\n")
		}
	}
	return b.String()
}

func state(h Host) string {
	switch {
	case !h.Reachable:
		return "down"
	case h.Error != nil:
		return "up!"
	}
	return "up"
}

func seen(h Host, now time.Time) string {
	if h.LastSeenEpoch == nil {
		return "never"
	}
	age := now.Sub(time.Unix(*h.LastSeenEpoch, 0))
	switch {
	case age < time.Minute:
		return "now"
	case age < time.Hour:
		return fmt.Sprintf("%dm", int(age.Minutes()))
	case age < 48*time.Hour:
		return fmt.Sprintf("%dh", int(age.Hours()))
	}
	return fmt.Sprintf("%dd", int(age.Hours()/24))
}

func load(h Host) string {
	if h.Load1 == nil || h.Cores == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f/%d", *h.Load1, *h.Cores)
}

func mem(h Host) string {
	if h.MemFreeMB == nil {
		return "-"
	}
	return fmt.Sprintf("%.1fG free", float64(*h.MemFreeMB)/1024)
}

func engines(h Host) string {
	if len(h.Engines) == 0 {
		return "-"
	}
	names := make([]string, len(h.Engines))
	for i, e := range h.Engines {
		names[i] = e.Name
		if e.InBudget != nil && !*e.InBudget {
			names[i] += "(x)"
		}
	}
	return strings.Join(names, " ")
}

func repos(h Host) string {
	if len(h.Repos) == 0 {
		return "-"
	}
	n := 0
	for _, r := range h.Repos {
		if r.Exists {
			n++
		}
	}
	return fmt.Sprintf("%d/%d", n, len(h.Repos))
}

func chrome(h Host) string {
	switch {
	case h.Chrome == nil:
		return "-"
	case *h.Chrome:
		return "yes"
	}
	return "no"
}
