package routes

import (
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/lock"
)

// reservationTTL is how long a reserved draw holds its branch before the next
// assign drops it as abandoned.
const reservationTTL = time.Hour

// clockSkew is how far in the future a reservation's ts may lie and still be
// live; one beyond it would otherwise never expire.
const clockSkew = time.Minute

// drawScale is the resolution of the coin: n is uniform in [0, drawScale).
const drawScale = 100000

var (
	// lockWait bounds how long an assignment writer polls for the class lock.
	lockWait = 10 * time.Second
	// randSource feeds the coin.
	randSource io.Reader = rand.Reader

	tokenRe = regexp.MustCompile(`^r-[0-9a-f]{8}$`)
	drawRe  = regexp.MustCompile(`^0\.[0-9]{5}$`)
)

// Assignment is one drawn arm for a branch. A reserved one has not yet been
// confirmed by a scaffolded row; a committed one has; a released one was given
// up or dropped as stale, and still counts as the branch's draw. Ref is the
// canonical tracker ref the branch was dispatched for, if any: a retitled
// re-dispatch of the same issue lands on a new branch but the same ref.
type Assignment struct {
	Token  string `json:"token"`
	Branch string `json:"branch"`
	Ref    string `json:"ref,omitempty"`
	Arm    string `json:"arm"`
	Draw   string `json:"draw"`
	TS     int64  `json:"ts"`
}

// drew reports whether a is the draw of branch, or of ref when ref is set.
func (a Assignment) drew(branch, ref string) bool {
	return a.Branch == branch || (ref != "" && a.Ref == ref)
}

