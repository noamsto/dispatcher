package policy

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// RepoLabel names a repo by the full path of its checkout, given its git
// common dir, so same-named repos stay distinct.
func RepoLabel(common string) string {
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	return common
}

// bound is a proposal resolved to the repo it was proposed in.
type bound struct {
	p      Proposal
	repo   int // index into the requested set
	common string
}

// accept activates the named proposals after the owner reads them all and
// types yes once. Every refusal before the yes, and an expiry after it,
// activates nothing. Each record carries the text read once before the
// prompt, so a proposal file swapped while the owner reads cannot change what
// is stored.
func accept(ctx context.Context, req Request, common string, stdout, stderr io.Writer, o Options) int {
	fail := func(msg string) int {
		say(stderr, "crew: policy: %s\n", msg)
		return 1
	}
	if reason := OwnerRefusal(ctx, o); reason != "" {
		return fail(reason)
	}
	single := len(req.IDs) == 1 && len(req.Repos) == 0
	for i, id := range req.IDs {
		if slices.Contains(req.IDs[:i], id) {
			return fail("proposal " + oneLine(id) + " is named twice")
		}
	}
	if !single {
		for _, id := range req.IDs {
			if !idRE.MatchString(id) {
				return fail("proposal id " + oneLine(id) + " must be 32 lowercase hex characters")
			}
		}
	}

	commons, msg := resolveCommons(ctx, common, req.Repos)
	if msg != "" {
		return fail(msg)
	}

	var all []bound
	for _, id := range req.IDs {
		b, msg := bind(id, commons, single, o)
		if msg != "" {
			return fail(msg)
		}
		for _, prev := range all {
			if prev.common == b.common && prev.p.Name == b.p.Name {
				return fail("proposals " + prev.p.ID + " and " + b.p.ID + " both set standing policy " +
					oneLine(b.p.Name) + " in repo " + oneLine(RepoLabel(b.common)) + "; accept one")
			}
		}
		all = append(all, b)
	}
	slices.SortStableFunc(all, func(a, b bound) int { return a.repo - b.repo })

	display(stdout, all, single, o)
	line, _ := bufio.NewReader(o.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != "yes" {
		if single {
			return fail("not activated — proposal " + all[0].p.ID + " stays pending until " + oneLine(all[0].p.Expires))
		}
		pending := make([]string, len(all))
		for i, b := range all {
			pending[i] = b.p.ID + " until " + oneLine(b.p.Expires)
		}
		return fail("not activated — proposals stay pending: " + strings.Join(pending, ", "))
	}

	for _, b := range all {
		// LoadProposal refused any Expires that is not RFC 3339.
		expires, _ := time.Parse(time.RFC3339, b.p.Expires)
		if !o.Now().Before(expires) {
			msg := "cannot accept proposal " + b.p.ID + " — " + ErrExpired.Error() + " at " + oneLine(b.p.Expires)
			if !single {
				msg += "; nothing activated"
			}
			return fail(msg)
		}
	}
	recs := make([]Record, len(all))
	for i, b := range all {
		rec, err := stamp(b.common, b.p.Name, b.p.Text, o)
		if err != nil {
			msg := "cannot accept proposal " + b.p.ID + " — " + oneLine(err.Error())
			if !single {
				msg += "; nothing activated"
			}
			return fail(msg)
		}
		rec.Channel, rec.Proposal = ChannelAccept, b.p.ID
		recs[i] = rec
	}

	for i, b := range all {
		if err := Write(b.common, recs[i], o); err != nil {
			if single {
				return fail("cannot accept proposal " + b.p.ID + " — " + oneLine(err.Error()))
			}
			var done, left []string
			for j, r := range recs[:i] {
				printRecord(stdout, r)
				done = append(done, all[j].p.ID)
			}
			for _, rest := range all[i:] {
				left = append(left, rest.p.ID)
			}
			activated := "none"
			if len(done) > 0 {
				activated = strings.Join(done, ", ")
			}
			return fail("activated " + activated + "; not activated, still pending: " +
				strings.Join(left, ", ") + " — " + oneLine(err.Error()))
		}
		pdir, _, _, err := proposalsDir(b.common, o.Getenv)
		if err == nil {
			err = os.Remove(filepath.Join(pdir, b.p.ID+".json"))
		}
		if err != nil {
			say(stderr, "crew: policy: activated, but could not remove proposal %s — %s\n", b.p.ID, oneLine(err.Error()))
		}
	}
	for _, r := range recs {
		printRecord(stdout, r)
	}
	return 0
}

// resolveCommons is the git common dir of each --repo path, one per repo in
// the order first named, or common when there are none; msg is the refusal
// when a path is not in a repo.
func resolveCommons(ctx context.Context, common string, repos []string) (commons []string, msg string) {
	if len(repos) == 0 {
		return []string{common}, ""
	}
	var tags []string
	for _, path := range repos {
		paths, err := bus.Locate(ctx, path)
		if errors.Is(err, bus.ErrNotRepo) {
			return nil, "--repo " + oneLine(path) + " is not in a git repo"
		}
		if err != nil {
			return nil, "--repo " + oneLine(path) + ": " + oneLine(err.Error())
		}
		tag, err := bus.RepoTag(paths.Common)
		if err != nil {
			return nil, "--repo " + oneLine(path) + ": " + oneLine(err.Error())
		}
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
			commons = append(commons, paths.Common)
		}
	}
	return commons, ""
}

