package sup

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
)

// lineTTY serves one queued line per Read, as a terminal in canonical mode
// does, so readHidden's buffering cannot swallow the next prompt's answer.
type lineTTY struct {
	lines []string
	out   bytes.Buffer
}

func (l *lineTTY) Read(p []byte) (int, error) {
	if len(l.lines) == 0 {
		return 0, io.EOF
	}
	n := copy(p, l.lines[0]+"\n")
	l.lines = l.lines[1:]
	return n, nil
}
func (l *lineTTY) Write(p []byte) (int, error) { return l.out.Write(p) }
func (l *lineTTY) Close() error                { return nil }

const goodPassphrase = "correct horse battery staple"

type approverInit struct {
	tty            *lineTTY
	opened         int
	code           int
	stdout, stderr string
}

func runApproverInit(t *testing.T, path string, force bool, lines ...string) *approverInit {
	t.Helper()
	r := &approverInit{tty: &lineTTY{lines: lines}}
	var out, errs bytes.Buffer
	r.code = RunApproverInit(context.Background(), ApproverInitRequest{Force: force}, &out, &errs, ApproverInitOptions{
		TTY:  func() (io.ReadWriteCloser, error) { r.opened++; return r.tty, nil },
		Path: func() (string, error) { return path, nil },
		Rand: rand.Reader,
	})
	r.stdout, r.stderr = out.String(), errs.String()
	return r
}

func TestApproverInitWritesVerifier(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crew", "approver")
	r := runApproverInit(t, path, false, goodPassphrase, goodPassphrase)
	if r.code != exitOK || r.stderr != "" {
		t.Fatalf("code %d stderr %q, want %d and no stderr", r.code, r.stderr, exitOK)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	v, err := approver.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	fp := approver.Fingerprint(v.Key)
	if want := "approver key " + fp + " written to " + path + "; running supervisors keep the key they started with\n"; r.stdout != want {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
	if !strings.Contains(r.tty.out.String(), "approval passphrase (at least 16 bytes): ") || !strings.Contains(r.tty.out.String(), "again: ") {
		t.Errorf("tty prompts %q", r.tty.out.String())
	}
	if strings.Contains(r.stdout+r.stderr+r.tty.out.String(), goodPassphrase) {
		t.Error("the passphrase was echoed")
	}
	if _, err := approver.Derive([]byte(goodPassphrase), v); err != nil {
		t.Errorf("the written verifier does not accept the passphrase: %v", err)
	}
}

func TestApproverInitRefusesBadPassphrases(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"mismatch":      {[]string{goodPassphrase, goodPassphrase + "x"}, "the two passphrases differ"},
		"short":         {[]string{"too short", "too short"}, "shorter than 16 bytes"},
		"empty":         {[]string{"", ""}, "shorter than 16 bytes"},
		"closed at one": {[]string{goodPassphrase}, "EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "approver")
			r := runApproverInit(t, path, false, tc.lines...)
			if r.code != exitRefused || !strings.Contains(r.stderr, "crew: sup approver init: ") || !strings.Contains(r.stderr, tc.want) {
				t.Fatalf("code %d stderr %q, want %d naming %q", r.code, r.stderr, exitRefused, tc.want)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a refused init left %s behind (%v)", path, err)
			}
		})
	}
}

func TestApproverInitExistingNeedsForce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approver")
	if r := runApproverInit(t, path, false, goodPassphrase, goodPassphrase); r.code != exitOK {
		t.Fatalf("first init: code %d stderr %q", r.code, r.stderr)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	r := runApproverInit(t, path, false, goodPassphrase, goodPassphrase)
	want := "crew: sup approver init: " + path + " exists; --force replaces it (running supervisors keep the key they started with)\n"
	if r.code != exitRefused || r.stderr != want {
		t.Fatalf("code %d stderr %q, want %d %q", r.code, r.stderr, exitRefused, want)
	}
	if r.opened != 0 || len(r.tty.lines) != 2 {
		t.Errorf("an existing file was refused after opening the terminal (%d opens, %d lines left)", r.opened, len(r.tty.lines))
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, first) {
		t.Error("the refused init changed the file")
	}

	r = runApproverInit(t, path, true, goodPassphrase, goodPassphrase)
	if r.code != exitOK || r.stderr != "" {
		t.Fatalf("--force: code %d stderr %q", r.code, r.stderr)
	}
	if got, _ := os.ReadFile(path); bytes.Equal(got, first) {
		t.Error("--force left the old verifier in place")
	}
}

func TestApproverInitNoTerminal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approver")
	var out, errs bytes.Buffer
	code := RunApproverInit(context.Background(), ApproverInitRequest{}, &out, &errs, ApproverInitOptions{
		TTY:  func() (io.ReadWriteCloser, error) { return nil, errors.New("open /dev/tty: no such device") },
		Path: func() (string, error) { return path, nil },
	})
	if code != exitRefused || !strings.Contains(errs.String(), "crew: sup approver init: no terminal: ") || out.Len() != 0 {
		t.Fatalf("code %d stdout %q stderr %q", code, out.String(), errs.String())
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused init left %s behind (%v)", path, err)
	}
}

func TestApproverInitPathError(t *testing.T) {
	var out, errs bytes.Buffer
	code := RunApproverInit(context.Background(), ApproverInitRequest{}, &out, &errs, ApproverInitOptions{
		Path: func() (string, error) { return "", errors.New("approver: look up uid 0: gone") },
	})
	if code != exitRefused || !strings.Contains(errs.String(), "crew: sup approver init: approver: look up uid 0: gone") {
		t.Fatalf("code %d stderr %q", code, errs.String())
	}
}
