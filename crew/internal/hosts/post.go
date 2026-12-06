package hosts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// SuperCrews is the ids of layout-2 crews under state whose launch record says
// super. A launch that is missing, unreadable or not JSON (it can be a
// directory) marks a crew not super.
func SuperCrews(state string) []string {
	metas, _ := bus.ScanMetas(state)
	var ids []string
	for _, m := range metas {
		bc, err := bus.StatePaths(state).Crew(m.ID)
		if err != nil || bc.Layout != 2 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(bc.Dir, "launch"))
		if err != nil {
			continue
		}
		var launch struct {
			Super bool `json:"super"`
		}
		if json.Unmarshal(data, &launch) == nil && launch.Super {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// busRow is the message a refresh posts to a super crew.
type busRow struct {
	TS     int64  `json:"ts"`
	CrewID string `json:"crew_id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Body   string `json:"body"`
}

// Post appends one msg row with body to each super crew's log.
func Post(state string, nowMS int64, body string) error {
	var errs []error
	for _, id := range SuperCrews(state) {
		bc, err := bus.StatePaths(state).Crew(id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		line := bus.FitLine(func(text string) string {
			b, _ := json.Marshal(busRow{TS: nowMS, CrewID: id, From: "crew:hosts", To: "dispatcher:" + id, Kind: "msg", Body: text})
			return string(b)
		}, body)
		if err := bus.Append(bc.Log, line); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
