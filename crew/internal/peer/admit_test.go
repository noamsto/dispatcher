package peer

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
)

// family is a ZWJ emoji sequence: its joiners build the emoji, so they are not hidden.
const family = "\U0001F468\u200D\U0001F469\u200D\U0001F467"

var testNow = time.UnixMilli(1_790_000_000_000)

func ms(d time.Duration) int64 { return testNow.Add(-d).UnixMilli() }

// writeLines appends each line plus a newline and returns the offset past each.
func writeLines(t *testing.T, path string, lines ...string) []int64 {
	t.Helper()
	var off int64
	if st, err := os.Stat(path); err == nil {
		off = st.Size()
	}
	var ends []int64
	for _, l := range lines {
		appendRaw(t, path, l+"\n")
		off += int64(len(l) + 1)
		ends = append(ends, off)
	}
	return ends
}

func TestExportMissingLog(t *testing.T) {
	rows, cursor, more, epoch, err := Export(filepath.Join(t.TempDir(), "events.jsonl"), 0, "", "halo", testNow)
	if err != nil || len(rows) != 0 || cursor != 0 || more || epoch != "" {
		t.Fatalf("Export = %v, %d, %v, %q, %v; want nothing, 0", rows, cursor, more, epoch, err)
	}
}

func TestExportSelectsRows(t *testing.T) {
	p := newBus(t)
	now := ms(time.Minute)
	ends := writeLines(t, p.Log,
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-x","pid":123}`, now),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","session":"s1-2","worker_id":"feat/42-x#s1-2","engine":"claude","model":"opus","host":"mbp","title":"Do <x>","name":"iris","also_closes":[43]}`, now),
		fmt.Sprintf(`{"ts":%d,"kind":"reap","branch":"feat/41-y","pr":"7","pr_state":"MERGED","worktree":"/w/41"}`, now),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"hi"}`, now),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:other","body":"no"}`, now),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"status","from":"worker:feat/42-x","state":"working"}`, now),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","from":"dispatcher:c1","branch":"feat/9-z"}`, now),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/8-old"}`, ms(25*time.Hour)),
	)
	appendRaw(t, p.Log, fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"reap","bra`, now))

	rows, cursor, more, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{ends[0], json.RawMessage(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-x"}`, now))},
		{ends[1], json.RawMessage(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","session":"s1-2","worker_id":"feat/42-x#s1-2","host":"mbp","title":"Do <x>","name":"iris","also_closes":[43]}`, now))},
		{ends[2], json.RawMessage(fmt.Sprintf(`{"ts":%d,"kind":"reap","branch":"feat/41-y"}`, now))},
		{ends[3], json.RawMessage(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"hi"}`, now))},
	}
	assertRows(t, rows, want)
	if cursor != ends[7] || more {
		t.Errorf("cursor, more = %d, %v; want %d, false", cursor, more, ends[7])
	}

	rows, again, more, _, err := Export(p.Log, cursor, "", "halo", testNow)
	if err != nil || len(rows) != 0 || again != cursor || more {
		t.Errorf("second Export = %v, %d, %v, %v; want nothing at %d", rows, again, more, err, cursor)
	}
}

func assertRows(t *testing.T, got, want []Entry) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d:\n%s", len(got), len(want), rowsText(got))
	}
	for i := range want {
		if got[i].Seq != want[i].Seq || string(got[i].Row) != string(want[i].Row) {
			t.Errorf("row %d = %d %s\nwant      %d %s", i, got[i].Seq, got[i].Row, want[i].Seq, want[i].Row)
		}
	}
}

func rowsText(rows []Entry) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%d %s\n", r.Seq, r.Row)
	}
	return b.String()
}

func msgLine(body string) string {
	b, _ := json.Marshal(body)
	return fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":%s}`, ms(0), b)
}

func TestExportStripsBodyControl(t *testing.T) {
	p := newBus(t)
	writeLines(t, p.Log, msgLine("a\x01b\nc\td\u0085e"))
	rows, _, _, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil || len(rows) != 1 {
		t.Fatalf("Export = %v, %v", rows, err)
	}
	var row struct{ Body string }
	if err := json.Unmarshal(rows[0].Row, &row); err != nil || row.Body != "ab\nc\tde" {
		t.Errorf("body = %q, %v; want %q", row.Body, err, "ab\nc\tde")
	}
}

func TestExportDropsInvisibleFromBodyAndTitle(t *testing.T) {
	p := newBus(t)
	writeLines(t, p.Log,
		msgLine("a\u200bb "+family),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","title":"Do\u200b x"}`, ms(0)),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"claim-issue","issue":"43","branch":"feat/43-\u200bx"}`, ms(0)),
	)
	rows, _, _, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil || len(rows) != 2 {
		t.Fatalf("Export = %s, %v; want the msg and the dispatch, not the claim-issue", rowsText(rows), err)
	}
	var msg struct{ Body string }
	if err := json.Unmarshal(rows[0].Row, &msg); err != nil || msg.Body != "ab "+family {
		t.Errorf("body = %q, %v; want %q", msg.Body, err, "ab "+family)
	}
	var dispatch struct{ Title string }
	if err := json.Unmarshal(rows[1].Row, &dispatch); err != nil || dispatch.Title != "Do x" {
		t.Errorf("title = %q, %v; want %q", dispatch.Title, err, "Do x")
	}
}

func TestExportSkipsOversizeRow(t *testing.T) {
	p := newBus(t)
	ends := writeLines(t, p.Log,
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-%s"}`, ms(0), strings.Repeat("x", MaxRow)),
		msgLine("after"),
	)
	rows, cursor, _, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil || len(rows) != 1 || rows[0].Seq != ends[1] || cursor != ends[1] {
		t.Fatalf("Export = %s, %d, %v; want only the msg, cursor %d", rowsText(rows), cursor, err, ends[1])
	}
}

func TestExportShortensALongTitle(t *testing.T) {
	p := newBus(t)
	long := strings.Repeat("é", MaxRow)
	writeLines(t, p.Log,
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","title":%q}`, ms(0), long),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/43-%s","title":%q}`, ms(0), strings.Repeat("y", MaxRow), long),
	)
	rows, _, _, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil || len(rows) != 1 {
		t.Fatalf("Export = %s, %v; want only the row whose title alone was too long", rowsText(rows), err)
	}
	if len(rows[0].Row) > MaxRow {
		t.Errorf("row is %d bytes, over MaxRow", len(rows[0].Row))
	}
	var row struct{ Branch, Title string }
	if err := json.Unmarshal(rows[0].Row, &row); err != nil {
		t.Fatal(err)
	}
	if row.Branch != "feat/42-x" || row.Title == "" || !utf8.ValidString(row.Title) || !strings.HasPrefix(long, row.Title) {
		t.Errorf("row = %+v; want feat/42-x with a shortened whole-rune title", row)
	}
}

// A title cut inside a ZWJ sequence must not leave a trailing joiner, which
// Admit would refuse, costing the peer the claim.
func TestExportShortensAnEmojiTitle(t *testing.T) {
	long := strings.Repeat(family, MaxRow/len(family)+1)
	for pad := range len(family) {
		p := newBus(t)
		writeLines(t, p.Log, fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/42-%s","title":%q}`,
			ms(0), strings.Repeat("x", pad), long))
		rows, _, _, _, err := Export(p.Log, 0, "", "halo", testNow)
		if err != nil || len(rows) != 1 {
			t.Fatalf("pad %d: Export = %s, %v; want the row", pad, rowsText(rows), err)
		}
		var row struct{ Title string }
		if err := json.Unmarshal(rows[0].Row, &row); err != nil || row.Title == "" || invisible.Has(row.Title) {
			t.Errorf("pad %d: title %q, %v", pad, row.Title, err)
		}
	}
}

func TestExportTruncatesAtMaxRows(t *testing.T) {
	p := newBus(t)
	lines := make([]string, MaxRows+1)
	for i := range lines {
		lines[i] = msgLine(fmt.Sprint(i))
	}
	ends := writeLines(t, p.Log, lines...)
	rows, cursor, more, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil || len(rows) != MaxRows || !more || cursor != ends[MaxRows-1] {
		t.Fatalf("Export = %d rows, cursor %d, more %v, %v; want %d, %d, true", len(rows), cursor, more, err, MaxRows, ends[MaxRows-1])
	}
	rows, cursor, more, _, err = Export(p.Log, cursor, "", "halo", testNow)
	if err != nil || len(rows) != 1 || more || cursor != ends[MaxRows] {
		t.Fatalf("rest = %d rows, cursor %d, more %v, %v", len(rows), cursor, more, err)
	}
}

func TestExportTruncatesAtMaxBatch(t *testing.T) {
	p := newBus(t)
	lines := make([]string, 150)
	for i := range lines {
		lines[i] = msgLine(strings.Repeat("b", 3000))
	}
	writeLines(t, p.Log, lines...)
	rows, cursor, more, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil || !more || len(rows) == 0 || len(rows) == len(lines) {
		t.Fatalf("Export = %d rows, more %v, %v; want a truncated batch", len(rows), more, err)
	}
	size := 0
	for _, r := range rows {
		size += len(r.Row)
	}
	if size > MaxBatch || size+len(rows[0].Row) <= MaxBatch {
		t.Errorf("batch is %d bytes; want the most rows within %d", size, MaxBatch)
	}
	if cursor != rows[len(rows)-1].Seq {
		t.Errorf("cursor = %d, want the last row's seq %d", cursor, rows[len(rows)-1].Seq)
	}
}

func TestExportSinceBeyondSizeReadsFromStart(t *testing.T) {
	p := newBus(t)
	ends := writeLines(t, p.Log, msgLine("one"))
	rows, cursor, _, _, err := Export(p.Log, 1<<30, "", "halo", testNow)
	if err != nil || len(rows) != 1 || cursor != ends[0] {
		t.Fatalf("Export = %s, %d, %v; want the one row", rowsText(rows), cursor, err)
	}
}

// epochs is the log's epoch from LogEpoch and from Export, which must agree.
func epochs(t *testing.T, log string) string {
	t.Helper()
	got, err := bus.LogEpoch(log)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, exported, err := Export(log, 0, "", "halo", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if exported != got {
		t.Fatalf("Export epoch %q, LogEpoch %q", exported, got)
	}
	return got
}

func TestExportEpoch(t *testing.T) {
	p := newBus(t)
	if e := epochs(t, filepath.Join(t.TempDir(), "missing.jsonl")); e != "" {
		t.Errorf("missing log epoch %q, want unknown", e)
	}
	if e := epochs(t, p.Log); e != "" {
		t.Errorf("empty log epoch %q, want unknown", e)
	}
	appendRaw(t, p.Log, msgLine("one"))
	if e := epochs(t, p.Log); e != "" {
		t.Errorf("partial first line epoch %q, want unknown", e)
	}
	appendRaw(t, p.Log, "\n")
	first := epochs(t, p.Log)
	if len(first) != 32 {
		t.Fatalf("epoch %q, want 32 hex", first)
	}
	writeLines(t, p.Log, msgLine("two"))
	if e := epochs(t, p.Log); e != first {
		t.Errorf("appended log epoch %q, want %q", e, first)
	}

	if err := os.WriteFile(p.Log, []byte(msgLine("other")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rewritten := epochs(t, p.Log)
	if rewritten == first || rewritten == "" {
		t.Errorf("rewritten log epoch %q, want a new one", rewritten)
	}

	tmp := p.Log + ".new"
	if err := os.WriteFile(tmp, []byte(msgLine("other")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, p.Log); err != nil {
		t.Fatal(err)
	}
	if e := epochs(t, p.Log); e == rewritten || e == "" {
		t.Errorf("replaced log with the same content: epoch %q, want a new one", e)
	}
}

func TestEpochOfALineAtTheBusCap(t *testing.T) {
	p := newBus(t)
	appendRaw(t, p.Log, strings.Repeat("x", bus.LineMax)+"\n")
	if e := epochs(t, p.Log); e == "" {
		t.Error("a first line of exactly bus.LineMax bytes left the epoch unknown")
	}
}

func TestExportRestartsOnChangedEpoch(t *testing.T) {
	p := newBus(t)
	ends := writeLines(t, p.Log, msgLine("one"), msgLine("two"))
	current, err := bus.LogEpoch(p.Log)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Repeat("0", 32)
	rows, cursor, _, epoch, err := Export(p.Log, ends[1], stale, "halo", testNow)
	if err != nil || len(rows) != 2 || rows[0].Seq != ends[0] || cursor != ends[1] || epoch != current {
		t.Fatalf("stale epoch: Export = %s, %d, %q, %v; want both rows from 0", rowsText(rows), cursor, epoch, err)
	}
	for _, since := range []string{current, ""} {
		rows, cursor, _, _, err := Export(p.Log, ends[0], since, "halo", testNow)
		if err != nil || len(rows) != 1 || rows[0].Seq != ends[1] || cursor != ends[1] {
			t.Errorf("since epoch %q: Export = %s, %d, %v; want only the row after since", since, rowsText(rows), cursor, err)
		}
	}
}

func TestExportSkipsFutureRowsOfEveryKind(t *testing.T) {
	p := newBus(t)
	future := testNow.Add(maxSkew + time.Second).UnixMilli()
	inRange := ms(time.Minute)
	ends := writeLines(t, p.Log,
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-x"}`, future),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x"}`, future),
		fmt.Sprintf(`{"ts":%d,"kind":"reap","branch":"feat/42-x"}`, future),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"future"}`, future),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"old"}`, ms(25*time.Hour)),
		fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"ok"}`, inRange),
	)
	rows, _, _, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{ends[5], json.RawMessage(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"ok"}`, inRange))}}
	assertRows(t, rows, want)
}

func TestAdmit(t *testing.T) {
	// The fixtures' placeholder ts values stand for a current row.
	current := strings.NewReplacer(`"ts":1,`, fmt.Sprintf(`"ts":%d,`, ms(0)), `"ts":5`, fmt.Sprintf(`"ts":%d`, ms(0)))
	long := strings.Repeat("t", MaxRow)
	for _, c := range []struct {
		name, row, reason, want string
	}{
		// worker
		{name: "worker sender", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"worker:feat/x","to":"peer:halo","body":"x"}`, reason: "worker"},
		{name: "role sender", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"role:critic","to":"peer:halo","body":"x"}`, reason: "worker"},
		{name: "status kind", row: `{"ts":1,"crew_id":"c1","kind":"status","state":"working"}`, reason: "worker"},
		{name: "claim kind", row: `{"ts":1,"crew_id":"c1","kind":"claim","branch":"feat/x"}`, reason: "worker"},
		{name: "resume kind", row: `{"ts":1,"crew_id":"c1","kind":"resume"}`, reason: "worker"},
		{name: "nudge kind", row: `{"ts":1,"crew_id":"c1","kind":"nudge"}`, reason: "worker"},
		{name: "unknown kind", row: `{"ts":1,"crew_id":"c1","kind":"bogus"}`, reason: "worker"},
		{name: "pr_event kind", row: `{"ts":1,"crew_id":"c1","kind":"pr_event","from":"pr-monitor:noamsto/dispatcher#1","to":"dispatcher:c1","body":{"event":"check_failed"}}`, reason: "local"},
		// identity
		{name: "dispatch with from", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","from":"dispatcher:c1","branch":"feat/x"}`, reason: "identity"},
		{name: "reap with from", row: `{"ts":1,"kind":"reap","from":"dispatcher:c1","branch":"feat/x"}`, reason: "identity"},
		{name: "msg from another crew", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"dispatcher:c2","to":"peer:halo","body":"x"}`, reason: "identity"},
		{name: "msg to another host", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:other","body":"x"}`, reason: "identity"},
		{name: "msg without crew", row: `{"ts":1,"kind":"msg","from":"dispatcher:","to":"peer:halo","body":"x"}`, reason: "identity"},
		{name: "claim-issue bad crew", row: `{"ts":1,"crew_id":"../x","kind":"claim-issue","issue":"42","branch":"feat/42-x"}`, reason: "identity"},
		{name: "dispatch without crew", row: `{"ts":1,"kind":"dispatch","branch":"feat/x"}`, reason: "identity"},
		// oversize
		{name: "row over MaxRow", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","title":"` + long + `"}`, reason: "oversize"},
		{name: "body over MaxBody", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"` + strings.Repeat("b", MaxBody+1) + `"}`, reason: "oversize"},
		// control
		{name: "escape in branch", row: `{"ts":1,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/\u001b[31m"}`, reason: "control"},
		{name: "C1 in title", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","title":"a\u0085b"}`, reason: "control"},
		{name: "bell in body", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"a\u0007"}`, reason: "control"},
		{name: "newline in branch", row: `{"ts":1,"kind":"reap","branch":"feat/x\ny"}`, reason: "control"},
		{name: "DEL in also_closes", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","also_closes":["4\u007f"]}`, reason: "control"},
		{name: "zero-width in branch", row: `{"ts":1,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-\u200bx"}`, reason: "control"},
		{name: "bidi override in body", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"a\u202eb"}`, reason: "control"},
		{name: "tag in title", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","title":"a\udb40\udc41"}`, reason: "control"},
		{name: "zero-width in also_closes", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","also_closes":["4\u200b"]}`, reason: "control"},
		// malformed
		{name: "ts a string", row: `{"ts":"1","kind":"reap","branch":"feat/x"}`, reason: "malformed"},
		{name: "ts a float", row: `{"ts":1.5,"kind":"reap","branch":"feat/x"}`, reason: "malformed"},
		{name: "row an array", row: `[{"kind":"reap"}]`, reason: "malformed"},
		{name: "row null", row: `null`, reason: "malformed"},
		{name: "trailing value", row: `{"kind":"reap"} {}`, reason: "malformed"},
		{name: "invalid utf-8", row: "{\"ts\":1,\"kind\":\"reap\",\"branch\":\"feat/\xff\"}", reason: "malformed"},
		{name: "no kind", row: `{"ts":1,"branch":"feat/x"}`, reason: "malformed"},
		{name: "remote a string", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","remote":"yes"}`, reason: "malformed"},
		{name: "also_closes a string", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","also_closes":"42"}`, reason: "malformed"},
		{name: "also_closes object item", row: `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","also_closes":[{}]}`, reason: "malformed"},
		{name: "issue a bool", row: `{"ts":1,"crew_id":"c1","kind":"claim-issue","issue":true,"branch":"feat/x"}`, reason: "malformed"},
		{name: "body a number", row: `{"ts":1,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":7}`, reason: "malformed"},
		// accepted, projected
		{
			name: "reap row as crew reap writes it",
			row:  `{"ts":5,"kind":"reap","branch":"feat/42-x","pr":"7","pr_state":"MERGED","worktree":"/w/42","issues":["42"]}`,
			want: `{"ts":5,"kind":"reap","branch":"feat/42-x"}`,
		},
		{
			name: "msg with newline and tab",
			row:  `{"ts":5,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"a\nb\tc","extra":1}`,
			want: `{"ts":5,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"a\nb\tc"}`,
		},
		{
			name: "msg with a ZWJ emoji",
			row:  `{"ts":5,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"hi ` + family + `"}`,
			want: `{"ts":5,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"peer:halo","body":"hi ` + family + `"}`,
		},
		{
			name: "claim-issue as dispatch.sh writes it",
			row:  `{"ts":5,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-x","pid":4242}`,
			want: `{"ts":5,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-x"}`,
		},
		{
			name: "claim-issue numeric issue",
			row:  `{"branch":"feat/42-x","issue":42,"kind":"claim-issue","crew_id":"c1","ts":5}`,
			want: `{"ts":5,"crew_id":"c1","kind":"claim-issue","issue":42,"branch":"feat/42-x"}`,
		},
		{
			name: "dispatch as dispatch.sh writes it",
			row: `{"ts":5,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","session":"s1-2","worker_id":"feat/42-x#s1-2","engine":"claude","model":"opus",` +
				`"tier":"standard","effort":"medium","shape":"solo","task_kind":"feat","host":"mbp","title":"Fix <a> & b","plan":"","resume":false,"owner_auth":false,` +
				`"engine_session":null,"name":"iris","also_closes":[646],"chrome":true}`,
			want: `{"ts":5,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","session":"s1-2","worker_id":"feat/42-x#s1-2","host":"mbp","title":"Fix <a> & b","name":"iris","also_closes":[646]}`,
		},
		{
			name: "dispatch string also_closes and remote",
			row:  `{"ts":5,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","host":"mini","remote":true,"also_closes":["646"]}`,
			want: `{"ts":5,"crew_id":"c1","kind":"dispatch","branch":"feat/42-x","host":"mini","remote":true,"also_closes":["646"]}`,
		},
		{
			name: "reap of a migrated worker keeps migrated_to",
			row:  `{"ts":5,"kind":"reap","branch":"feat/42-x","pr":"","worktree":"/w","migrated_to":"mini"}`,
			want: `{"ts":5,"kind":"reap","branch":"feat/42-x","migrated_to":"mini"}`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			row, reason := Admit(Entry{Seq: 10, Row: json.RawMessage(current.Replace(c.row))}, "halo", testNow)
			if want := current.Replace(c.want); reason != c.reason || string(row) != want {
				t.Errorf("Admit = %s, %q; want %s, %q", row, reason, want, c.reason)
			}
		})
	}
}

func TestAdmitDecision(t *testing.T) {
	row := func(from, body string) string {
		b, _ := json.Marshal(body)
		return fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"decision","from":%q,"body":%s}`, ms(0), from, b)
	}
	for _, c := range []struct {
		name, row, reason string
		want              bool
	}{
		{name: "dispatcher", row: row("dispatcher:c1", "use sqlite"), want: true},
		{name: "newline in body", row: row("dispatcher:c1", "a\nb"), want: true},
		{name: "worker sender", row: row("worker:x", "use sqlite"), reason: "worker"},
		{name: "role sender", row: row("role:b:r", "use sqlite"), reason: "worker"},
		{name: "another crew", row: row("dispatcher:other", "use sqlite"), reason: "identity"},
		{name: "no from", row: fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"decision","body":"x"}`, ms(0)), reason: "identity"},
		{name: "escape in body", row: row("dispatcher:c1", "a\x1bb"), reason: "control"},
		{name: "bidi override in body", row: row("dispatcher:c1", "a\u202eb"), reason: "control"},
		{name: "zero-width in body", row: row("dispatcher:c1", "a\u200bb"), reason: "control"},
		{name: "body over MaxBody", row: row("dispatcher:c1", strings.Repeat("b", MaxBody+1)), reason: "oversize"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, reason := Admit(Entry{Seq: 10, Row: json.RawMessage(c.row)}, "halo", testNow)
			if reason != c.reason || (got != nil) != c.want {
				t.Fatalf("Admit = %s, %q; want admitted %v, reason %q", got, reason, c.want, c.reason)
			}
			if c.want && !strings.HasPrefix(string(got), fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"decision","from":"dispatcher:c1","body":`, ms(0))) {
				t.Errorf("projection = %s, not in allowlist order", got)
			}
		})
	}
}

func TestExportDecision(t *testing.T) {
	p := newBus(t)
	line := func(from, body string) string {
		b, _ := json.Marshal(body)
		return fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"decision","from":%q,"body":%s}`, ms(0), from, b)
	}
	ends := writeLines(t, p.Log, line("dispatcher:c1", "use\x07 sql\u200bite"), line("worker:x", "no"))
	rows, _, _, _, err := Export(p.Log, 0, "", "halo", testNow)
	if err != nil {
		t.Fatal(err)
	}
	assertRows(t, rows, []Entry{{ends[0], json.RawMessage(line("dispatcher:c1", "use sqlite"))}})
}

