package remote

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/resolve"
)

func resolveRows(t *testing.T, lines ...string) []any {
	t.Helper()
	log := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return resolve.Rows(log)
}

func TestResolveTarget(t *testing.T) {
	rows := resolveRows(t,
		`{"ts":1,"kind":"dispatch","crew_id":"c","branch":"feat/far","name":"iris","host":"mini","remote":true}`,
		`{"ts":2,"kind":"dispatch","crew_id":"c","branch":"feat/near","name":"nova"}`,
		`{"ts":3,"kind":"dispatch","crew_id":"c","branch":"feat/moved","name":"sage","host":"mini","remote":true}`,
		`{"ts":4,"kind":"dispatch","crew_id":"c","branch":"feat/moved","name":"sage","host":"laptop"}`,
		`{"ts":5,"kind":"dispatch","crew_id":"c","branch":"feat/also","name":"iris2","host":"big","remote":true}`,
		`{"ts":6,"kind":"dispatch","crew_id":"c","branch":"feat/twin-a","name":"twin","host":"mini","remote":true}`,
		`{"ts":7,"kind":"dispatch","crew_id":"c","branch":"feat/twin-b","name":"twin","host":"big","remote":true}`,
		`{"ts":8,"kind":"dispatch","crew_id":"d","branch":"feat/other","name":"otto","host":"mini","remote":true}`,
	)
	for _, tc := range []struct {
		name       string
		target     string
		localMatch string
		wantHost   string
		wantBranch string
		wantErr    string
	}{
		{name: "remote codename", target: "iris", wantHost: "mini", wantBranch: "feat/far"},
		{name: "remote branch", target: "feat/far", wantHost: "mini", wantBranch: "feat/far"},
		{name: "remote worker id", target: "worker:feat/far#s1-2", wantHost: "mini", wantBranch: "feat/far"},
		{name: "local-only dispatch row", target: "nova"},
		{name: "newest row is local", target: "feat/moved"},
		{name: "unknown target", target: "nobody"},
		{name: "another crew", target: "otto"},
		{name: "a local window and no remote row", target: "nova", localMatch: "feat/near"},
		{name: "a pane is never routed", target: "%7", localMatch: "", wantHost: ""},
		{name: "a pane is never routed over a remote row", target: "%12"},
		{
			name: "both sides match", target: "iris", localMatch: "feat/here",
			wantErr: "ambiguous target 'iris' — matches a local worker (feat/here) and a remote one on mini (feat/far); pass a branch",
		},
		{
			name: "two remote workers", target: "twin",
			wantErr: "ambiguous target 'twin' — matches remote workers: feat/twin-a (mini), feat/twin-b (big); pass a branch",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, branch, err := ResolveTarget(rows, tc.target, "c", tc.localMatch)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || host != tc.wantHost || branch != tc.wantBranch {
				t.Fatalf("ResolveTarget = %q, %q, %v; want %q, %q", host, branch, err, tc.wantHost, tc.wantBranch)
			}
		})
	}
}

// A pane id never reaches the bus: it names a pane on whichever host the caller
// is on, so even a codename that happens to read like one stays local.
func TestResolveTargetPaneNeverRouted(t *testing.T) {
	rows := resolveRows(t, `{"ts":1,"kind":"dispatch","crew_id":"c","branch":"%5","name":"%5","host":"mini","remote":true}`)
	host, branch, err := ResolveTarget(rows, "%5", "c", "feat/here")
	if err != nil || host != "" || branch != "" {
		t.Fatalf("ResolveTarget(%%5) = %q, %q, %v; want no route and no error", host, branch, err)
	}
}

func TestRemoteWorkers(t *testing.T) {
	rows := busRows(t,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/b","name":"old","host":"mini","remote":true}`,
		`{"ts":2,"kind":"dispatch","crew_id":"c","branch":"feat/b","name":"bee","host":"mini","remote":true}`,
		`{"ts":3,"kind":"dispatch","crew_id":"c","branch":"feat/a","name":"ant","host":"big","remote":true}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/moved","name":"mo","host":"mini","remote":true}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/moved","name":"mo","host":"laptop"}`,
		`{"kind":"dispatch","crew_id":"d","branch":"feat/other","name":"ot","host":"mini","remote":true}`,
		`{"kind":"status","crew_id":"c","branch":"feat/s","host":"mini","remote":true}`,
	)
	var got []string
	for _, w := range RemoteWorkers(rows, "c") {
		ts, err := json.Marshal(w.TS)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{w.Host, w.Branch, w.Name, string(ts)}, " "))
	}
	want := []string{"big feat/a ant 3", "mini feat/b bee 2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RemoteWorkers = %v, want %v", got, want)
	}
	if got := RemoteWorkers(rows, "z"); len(got) != 0 {
		t.Fatalf("RemoteWorkers(z) = %v", got)
	}
}

func TestRemoteWorkersReap(t *testing.T) {
	dispatch := `{"ts":1,"kind":"dispatch","crew_id":"c","branch":"feat/b","name":"bee","host":"mini","remote":true}`
	reap := `{"ts":2,"kind":"reap","branch":"feat/b"}`
	for _, tc := range []struct {
		name  string
		lines []string
		want  int
	}{
		{"reap after dispatches", []string{dispatch, dispatch, reap}, 0},
		{"dispatch after reap", []string{dispatch, reap, dispatch}, 1},
		{"reap of another branch", []string{dispatch, `{"ts":2,"kind":"reap","branch":"feat/x"}`}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RemoteWorkers(busRows(t, tc.lines...), "c"); len(got) != tc.want {
				t.Fatalf("RemoteWorkers = %v, want %d", got, tc.want)
			}
		})
	}
}

