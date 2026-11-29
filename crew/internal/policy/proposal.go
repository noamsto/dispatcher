package policy

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ProposalTTL is how long a proposal waits for the owner's accept.
const ProposalTTL = time.Hour

var idRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

var (
	// ErrNoProposal is wrapped by LoadProposal when the proposal does not exist.
	ErrNoProposal = errors.New("no such proposal")
	// ErrExpired is wrapped by LoadProposal when the proposal's lifetime is over.
	ErrExpired = errors.New("the proposal has expired")
)

// Proposal is a standing policy any session may propose; it is never in force
// until the owner accepts it from their own terminal.
type Proposal struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Text    string `json:"text"`
	Repo    string `json:"repo"`
	From    string `json:"from"`
	At      string `json:"at"`
	Expires string `json:"expires"`
}

// proposalID binds every field but the id itself, so a proposal changed after
// it was proposed no longer matches its id. NUL cannot occur in any field: name
// and text refuse control characters and repo is a path.
func proposalID(p Proposal) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{p.Name, p.Text, p.Repo, p.From, p.At, p.Expires}, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
}

// proposer is the session's self-reported crew marker, or "a terminal".
func proposer(getenv func(string) string) string {
	for _, k := range []string{"CREW_WORKER_ID", "CREW_ROLE_ID", "CREW_OVERSEER", "CREW_ID"} {
		v := getenv(k)
		if v == "" {
			continue
		}
		s := oneLine(k + "=" + v)
		if rs := []rune(s); len(rs) > 200 {
			s = string(rs[:200])
		}
		return s
	}
	return "a terminal"
}

// proposalsDir is the proposals dir of common's repo, the policy dir holding
// it, and the repo realpath.
func proposalsDir(common string, getenv func(string) string) (pdir, dir, real string, err error) {
	if dir, real, err = Dir(common, getenv); err != nil {
		return "", "", "", err
	}
	return filepath.Join(dir, "proposals"), dir, real, nil
}

// Propose stores a pending proposal of text as policy name of common's repo,
// prunes expired proposals, and returns the stored proposal.
func Propose(common, name, text string, o Options) (Proposal, error) {
	if reason := ValidName(name); reason != "" {
		return Proposal{}, errors.New(reason)
	}
	if reason := ValidText(text); reason != "" {
		return Proposal{}, errors.New(reason)
	}
	pdir, dir, real, err := proposalsDir(common, o.Getenv)
	if err != nil {
		return Proposal{}, err
	}
	now := o.Now().UTC().Truncate(time.Second)
	p := Proposal{
		Name: name, Text: text, Repo: real, From: proposer(o.Getenv),
		At: now.Format(time.RFC3339), Expires: now.Add(ProposalTTL).Format(time.RFC3339),
	}
	p.ID = proposalID(p)
	// Each level is checked before the next is made, so a symlinked policy dir
	// never gets a proposals dir created through it.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Proposal{}, err
	}
	if err := ownDir(dir); err != nil {
		return Proposal{}, err
	}
	if err := os.Mkdir(pdir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return Proposal{}, err
	}
	if err := ownDir(pdir); err != nil {
		return Proposal{}, err
	}
	prune(common, pdir, o)
	tmp, err := os.CreateTemp(pdir, "."+p.ID+".*.tmp")
	if err != nil {
		return Proposal{}, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op once the rename moved it
	if err := writeTemp(tmp, p); err != nil {
		return Proposal{}, err
	}
	file := filepath.Join(pdir, p.ID+".json")
	if err := os.Rename(tmp.Name(), file); err != nil {
		return Proposal{}, err
	}
	if _, err := LoadProposal(common, p.ID, o); err != nil {
		return Proposal{}, fmt.Errorf("wrote %s, but it does not read back: %w", file, err)
	}
	return p, nil
}

func ownDir(dir string) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// prune removes expired proposals; a tampered one stays for list to name.
func prune(common, pdir string, o Options) {
	entries, err := os.ReadDir(pdir)
	if err != nil {
		return
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idRE.MatchString(id) {
			continue
		}
		if _, err := LoadProposal(common, id, o); errors.Is(err, ErrExpired) {
			_ = os.Remove(filepath.Join(pdir, e.Name()))
		}
	}
}