func TestAdmitRefusesAFarFutureTS(t *testing.T) {
	for _, c := range []struct {
		name   string
		ts     int64
		reason string
	}{
		{"a minute ahead", testNow.Add(time.Minute).UnixMilli(), ""},
		{"at maxSkew", testNow.Add(maxSkew).UnixMilli(), ""},
		{"past maxSkew", testNow.Add(maxSkew + time.Millisecond).UnixMilli(), "malformed"},
		{"an hour ahead", testNow.Add(time.Hour).UnixMilli(), "malformed"},
		{"a century ahead", testNow.Add(100 * 365 * 24 * time.Hour).UnixMilli(), "malformed"},
		{"MaxInt64", math.MaxInt64, "malformed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			row := fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-x"}`, c.ts)
			if _, reason := Admit(Entry{Seq: 10, Row: json.RawMessage(row)}, "halo", testNow); reason != c.reason {
				t.Errorf("reason = %q, want %q", reason, c.reason)
			}
		})
	}
}

func TestAdmitRefusesAStaleOrUndatedRow(t *testing.T) {
	for _, c := range []struct {
		name, row, reason string
	}{
		{"just past the window", fmt.Sprintf(`{"ts":%d,"kind":"reap","branch":"feat/x"}`, ms(keepFor+time.Millisecond)), "stale"},
		{"at the window edge", fmt.Sprintf(`{"ts":%d,"kind":"reap","branch":"feat/x"}`, ms(keepFor)), ""},
		{"no ts", `{"crew_id":"c1","kind":"claim-issue","issue":"42","branch":"feat/42-x"}`, "stale"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, reason := Admit(Entry{Seq: 10, Row: json.RawMessage(c.row)}, "halo", testNow); reason != c.reason {
				t.Errorf("reason = %q, want %q", reason, c.reason)
			}
		})
	}
}

func TestAdmitRefusesANonPositiveSeq(t *testing.T) {
	if _, reason := Admit(Entry{Seq: 0, Row: json.RawMessage(`{"ts":1,"kind":"reap","branch":"feat/x"}`)}, "halo", testNow); reason != "malformed" {
		t.Errorf("reason = %q, want malformed", reason)
	}
}

func TestExportRowDropsPREventAsLocal(t *testing.T) {
	row := fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"pr_event","from":"pr-monitor:noamsto/dispatcher#1","to":"dispatcher:c1","body":{"event":"check_failed"}}`, time.Now().UnixMilli())
	if _, reason := exportRow([]byte(row), 1, "halo", time.Now()); reason != "local" {
		t.Errorf("exportRow reason = %q, want local", reason)
	}
}

func TestKnownReasonsKeepsLocal(t *testing.T) {
	if got := knownReasons(map[string]int{"local": 2, "bogus": 1}); !reflect.DeepEqual(got, map[string]int{"local": 2, "other": 1}) {
		t.Errorf("knownReasons = %v, want map[local:2 other:1]", got)
	}
}

func TestExportDrop(t *testing.T) {
	for name, tc := range map[string]struct{ row, want string }{
		"crlf body": {DecisionRow(ms(0), "c1", "a\r\nb"), ""},
		"oversize":  {DecisionRow(ms(0), "c1", strings.Repeat("abcdefg\n", 437)), "oversize"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ExportDrop(tc.row, "halo", testNow); got != tc.want {
				t.Errorf("ExportDrop = %q, want %q", got, tc.want)
			}
		})
	}
}
