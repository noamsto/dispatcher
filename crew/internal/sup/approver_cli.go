package sup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"

	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
)

// ApproverInitRequest is the typed `crew sup approver init` call.
type ApproverInitRequest struct {
	Force bool
}

// ApproverInitOptions are the seams of RunApproverInit; zero values select the
// real ones.
type ApproverInitOptions struct {
	TTY        TTYOpener
	Path       func() (string, error)
	Rand       io.Reader
	Iterations int
}

// RunApproverInit reads a passphrase twice on the terminal and writes its
// verifier to the owner's approver path.
func RunApproverInit(_ context.Context, req ApproverInitRequest, stdout, stderr io.Writer, o ApproverInitOptions) int {
	if o.TTY == nil {
		o.TTY = openDevTTY
	}
	if o.Path == nil {
		o.Path = func() (string, error) { return approver.Path(user.LookupId) }
	}
	if o.Rand == nil {
		o.Rand = rand.Reader
	}
	if o.Iterations == 0 {
		o.Iterations = approver.MinIterations
	}
	fail := func(format string, a ...any) int {
		say(stderr, "crew: sup approver init: "+format+"\n", a...)
		return exitRefused
	}
	path, err := o.Path()
	if err != nil {
		return fail("%v", err)
	}
	if !req.Force {
		if _, err := os.Lstat(path); err == nil {
			return fail("%s exists; --force replaces it (running supervisors keep the key they started with)", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fail("%v", err)
		}
	}
	t, err := o.TTY()
	if err != nil {
		return fail("no terminal: %v", err)
	}
	defer func() { _ = t.Close() }()
	pass, err := promptHidden(t, fmt.Sprintf("approval passphrase (at least %d bytes): ", approver.MinPassphrase))
	if err != nil {
		return fail("%v", err)
	}
	again, err := promptHidden(t, "again: ")
	if err != nil {
		return fail("%v", err)
	}
	if pass != again {
		return fail("the two passphrases differ")
	}
	v, _, err := approver.New([]byte(pass), o.Iterations, o.Rand)
	if err != nil {
		return fail("%v", err)
	}
	if err := approver.Write(path, v, req.Force); err != nil {
		return fail("%v", err)
	}
	say(stdout, "approver key %s written to %s; running supervisors keep the key they started with\n", approver.Fingerprint(v.Key), path)
	return exitOK
}

// promptHidden writes prompt to t and reads one line without echo. An empty
// line is a value, not an error: only a read that yields nothing fails.
func promptHidden(t io.ReadWriter, prompt string) (string, error) {
	if _, err := io.WriteString(t, prompt); err != nil {
		return "", err
	}
	line, err := readHidden(t)
	if line == "" && err != nil {
		return "", err
	}
	return line, nil
}