// bind finds the one requested repo holding proposal id; msg is the refusal
// when there is none or its proposal is unusable.
func bind(id string, commons []string, single bool, o Options) (b bound, msg string) {
	for i, c := range commons {
		p, err := LoadProposal(c, id, o)
		if errors.Is(err, ErrNoProposal) {
			continue
		}
		if err != nil {
			if single {
				return bound{}, "cannot accept proposal " + oneLine(id) + " — " + oneLine(err.Error())
			}
			return bound{}, "cannot accept proposal " + oneLine(id) + " in repo " + oneLine(RepoLabel(c)) + " — " + oneLine(err.Error())
		}
		return bound{p: p, repo: i, common: c}, ""
	}
	if single {
		return bound{}, "no proposal " + oneLine(id) + " in this repo — run crew policy accept from a checkout of the repo it was proposed in"
	}
	labels := make([]string, len(commons))
	for i, c := range commons {
		labels[i] = oneLine(RepoLabel(c))
	}
	return bound{}, "no proposal " + oneLine(id) + " in the requested repos (" + strings.Join(labels, ", ") +
		") — add --repo <checkout> for the repo it was proposed in"
}

// display shows every bound proposal and ends with the one prompt.
func display(stdout io.Writer, all []bound, single bool, o Options) {
	repos := 0
	last := -1
	for _, b := range all {
		if !single && b.repo != last {
			say(stdout, "in repo %s:\n", oneLine(RepoLabel(b.common)))
			last = b.repo
			repos++
		}
		p := b.p
		say(stdout, "proposal %s for standing policy %s, proposed from %s (self-reported) at %s, expires at %s, verbatim:\n  %s\n",
			p.ID, oneLine(p.Name), oneLine(p.From), oneLine(p.At), oneLine(p.Expires), oneLine(p.Text))
		if cur, err := Load(b.common, p.Name, o); err == nil {
			say(stdout, "it replaces the policy in force, verbatim:\n  %s\n", oneLine(cur.Text))
		}
	}
	if single {
		say(stdout, "Activate standing policy %s? Type yes to confirm: ", oneLine(all[0].p.Name))
		return
	}
	policies, repoWord := "policies", "repos"
	if len(all) == 1 {
		policies = "policy"
	}
	if repos == 1 {
		repoWord = "repo"
	}
	say(stdout, "Activate %d standing %s in %d %s? Type yes to confirm: ", len(all), policies, repos, repoWord)
}
