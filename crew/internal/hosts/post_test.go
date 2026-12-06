package hosts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// crewWithLaunch makes a layout-2 crew whose launch file holds launch ("" for
// none); dirLaunch makes launch a directory instead.
func crewWithLaunch(t *testing.T, state, id, launch string, dirLaunch bool) string {
	t.Helper()
	m := bus.Meta{ID: id, Created: 1, HomeHost: "box", CreatedBy: "register"}
	if err := bus.CreateMeta(state, m); err != nil {
		t.Fatal(err)
	}
	dir := bus.StoreDir(state, id)
	switch {
	case dirLaunch:
		if err := os.Mkdir(filepath.Join(dir, "launch"), 0o755); err != nil {
			t.Fatal(err)
		}
	case launch != "":
		if err := os.WriteFile(filepath.Join(dir, "launch"), []byte(launch), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSuperCrews(t *testing.T) {
	state := filepath.Join(t.TempDir(), "crew")
	crewWithLaunch(t, state, "sup", `{"super":true}`, false)
	crewWithLaunch(t, state, "plain", `{"agent":"claude"}`, false)
	crewWithLaunch(t, state, "dirlaunch", "", true)
	crewWithLaunch(t, state, "nolaunch", "", false)
	if got, want := SuperCrews(state), []string{"sup"}; !reflect.DeepEqual(got, want) {
		t.Errorf("SuperCrews = %v, want %v", got, want)
	}
}

func TestPostAppendsOneRow(t *testing.T) {
	state := filepath.Join(t.TempDir(), "crew")
	sup := crewWithLaunch(t, state, "sup", `{"super":true}`, false)
	plain := crewWithLaunch(t, state, "plain", `{"agent":"claude"}`, false)
	if err := Post(state, 1234, "host map: mbp down"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(sup, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("rows = %q", lines)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"ts": float64(1234), "crew_id": "sup", "from": "crew:hosts", "to": "dispatcher:sup", "kind": "msg", "body": "host map: mbp down"}
	if !reflect.DeepEqual(row, want) {
		t.Errorf("row = %v", row)
	}
	if _, err := os.Stat(filepath.Join(plain, "events.jsonl")); !os.IsNotExist(err) {
		t.Errorf("plain crew log: %v", err)
	}
}