// LoadProposal reads proposal id of common's repo when it is pending. A missing
// proposal wraps ErrNoProposal, an expired one ErrExpired; any other error is
// why it cannot be accepted.
func LoadProposal(common, id string, o Options) (Proposal, error) {
	if !idRE.MatchString(id) {
		return Proposal{}, fmt.Errorf("proposal id %q must be 16 lowercase hex characters", id)
	}
	pdir, dir, real, err := proposalsDir(common, o.Getenv)
	if err != nil {
		return Proposal{}, err
	}
	file := filepath.Join(pdir, id+".json")
	err = checkDir(dir)
	if err == nil {
		err = checkDir(pdir)
	}
	var data []byte
	if err == nil {
		data, _, err = readOwned(file, o.UID())
	}
	if errors.Is(err, fs.ErrNotExist) {
		return Proposal{}, fmt.Errorf("%w %s in this repo", ErrNoProposal, id)
	}
	if err != nil {
		return Proposal{}, err
	}
	var p Proposal
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Proposal{}, fmt.Errorf("the file %s is not a proposal: %v", file, err)
	}
	for _, f := range []struct{ field, v string }{
		{"id", p.ID}, {"name", p.Name}, {"text", p.Text}, {"repo", p.Repo}, {"from", p.From}, {"at", p.At}, {"expires", p.Expires},
	} {
		if f.v == "" {
			return Proposal{}, errors.New("the proposal has no " + f.field)
		}
	}
	switch {
	case p.ID != id:
		return Proposal{}, fmt.Errorf("the proposal's id %q is not its file name %q", p.ID, id)
	case proposalID(p) != id:
		return Proposal{}, fmt.Errorf("the proposal's content does not match its id %s (it changed after it was proposed)", id)
	case p.Repo != real:
		return Proposal{}, fmt.Errorf("the proposal's repo %q is not this repo %q", p.Repo, real)
	}
	if reason := ValidName(p.Name); reason != "" {
		return Proposal{}, errors.New(reason)
	}
	if reason := ValidText(p.Text); reason != "" {
		return Proposal{}, errors.New(reason)
	}
	if reason := ValidText(p.From); reason != "" {
		return Proposal{}, errors.New("the proposal's from: " + reason)
	}
	at, err := time.Parse(time.RFC3339, p.At)
	if err != nil {
		return Proposal{}, fmt.Errorf("the proposal's at %q is not an RFC 3339 time", p.At)
	}
	expires, err := time.Parse(time.RFC3339, p.Expires)
	if err != nil {
		return Proposal{}, fmt.Errorf("the proposal's expires %q is not an RFC 3339 time", p.Expires)
	}
	now := o.Now()
	switch {
	case at.After(now):
		return Proposal{}, fmt.Errorf("the proposal's at %s is in the future", p.At)
	case expires.Sub(at) != ProposalTTL:
		return Proposal{}, fmt.Errorf("the proposal's lifetime is %s; it must be %s", expires.Sub(at), ProposalTTL)
	case !now.Before(expires):
		return Proposal{}, fmt.Errorf("%w at %s", ErrExpired, p.Expires)
	}
	return p, nil
}

// Proposals is every pending proposal of common's repo, oldest first, and a
// "proposal <id> is refused — <reason>" line per refused one; expired ones are
// left out.
func Proposals(common string, o Options) (pending []Proposal, refused []string, err error) {
	pdir, dir, _, err := proposalsDir(common, o.Getenv)
	if err != nil {
		return nil, nil, err
	}
	for _, d := range []string{dir, pdir} {
		if err := checkDir(d); errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		} else if err != nil {
			return nil, nil, err
		}
	}
	entries, err := os.ReadDir(pdir)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || strings.HasPrefix(id, ".") {
			continue
		}
		p, err := LoadProposal(common, id, o)
		if errors.Is(err, ErrExpired) {
			continue
		}
		if err != nil {
			refused = append(refused, "proposal "+oneLine(id)+" is refused — "+oneLine(err.Error()))
			continue
		}
		pending = append(pending, p)
	}
	slices.SortFunc(pending, func(a, b Proposal) int {
		return cmp.Or(strings.Compare(a.At, b.At), strings.Compare(a.ID, b.ID))
	})
	return pending, refused, nil
}
