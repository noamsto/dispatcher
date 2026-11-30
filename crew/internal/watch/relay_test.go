package watch

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/spill"
)

var errStop = errors.New("stop the poll")

// relayRun drives Relay on a stubbed clock. steps[i] runs inside the i-th
// Sleep, which is how a test lands a row between two polls; once they are spent
// the next Sleep ends the loop, so Relay returns 1 with everything it printed.
func relayRun(t *testing.T, p bus.Paths, req RelayRequest, steps ...func()) (string, int, *park) {
	t.Helper()
	pk := &park{now: base}
	n := 0
	var out bytes.Buffer
	code := Relay(req, p, &out, io.Discard, Options{
		CrewID: func() string { return "c1" },
		Clock:  clock.Clock{Now: pk.Now},
		Sleep: func(interval string, w io.Writer) error {
			if n >= len(steps) {
				return errStop
			}
			steps[n]()
			n++
			return pk.Sleep(interval, w)
		},
	})
	return out.String(), code, pk
}

func appendRow(t *testing.T, p bus.Paths, row string) func() {
	return func() {
		t.Helper()
		log, err := os.ReadFile(p.Log)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.Log, append(log, row+"\n"...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// stamped is row as relay prints it: with its own line end as "offset".
func stamped(row string, end int) string {
	return strings.TrimSuffix(row, "}") + `,"offset":` + itoa(int64(end)) + "}"
}

func TestRelayBatchMatchesWatch(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(1785951264000, "worker:feat/x#s1-1", "blocked", "need input", ""))

	watched, _, code, _ := run(t, p, Request{Since: since("0"), Timeout: "1", Interval: "1"})
	if code != 0 || watched == "" {
		t.Fatalf("watch: code %d stdout %q", code, watched)
	}
	got, code, _ := relayRun(t, p, RelayRequest{Since: since("0")})
	if code != 1 {
		t.Fatalf("code = %d", code)
	}
	row := status(1785951264000, "worker:feat/x#s1-1", "blocked", "need input", "")
	if want := want(t, 1785951264000, stamped(row, len(row)+1)); got != want {
		t.Errorf("relay = %s, want %s", got, want)
	}
	if strings.Contains(watched, `"offset"`) {
		t.Errorf("watch events carry offset: %s", watched)
	}
}

func TestRelayStampsEachRowWithItsLineEnd(t *testing.T) {
	p := fixture(t)
	rows := []string{
		status(1785951264000, "worker:feat/x#s1-1", "blocked", "one", ""),
		overseerRow(1785951265000, "overseer:evil"),
		status(1785951266000, "worker:feat/x#s1-1", "done", "", ""),
	}
	writeLog(t, p, rows...)

	got, _, _ := relayRun(t, p, RelayRequest{Since: since("0")})
	var batch struct{ Events []map[string]any }
	if err := json.Unmarshal([]byte(strings.TrimSpace(got)), &batch); err != nil {
		t.Fatalf("%v in %q", err, got)
	}
	if len(batch.Events) != len(rows) {
		t.Fatalf("%d events, want %d: %s", len(batch.Events), len(rows), got)
	}
	if batch.Events[1]["refused"] == nil {
		t.Fatalf("overseer row was not refused: %v", batch.Events[1])
	}
	end := 0
	for i, row := range rows {
		end += len(row) + 1
		if off, _ := batch.Events[i]["offset"].(float64); int(off) != end {
			t.Errorf("event %d offset = %v, want %d", i, batch.Events[i]["offset"], end)
		}
	}
}

func TestRelayAdvancesItsCursorInMemory(t *testing.T) {
	p := fixture(t)
	first := status(1785951264000, "worker:feat/x#s1-1", "blocked", "one", "")
	second := status(1785951265000, "worker:feat/x#s1-1", "blocked", "two", "")
	writeLog(t, p, first)

	got, _, _ := relayRun(t, p, RelayRequest{Since: since("0")}, appendRow(t, p, second))
	end1 := len(first) + 1
	if want := want(t, 1785951264000, stamped(first, end1)) + want(t, 1785951265000, stamped(second, end1+len(second)+1)); got != want {
		t.Errorf("relay = %s, want %s", got, want)
	}
}

func TestRelayHeartbeatsWhenIdle(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(1785951264000, "worker:feat/x#s1-1", "working", "", ""))

	steps := make([]func(), 16)
	for i := range steps {
		steps[i] = func() {}
	}
	got, _, pk := relayRun(t, p, RelayRequest{Since: since("0"), Heartbeat: "30"}, steps...)
	if want := `{"relay":"heartbeat","ts":` + itoa(base.UnixMilli()+30_000) + "}\n"; got != want {
		t.Errorf("relay = %q, want %q", got, want)
	}
	if len(pk.intervals) == 0 || pk.intervals[0] != "2" {
		t.Errorf("intervals = %v, want the watch default 2", pk.intervals)
	}
}

type epipeWriter struct{ writes int }

func (w *epipeWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, syscall.EPIPE
}

func TestRelayEndsOnAWriteError(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(1785951264000, "worker:feat/x#s1-1", "done", "", ""))
	w := &epipeWriter{}
	code := Relay(RelayRequest{Since: since("0")}, p, w, io.Discard, Options{
		CrewID: func() string { return "c1" },
		Clock:  clock.Clock{Now: (&park{now: base}).Now},
		Sleep:  func(string, io.Writer) error { t.Fatal("polled on after the pipe closed"); return nil },
	})
	if code != 0 || w.writes != 1 {
		t.Errorf("code %d after %d writes, want 0 after 1", code, w.writes)
	}
}

