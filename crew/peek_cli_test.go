package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

const (
	peekMe    = "worker:feat/x#s1-1"
	peekOther = "worker:feat/x#s2-2"
)

func peekRow(ts int, from, to, body string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"msg","from":%q,"to":%q,"body":%q}`, ts, from, to, body)
}

func appendRow(t *testing.T, logPath, row string) {
	t.Helper()
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(row + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// peeker is a repo bus plus a runner for it; every peek keeps its own cursor.
func peeker(t *testing.T, first string) (peek func(agent string) string, await func(agent string) string, logPath string) {
	t.Helper()
	first += "\n"
	repo, logPath := repoWithLog(t, &first, 0o644)
	t.Setenv("CREW_ID", "c1")
	unsetenv(t, "CREW_CLOCK")
	peek = func(agent string) string {
		t.Helper()
		out, stderr, code := runCrew(t, repo, "peek", agent)
		if code != 0 || stderr != "" {
			t.Fatalf("peek: code %d stderr %q", code, stderr)
		}
		return out
	}
	await = func(agent string) string {
		t.Helper()
		out, _, code := runCrew(t, repo, "await", agent, "--timeout", "0")
		if code != 0 {
			t.Fatalf("await: code %d", code)
		}
		return out
	}
	return peek, await, logPath
}

func TestPeekDrainsThenPrintsOnlyWhatIsNew(t *testing.T) {
	a := peekRow(1000, "dispatcher:c1", peekMe, "first")
	peek, _, logPath := peeker(t, a)

	if out := peek(peekMe); !sameRow(t, out, a) {
		t.Fatalf("first peek = %q, want the seeded row", out)
	}
	if out := peek(peekMe); out != "" {
		t.Fatalf("second peek = %q, want nothing", out)
	}
	b := peekRow(2000, "dispatcher:c1", peekMe, "second")
	appendRow(t, logPath, b)
	if out := peek(peekMe); !sameRow(t, out, b) {
		t.Fatalf("peek after a new msg = %q, want only it", out)
	}
	if out := peek(peekMe); out != "" {
		t.Fatalf("peek after that = %q, want nothing", out)
	}
}

// The cursor is per sender, so a msg older than one already handed that never
// reached this session is still printed.
func TestPeekPrintsAnOlderNeverHandedMsg(t *testing.T) {
	newer := peekRow(5000, "dispatcher:c1", peekMe, "newer")
	peek, _, logPath := peeker(t, newer)
	peek(peekMe)

	older := peekRow(1000, "role:feat/x:reviewer", peekMe, "older")
	appendRow(t, logPath, older)
	if out := peek(peekMe); !sameRow(t, out, older) {
		t.Fatalf("peek = %q, want the older never-handed msg", out)
	}
}

func TestPeekAndAwaitNeverRepeatEachOther(t *testing.T) {
	a := peekRow(1000, "dispatcher:c1", peekMe, "first")
	peek, await, logPath := peeker(t, a)

	if out := await(peekMe); !sameRow(t, out, a) {
		t.Fatalf("await = %q, want the seeded row", out)
	}
	if out := peek(peekMe); out != "" {
		t.Fatalf("peek after await = %q, want nothing", out)
	}
	b := peekRow(2000, "dispatcher:c1", peekMe, "second")
	appendRow(t, logPath, b)
	if out := peek(peekMe); !sameRow(t, out, b) {
		t.Fatalf("peek = %q, want the second msg", out)
	}
	if out := await(peekMe); out != "" {
		t.Fatalf("await after peek = %q, want nothing", out)
	}
}

func TestPeekSessionsKeepSeparateCursors(t *testing.T) {
	a := peekRow(1000, "dispatcher:c1", "*", "broadcast")
	peek, _, _ := peeker(t, a)

	if out := peek(peekMe); !sameRow(t, out, a) {
		t.Fatalf("first session = %q", out)
	}
	if out := peek(peekOther); !sameRow(t, out, a) {
		t.Fatalf("second session = %q, want the broadcast too", out)
	}
	if out := peek(peekMe); out != "" {
		t.Fatalf("first session again = %q, want nothing", out)
	}
}

func TestPeekNeedsASessionId(t *testing.T) {
	a := peekRow(1000, "dispatcher:c1", peekMe, "x")
	repo, _ := repoWithLog(t, &a, 0o644)
	for _, agent := range []string{"worker:feat/x", "dispatcher:c1"} {
		_, stderr, code := runCrew(t, repo, "peek", agent)
		if code != exitFailure || !strings.Contains(stderr, "crew: peek: needs a worker session id") {
			t.Errorf("%s: code %d stderr %q", agent, code, stderr)
		}
	}
}