func acquireWait(lockDir string, wait time.Duration) bool {
	owner := strconv.Itoa(os.Getpid())
	deadline := time.Now().Add(wait)
	for {
		if lock.Acquire(lockDir, owner) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// update is the writer for assignments: under the class lock it reloads the
// state, lets change edit it, and saves only when change reports a change. It
// needs no crew target and announces nothing. untouched ends the busy-lock
// error, saying what the refused operation left as it was.
func update(env classes.Env, untouched string, change func(st *State, nowMS int64) (bool, error)) error {
	if env.Getenv("CREW_WORKER_ID") != "" {
		return errWorker
	}
	dataDir := classes.DataDir(env.Getenv)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	lockDir := filepath.Join(dataDir, classes.LockName)
	if !acquireWait(lockDir, lockWait) {
		return fmt.Errorf("class lock is busy (%s) after %s; %s", lockDir, lockWait, untouched)
	}
	defer lock.Release(lockDir)

	path := StatePath(env.Getenv)
	st, warnings := Load(path)
	if len(warnings) > 0 {
		return fmt.Errorf("%w (%s); fix or remove %s", errUnusable, strings.TrimPrefix(warnings[0], warnPrefix), path)
	}
	changed, err := change(&st, env.Now().UnixMilli())
	if err != nil || !changed {
		return err
	}
	return Save(path, st)
}

// CohortMatches reports whether a dispatch cohort (engine/tier/k=v,...) carries
// every k=v pair of trialCohort.
func CohortMatches(trialCohort, dispatchCohort string) bool {
	parts := strings.SplitN(dispatchCohort, "/", 3)
	if len(parts) < 3 {
		return false
	}
	have := parseStored(parts[2])
	for k, v := range parseStored(trialCohort) {
		if w, ok := have[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// Match returns the active trial that governs a dispatch. A trial scoped to
// repo beats a global one. Any state warning means no match.
func Match(engine, tier, cohort, repo string, env classes.Env) (Trial, bool, []string) {
	st, warnings := Load(StatePath(env.WithDefaults().Getenv))
	if len(warnings) > 0 {
		return Trial{}, false, warnings
	}
	var found Trial
	ok := false
	for _, t := range st.Trials {
		if t.State != Active || t.Engine != engine || t.Tier != tier || !CohortMatches(t.Cohort, cohort) {
			continue
		}
		if t.Repo != nil {
			if repo != "" && *t.Repo == repo {
				return t, true, nil
			}
			continue
		}
		if !ok {
			found, ok = t, true
		}
	}
	return found, ok, nil
}

// Held reports whether branch has drawn. With a token, only a committed entry
// carrying that token on that branch counts, and ref is ignored; without one,
// any entry on the branch or carrying ref does, a stale reservation included.
// It returns the token found.
func Held(branch, token, ref string, env classes.Env) (string, bool, []string) {
	env = env.WithDefaults()
	st, warnings := Load(StatePath(env.Getenv))
	if len(warnings) > 0 {
		return "", false, warnings
	}
	for _, t := range st.Trials {
		if token != "" {
			for _, a := range t.Committed {
				if a.Branch == branch && a.Token == token {
					return a.Token, true, nil
				}
			}
			continue
		}
		for _, a := range slices.Concat(t.Committed, t.Released, t.Reserved) {
			if a.drew(branch, ref) {
				return a.Token, true, nil
			}
		}
	}
	return "", false, nil
}

// live reports whether a reservation still holds its branch: younger than
// reservationTTL and not dated past the clock skew allowance.
func live(a Assignment, nowMS int64) bool {
	return nowMS-a.TS < reservationTTL.Milliseconds() && a.TS-nowMS <= clockSkew.Milliseconds()
}

// drawCoin returns n uniform in [0, drawScale).
func drawCoin(r io.Reader) (int, error) {
	n, err := rand.Int(r, big.NewInt(drawScale))
	if err != nil {
		return 0, err
	}
	return int(n.Int64()), nil
}

func armFor(arms []string, n int) string {
	if n < drawScale/2 {
		return arms[0]
	}
	return arms[1]
}

// Assign draws an arm for branch and reserves it under token, which the caller
// mints so it can release the reservation even if it never sees this return.
// Reservations that are no longer live move to released first, counted as
// refused. A branch, or a ref, with any draw on record is refused: each draws
// at most once. ref is the canonical tracker ref, "" for none.
func Assign(id, branch, token, ref, cohort string, armModels map[string]string, env classes.Env) (Assignment, error) {
	if !tokenRe.MatchString(token) {
		return Assignment{}, fmt.Errorf("token %q is not r-<8 hex digits>", token)
	}
	env = env.WithDefaults()
	var out Assignment
	err := update(env, "nothing reserved", func(st *State, now int64) (bool, error) {
		for i := range st.Trials {
			t := &st.Trials[i]
			t.Reserved = slices.DeleteFunc(t.Reserved, func(a Assignment) bool {
				stale := !live(a, now)
				if stale {
					t.Released = append(t.Released, a)
					t.Refused++
				}
				return stale
			})
		}
		i := slices.IndexFunc(st.Trials, func(t Trial) bool { return t.ID == id })
		if i < 0 {
			return false, fmt.Errorf("no routing trial %q", id)
		}
		t := &st.Trials[i]
		switch {
		case t.State != Active:
			return false, fmt.Errorf("routing trial %s is %s, not active", id, t.State)
		case !CohortMatches(t.Cohort, cohort):
			return false, fmt.Errorf("dispatch cohort %q is outside routing trial %s (%s)", cohort, id, t.Cohort)
		case !maps.Equal(t.ArmModels, armModels):
			return false, fmt.Errorf("routing trial %s recorded different arm models than this dispatch resolved", id)
		}
		for _, o := range st.Trials {
			for _, a := range slices.Concat(o.Committed, o.Reserved, o.Released) {
				if a.Branch == branch {
					return false, fmt.Errorf("branch %s already holds routing-trial token %s", branch, a.Token)
				}
				if a.drew(branch, ref) {
					return false, fmt.Errorf("%s already holds routing-trial token %s (branch %s)", ref, a.Token, a.Branch)
				}
				if a.Token == token {
					return false, fmt.Errorf("routing-trial token %s is already in use", token)
				}
			}
		}
		n, err := drawCoin(randSource)
		if err != nil {
			return false, err
		}
		out = Assignment{Token: token, Branch: branch, Ref: ref, Arm: armFor(t.Arms, n), Draw: fmt.Sprintf("%.5f", float64(n)/drawScale), TS: now}
		// Load refuses a trial over one invalid entry, and every writer then
		// refuses the file, so never save one.
		if why := out.invalid(t.Arms); why != "" {
			return false, fmt.Errorf("refusing to record a routing-trial draw: %s", why)
		}
		t.Reserved = append(t.Reserved, out)
		return true, nil
	})
	if err != nil {
		return Assignment{}, err
	}
	return out, nil
}

// Commit confirms a reserved draw once its row is written.
func Commit(token string, env classes.Env) (Assignment, error) {
	var out Assignment
	err := update(env.WithDefaults(), "nothing changed", func(st *State, now int64) (bool, error) {
		t, i := findReserved(st, token)
		if t == nil {
			return false, fmt.Errorf("routing trial token %s is not reserved", token)
		}
		out = t.Reserved[i]
		out.TS = now
		t.Reserved = slices.Delete(t.Reserved, i, i+1)
		t.Committed = append(t.Committed, out)
		return true, nil
	})
	if err != nil {
		return Assignment{}, err
	}
	return out, nil
}

// Release gives up a reserved draw: it moves to released, counted as refused,
// so the branch cannot draw again. An unknown token is not an error.
func Release(token string, env classes.Env) error {
	return update(env.WithDefaults(), "nothing changed", func(st *State, _ int64) (bool, error) {
		t, i := findReserved(st, token)
		if t == nil {
			return false, nil
		}
		t.Released = append(t.Released, t.Reserved[i])
		t.Reserved = slices.Delete(t.Reserved, i, i+1)
		t.Refused++
		return true, nil
	})
}

func findReserved(st *State, token string) (*Trial, int) {
	for ti := range st.Trials {
		t := &st.Trials[ti]
		if i := slices.IndexFunc(t.Reserved, func(a Assignment) bool { return a.Token == token }); i >= 0 {
			return t, i
		}
	}
	return nil, -1
}