func TestRelayLeavesNoLockOrCursor(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(1785951264000, "worker:feat/x#s1-1", "done", "", ""))
	relayRun(t, p, RelayRequest{Since: since("0")})

	_ = filepath.WalkDir(p.Dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && (d.Name() == "watch.lock.d" || d.Name() == "cursor" || strings.HasPrefix(d.Name(), ".cursor")) {
			t.Errorf("relay left %s", path)
		}
		return nil
	})
}

func TestRelayRefusesWhatWatchRefuses(t *testing.T) {
	p := fixture(t)
	var errB bytes.Buffer
	code := Relay(RelayRequest{Since: since("x")}, p, io.Discard, &errB, Options{CrewID: func() string { return "c1" }})
	if code != 1 || errB.String() != "crew: --since must be an integer ms timestamp\n" {
		t.Errorf("code %d stderr %q", code, errB.String())
	}
}

// The relay annotates its own fold, so a remote batch carries the same playbook
// pointer as a local watch (#1278).
func TestRelayBatchCarriesPlaybook(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(1785951264000, "worker:feat/x#s1-1", "blocked", "stalled: no engine", "watchdog"))
	got, code, _ := relayRun(t, p, RelayRequest{Since: since("0")})
	if code != 1 {
		t.Fatalf("code = %d", code)
	}
	if !strings.Contains(got, `"playbook":"dispatcher:watchdog"`) {
		t.Errorf("relay = %s, want the watchdog playbook", got)
	}
}

// A fold of many spilled msgs must not outgrow the line its reader scans, or
// the reader stops with ErrTooLong and the cursor never moves: past the budget
// the rows keep their head and gain a body_note.
func TestRelayBoundsTheSpilledBodiesItExpands(t *testing.T) {
	t.Run("ascii", func(t *testing.T) { relayBound(t, strings.Repeat("x", 200<<10)) })
	// The output encoder makes each of these 2-byte soft hyphens visible as
	// `\u{00AD}`, 9 bytes once JSON-escaped: 4.5x the stored body.
	t.Run("hidden code points", func(t *testing.T) { relayBound(t, strings.Repeat(string(rune(0xad)), 128<<10)) })
}

func relayBound(t *testing.T, body string) {
	t.Helper()
	p := fixture(t)
	const n = 80 // 80 × 200 KiB is 16 MiB: the old unbounded expansion filled maxRelayLine
	const first = int64(1785951264000)
	shown, _ := invisible.Value(body).(string)
	var rows []string
	for i := range int64(n) {
		rel, err := spill.Write(p.CrewDir("c1"), first+i, body)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, `{"ts":`+itoa(first+i)+`,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"dispatcher:c1","kind":"msg","body":"head","body_file":`+quote(rel)+"}")
	}
	writeLog(t, p, rows...)

	got, code, _ := relayRun(t, p, RelayRequest{Since: since("0")})
	if code != 1 {
		t.Fatalf("code = %d", code)
	}
	line := strings.TrimSuffix(got, "\n")
	if len(line) >= bus.RelayLineMax || strings.Contains(line, "\n") {
		t.Fatalf("relay wrote %d bytes, want one line under %d", len(line), bus.RelayLineMax)
	}
	var batch struct {
		Cursor int64 `json:"cursor"`
		Events []struct {
			Body     string `json:"body"`
			BodyNote string `json:"body_note"`
			BodyFile string `json:"body_file"`
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(line), &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Cursor != first+n-1 || len(batch.Events) != n {
		t.Fatalf("cursor %d with %d events, want the whole batch", batch.Cursor, len(batch.Events))
	}
	expanded, capped := 0, 0
	for _, e := range batch.Events {
		switch {
		case e.Body == shown && e.BodyNote == "":
			expanded++
		case e.Body == "head" && strings.Contains(e.BodyNote, "budget") && e.BodyFile != "":
			capped++
		default:
			t.Fatalf("event neither expanded nor capped: body %.10q note %q", e.Body, e.BodyNote)
		}
	}
	if expanded == 0 || capped == 0 || expanded+capped != n {
		t.Fatalf("%d expanded, %d capped of %d", expanded, capped, n)
	}
}
