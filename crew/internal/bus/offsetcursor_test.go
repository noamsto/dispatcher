package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestEpochUnknownWithoutFirstLine(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, log, `{"a":1}`)
	if g, err := LogEpoch(log); g != "" || err != nil {
		t.Fatalf("LogEpoch = %q, %v; want empty", g, err)
	}
	if g, err := LogEpoch(log + ".gone"); g != "" || err != nil {
		t.Fatalf("missing LogEpoch = %q, %v; want empty", g, err)
	}
	appendTo(t, log, "\n")
	if g, _ := LogEpoch(log); g == "" {
		t.Fatal("complete first line should give an epoch")
	}
}

func TestOffsetCursorResume(t *testing.T) {
	const row1, row2 = `{"n":1}` + "\n", `{"n":2}` + "\n"
	newLog := func(t *testing.T, content string) (string, OffsetCursor) {
		t.Helper()
		log := filepath.Join(t.TempDir(), "events.jsonl")
		writeFile(t, log, content)
		c, err := Position(log)
		if err != nil {
			t.Fatal(err)
		}
		return log, c
	}
	check := func(t *testing.T, log string, c OffsetCursor, from int64, reset bool) {
		t.Helper()
		gotFrom, gotReset, err := Resume(log, c)
		if err != nil || gotFrom != from || gotReset != reset {
			t.Fatalf("Resume = %d, %v, %v; want %d, %v", gotFrom, gotReset, err, from, reset)
		}
	}

	t.Run("append", func(t *testing.T) {
		log, c := newLog(t, row1)
		appendTo(t, log, row2)
		check(t, log, c, int64(len(row1)), false)
	})
	t.Run("rename replace", func(t *testing.T) {
		log, c := newLog(t, row1+row2)
		next := log + ".new"
		writeFile(t, next, `{"n":9}`+"\n"+row2)
		if err := os.Rename(next, log); err != nil {
			t.Fatal(err)
		}
		check(t, log, c, 0, true)
	})
	t.Run("truncate and rewrite", func(t *testing.T) {
		log, c := newLog(t, row1+row2)
		writeFile(t, log, `{"n":9}`+"\n"+row2)
		check(t, log, c, 0, true)
	})
	t.Run("truncated below offset", func(t *testing.T) {
		log, c := newLog(t, row1+row2)
		if err := os.Truncate(log, 0); err != nil {
			t.Fatal(err)
		}
		check(t, log, c, 0, true)
	})
	t.Run("first row after empty", func(t *testing.T) {
		log, c := newLog(t, "")
		if c != (OffsetCursor{}) {
			t.Fatalf("empty Position = %+v", c)
		}
		appendTo(t, log, row1)
		check(t, log, c, 0, false)
	})
	t.Run("missing log", func(t *testing.T) {
		check(t, filepath.Join(t.TempDir(), "gone"), OffsetCursor{Gen: "g", Off: 42}, 42, false)
	})
	t.Run("empty gen on empty log", func(t *testing.T) {
		log, _ := newLog(t, "")
		check(t, log, OffsetCursor{}, 0, false)
	})
}

func TestOffsetCursorKilledWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "offset-cursor")
	want := OffsetCursor{Gen: "abc123", Off: 77}
	if err := WriteOffsetCursor(dir, path, want); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ".offset-cursor.partial"), `{"gen":"ab`)
	if got, ok := ReadOffsetCursor(path); !ok || got != want {
		t.Fatalf("ReadOffsetCursor = %+v, %v; want %+v", got, ok, want)
	}
	if _, ok := ReadOffsetCursor(filepath.Join(dir, "none")); ok {
		t.Fatal("missing cursor reported present")
	}

	blocked := filepath.Join(dir, "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteOffsetCursor(dir, blocked, OffsetCursor{Gen: "x", Off: 1}); err == nil {
		t.Fatal("rename onto a non-empty directory should fail")
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".offset-cursor.*"))
	if len(left) != 1 || !strings.HasSuffix(left[0], ".partial") {
		t.Fatalf("temps left = %v, want only the planted partial", left)
	}
	if got, ok := ReadOffsetCursor(path); !ok || got != want {
		t.Fatalf("old cursor changed: %+v, %v", got, ok)
	}
}

func TestPositionCompleteLinesOnly(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.jsonl")
	if c, err := Position(log); err != nil || c != (OffsetCursor{}) {
		t.Fatalf("missing log Position = %+v, %v", c, err)
	}
	writeFile(t, log, `{"n":1}`+"\n"+`{"n":2`)
	c, err := Position(log)
	if err != nil || c.Off != 8 || c.Gen == "" {
		t.Fatalf("torn tail Position = %+v, %v; want off 8 with a gen", c, err)
	}
	appendTo(t, log, "}\n")
	if c, _ := Position(log); c.Off != 16 {
		t.Fatalf("after completing the line Off = %d, want 16", c.Off)
	}
}

func TestPositionLongTornTail(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, log, `{"n":1}`+"\n"+`{"n":2}`+"\n"+strings.Repeat("x", 3*LineMax+17))
	c, err := Position(log)
	if err != nil || c.Off != 16 {
		t.Fatalf("long torn tail Position = %+v, %v; want off 16", c, err)
	}
	writeFile(t, log, strings.Repeat("x", 3*LineMax))
	if c, err := Position(log); err != nil || c.Off != 0 {
		t.Fatalf("no newline Position = %+v, %v; want off 0", c, err)
	}
}
