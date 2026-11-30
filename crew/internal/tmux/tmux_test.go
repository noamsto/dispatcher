package tmux

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestExec(t *testing.T) {
	sleep, _ := exec.LookPath("sleep")
	for _, tt := range []struct {
		body, run, output string // body "" = no tmux on PATH
		fail              bool
		timeout           time.Duration // only the orphan case needs a short one; a loaded builder misses tight deadlines
	}{
		{"echo a; echo b; echo; echo", "a\nb", "a\nb", false, 5 * time.Second},
		{"echo partial; exit 3", "partial", "", true, 5 * time.Second},
		{"", "", "", true, 5 * time.Second},
		{sleep + " 30 &\nwait", "", "", true, 300 * time.Millisecond}, // WaitDelay must free the orphaned sleep's pipe
	} {
		dir := t.TempDir()
		if tt.body != "" {
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+tt.body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir)
		ctx, cancel := context.WithTimeout(context.Background(), tt.timeout)
		start := time.Now()
		got, err := Exec{}.Run(ctx, "list-panes")
		cancel()
		if got != tt.run || (err != nil) != tt.fail || time.Since(start) > tt.timeout+5*time.Second {
			t.Errorf("%q: Run = %q, %v after %v", tt.body, got, err, time.Since(start))
		}
		if tt.run != "" && Output(context.Background(), Exec{}, "list-panes") != tt.output {
			t.Errorf("%q: Output != %q", tt.body, tt.output)
		}
	}
}

func TestNoServer(t *testing.T) {
	for _, tt := range []struct {
		body string // "" = no tmux on PATH
		want bool
	}{
		{"echo 'no server running on /tmp/x' >&2; exit 1", true},
		{"echo 'error connecting to /tmp/x (No such file or directory)' >&2; exit 1", true},
		{"echo 'error connecting to /tmp/x (Connection refused)' >&2; exit 1", true},
		{"echo 'error connecting to /tmp/x (Permission denied)' >&2; exit 1", false},
		{"echo 'some other failure' >&2; exit 1", false},
		{"", false},
	} {
		dir := t.TempDir()
		if tt.body != "" {
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+tt.body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir)
		_, err := Exec{}.Run(context.Background(), "list-windows", "-a")
		if err == nil || NoServer(err) != tt.want {
			t.Errorf("%q: err %v, NoServer = %v, want %v", tt.body, err, NoServer(err), tt.want)
		}
	}
	if NoServer(nil) {
		t.Error("NoServer(nil) = true")
	}
}
