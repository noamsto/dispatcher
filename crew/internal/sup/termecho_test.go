package sup

import (
	"os"
	"testing"
)

func TestReadHiddenReadsALineWhenNotATerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if _, err := w.WriteString("hunter2\r\nrest\n"); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	got, err := readHidden(r)
	if err != nil || got != "hunter2" {
		t.Fatalf("readHidden = %q, %v; want hunter2", got, err)
	}
}
