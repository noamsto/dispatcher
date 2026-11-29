package routes

import (
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"math/big"
	"os"
	"path/filepath"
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

// drawScale is the resolution of the coin: n is uniform in [0, drawScale).
const drawScale = 100000

var (
	// lockWait bounds how long an assignment writer polls for the class lock.
	lockWait = 10 * time.Second
	// randSource feeds the coin and the token.
	randSource io.Reader = rand.Reader
)

// Assignment is one drawn arm for a branch. A reserved one has not yet been
// confirmed by a scaffolded row; a committed one has.
type Assignment struct {
	Token  string `json:"token"`
	Branch string `json:"branch"`
	Arm    string `json:"arm"`
	Draw   string `json:"draw"`
	TS     int64  `json:"ts"`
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
// needs no crew target and announces nothing.
func update(env classes.Env, change func(st *State, nowMS int64) (bool, error)) error {
	if env.Getenv("CREW_WORKER_ID") != "" {
		return errWorker
	}
	dataDir := classes.DataDir(env.Getenv)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	lockDir := filepath.Join(dataDir, classes.LockName)
	if !acquireWait(lockDir, lockWait) {
		return fmt.Errorf("class lock is busy (%s) after %s; nothing reserved", lockDir, lockWait)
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
// carrying that token on that branch counts; without one, any committed entry
// or a reservation younger than reservationTTL does. It returns the token found.
func Held(branch, token string, env classes.Env) (string, bool, []string) {
	env = env.WithDefaults()
	st, warnings := Load(StatePath(env.Getenv))
	if len(warnings) > 0 {
		return "", false, warnings
	}
	now := env.Now().UnixMilli()
	for _, t := range st.Trials {
		for _, a := range t.Committed {
			if a.Branch == branch && (token == "" || a.Token == token) {
				return a.Token, true, nil
			}
		}
		if token != "" {
			continue
		}
		for _, a := range t.Reserved {
			if a.Branch == branch && live(a, now) {
				return a.Token, true, nil
			}
		}
	}
	return "", false, nil
}

func live(a Assignment, nowMS int64) bool {
	return nowMS-a.TS < reservationTTL.Milliseconds()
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

func newToken() (string, error) {
	b := make([]byte, 4)
	if _, err := io.ReadFull(randSource, b); err != nil {
		return "", err
	}
	return fmt.Sprintf("r-%x", b), nil
}

// Assign draws an arm for branch and reserves it. Reservations older than
// reservationTTL are dropped first and counted as refused.
func Assign(id, branch, cohort string, armModels map[string]string, env classes.Env) (Assignment, error) {
	env = env.WithDefaults()
	var out Assignment
	err := update(env, func(st *State, now int64) (bool, error) {
		for i := range st.Trials {
			t := &st.Trials[i]
			t.Reserved = slices.DeleteFunc(t.Reserved, func(a Assignment) bool {
				stale := !live(a, now)
				if stale {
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
			for _, a := range o.Committed {
				if a.Branch == branch {
					return false, fmt.Errorf("branch %s already holds routing-trial token %s", branch, a.Token)
				}
			}
			for _, a := range o.Reserved {
				if a.Branch == branch {
					return false, fmt.Errorf("branch %s already holds routing-trial token %s", branch, a.Token)
				}
			}
		}
		n, err := drawCoin(randSource)
		if err != nil {
			return false, err
		}
		token, err := newToken()
		if err != nil {
			return false, err
		}
		out = Assignment{Token: token, Branch: branch, Arm: armFor(t.Arms, n), Draw: fmt.Sprintf("%.5f", float64(n)/drawScale), TS: now}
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
	err := update(env.WithDefaults(), func(st *State, now int64) (bool, error) {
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

// Release gives up a reserved draw and counts it as refused. An unknown token
// is not an error.
func Release(token string, env classes.Env) error {
	return update(env.WithDefaults(), func(st *State, _ int64) (bool, error) {
		t, i := findReserved(st, token)
		if t == nil {
			return false, nil
		}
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