func TestHostLayouts(t *testing.T) {
	rows := busRows(t,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/a","host":"mini","remote":true,"crew_layout":2}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/b","host":"big","remote":true}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/c","host":"str","remote":true,"crew_layout":"2"}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/d","host":"flip","remote":true,"crew_layout":2}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/e","host":"flip","remote":true}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/f","host":"up","remote":true}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/g","host":"up","remote":true,"crew_layout":2}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/h","host":"local"}`,
		`{"kind":"dispatch","crew_id":"c","branch":"feat/i","host":"","remote":true,"crew_layout":2}`,
		`{"kind":"dispatch","crew_id":"d","branch":"feat/j","host":"other","remote":true,"crew_layout":2}`,
	)
	want := map[string]int{"mini": 2, "big": 1, "str": 1, "flip": 1, "up": 2}
	if got := HostLayouts(rows, "c"); !reflect.DeepEqual(got, want) {
		t.Fatalf("HostLayouts = %v, want %v", got, want)
	}
}

func TestActiveHosts(t *testing.T) {
	d := func(branch, host string, ts int) string {
		return fmt.Sprintf(`{"kind":"dispatch","crew_id":"c","ts":%d,"branch":%q,"host":%q,"remote":true,"crew_layout":2}`, ts, branch, host)
	}
	st := func(branch, state string) string {
		return fmt.Sprintf(`{"kind":"status","crew_id":"c","from":"worker:%s#s1","body":{"state":%q}}`, branch, state)
	}
	tests := []struct {
		name  string
		lines []string
		seen  map[string]int64
		want  []string
	}{
		{"never started", []string{d("feat/a", "mini", 10)}, nil, []string{"mini"}},
		{"done is unreaped", []string{d("feat/a", "mini", 10), st("feat/a", "done")}, nil, []string{"mini"}},
		{"reaped", []string{d("feat/a", "mini", 10), st("feat/a", "reaped")}, nil, nil},
		{"migrated", []string{d("feat/a", "mini", 10), st("feat/a", "migrated")}, nil, nil},
		{"newest status wins", []string{d("feat/a", "mini", 10), st("feat/a", "reaped"), st("feat/a", "working")}, nil, []string{"mini"}},
		{"another session keeps the host", []string{d("feat/a", "mini", 10), d("feat/b", "mini", 11), st("feat/a", "reaped")}, nil, []string{"mini"}},
		{"moved to another host", []string{d("feat/a", "mini", 10), d("feat/a", "big", 20)}, nil, []string{"big"}},
		{"moved local", []string{d("feat/a", "mini", 10), `{"kind":"dispatch","crew_id":"c","ts":20,"branch":"feat/a","host":"local"}`}, nil, nil},
		{"local reap row", []string{d("feat/a", "mini", 10), `{"kind":"reap","branch":"feat/a"}`}, nil, nil},
		{"redispatch after reaped", []string{d("feat/a", "mini", 10), st("feat/a", "reaped"), d("feat/a", "mini", 20)}, nil, []string{"mini"}},
		{"other crew status", []string{d("feat/a", "mini", 10), `{"kind":"status","crew_id":"x","from":"worker:feat/a#s1","body":{"state":"reaped"}}`}, nil, []string{"mini"}},
		{"observed on another host", []string{d("feat/a", "mini", 10)}, map[string]int64{"big\x00feat/a": 15}, []string{"mini"}},
		{"migration reap row to the same host", []string{d("feat/a", "mini", 10), `{"kind":"reap","branch":"feat/a","migrated_to":"mini"}`}, nil, []string{"mini"}},
		{"old session's reaped after a migration", []string{`{"kind":"dispatch","crew_id":"c","ts":10,"branch":"feat/a","host":"mini","remote":true,"worker_id":"worker:feat/a#s2"}`, st("feat/a", "reaped")}, nil, []string{"mini"}},
		{"observed old session's reaped", []string{`{"kind":"dispatch","crew_id":"c","ts":10,"branch":"feat/a","host":"mini","remote":true,"worker_id":"worker:feat/a#s2000-2"}`}, map[string]int64{"mini\x00worker:feat/a#s1000-1": 15, "mini\x00feat/a": 15}, []string{"mini"}},
		{"remote resume's session reaped", []string{`{"kind":"dispatch","crew_id":"c","ts":10,"branch":"feat/a","host":"mini","remote":true,"worker_id":"worker:feat/a#s1000-1"}`}, map[string]int64{"mini\x00worker:feat/a#s2000-2": 15, "mini\x00feat/a": 15}, nil},
		{"remote resume's session reaped on another host", []string{`{"kind":"dispatch","crew_id":"c","ts":10,"branch":"feat/a","host":"mini","remote":true,"worker_id":"worker:feat/a#s1000-1"}`}, map[string]int64{"big\x00worker:feat/a#s2000-2": 15}, []string{"mini"}},
		{"observed the session's own reaped", []string{`{"kind":"dispatch","crew_id":"c","ts":10,"branch":"feat/a","host":"mini","remote":true,"worker_id":"worker:feat/a#s2"}`}, map[string]int64{"mini\x00worker:feat/a#s2": 5}, nil},
		{"observed retiring", []string{d("feat/a", "mini", 10)}, map[string]int64{"mini\x00feat/a": 15}, nil},
		{"observed before a newer dispatch", []string{d("feat/a", "mini", 20)}, map[string]int64{"mini\x00feat/a": 15}, []string{"mini"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for h := range ActiveHosts(busRows(t, tc.lines...), "c", tc.seen) {
				got = append(got, h)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ActiveHosts = %v, want %v", got, tc.want)
			}
		})
	}
}
