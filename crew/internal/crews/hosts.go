package crews

// `crew crews --legacy` beyond one repo: --all-repos lists every repo on this
// machine, --host/--all-hosts ask settings hosts for that list.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/repos"
)

// Runner runs argv on a settings host (remote.RunHost), passed in so crews
// does not import remote.
type Runner func(ctx context.Context, host string, argv []string, stdout, stderr io.Writer) int

// HostsRequest is --host <Host> or, with All, --all-hosts.
type HostsRequest struct {
	Host string
	All  bool
}

// HostsOptions is every outside read RunLegacyHosts makes.
type HostsOptions struct {
	Run     Runner
	Hosts   func(ctx context.Context) ([]string, error) // sorted settings host names
	Self    func() (string, error)
	Local   func(stdout, stderr io.Writer) int // the --all-repos query
	Timeout time.Duration                      // per host; zero is 60 s
}

// farArgv is the only query sent to a host: remote admits it verbatim.
var farArgv = []string{"crew", "crews", "--legacy", "--all-repos"}

const (
	defaultHostTimeout = 60 * time.Second
	farAnswerCap       = 1 << 20
)

var farCrewID = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// RunLegacyAllRepos prints `<git-common>\t<crew_id>` for every live layout-1
// crew of the found repos (gone ones skipped) and the indexed common dirs,
// sorted by common dir. Index entries are crew-written state, so each is
// checked before it is read. An entry skipped for any reason but "gone" was
// not looked at, so that exits 1: empty stdout with exit 0 is the gate pass.
// Each discovery problem is printed to stderr, and the gate exits 1 when
// discovery or the index reported a problem.
func RunLegacyAllRepos(found []repos.Repo, indexed []string, problems []string, stdout, stderr io.Writer, o Options) int {
	code := 0
	for _, p := range problems {
		say(stderr, "crew: crews --legacy: %s\n", p)
		code = 1
	}
	seen := map[string]bool{}
	var commons []string
	add := func(common string) {
		tag, err := bus.RepoTag(common)
		if err != nil {
			tag = common
		}
		if seen[tag] {
			return
		}
		seen[tag] = true
		commons = append(commons, common)
	}
	for _, r := range found {
		if r.Status == repos.StatusOK || r.Status == repos.StatusNoBus {
			add(r.Common)
		}
	}
	for _, common := range indexed {
		if why := repos.IndexProblem(common); why != "" {
			say(stderr, "crew: crews --legacy: %s: skipped (%s)\n", common, why)
			if why != "gone" {
				code = 1
			}
			continue
		}
		add(common)
	}
	slices.Sort(commons)
	for _, common := range commons {
		for _, id := range liveLegacy(bus.PathsFor(common).WithState(o.State), o) {
			say(stdout, "%s\t%s\n", common, id)
		}
	}
	return code
}

// hostAnswer is one target's result: its validated lines, or why it is unknown.
type hostAnswer struct {
	label string
	lines []string
	why   string
}

// RunLegacyHosts runs the machine-wide query here (--all-hosts, or --host
// naming this host) and on settings hosts, printing `<host>\t<common>\t<id>`
// per live layout-1 crew. A host that cannot answer prints `<host>\tunknown`
// and a stderr reason, and the command exits 1: the gate holds only on empty
// stdout and exit 0.
func RunLegacyHosts(ctx context.Context, req HostsRequest, stdout, stderr io.Writer, o HostsOptions) int {
	timeout := o.Timeout
	if timeout == 0 {
		timeout = defaultHostTimeout
	}
	self, selfErr := o.Self()
	hosts, hostsErr := o.Hosts(ctx)
	failed := false
	if hostsErr != nil {
		say(stderr, "crew: crews --legacy: settings hosts cannot be read (%v)\n", hostsErr)
		failed = true
	}

	var answers []*hostAnswer
	var remotes []*hostAnswer
	switch {
	case req.All:
		label := self
		if selfErr != nil {
			label = "local"
		}
		answers = append(answers, localAnswer(label, stderr, o.Local))
		for _, h := range hosts {
			if selfErr == nil && h == self {
				continue
			}
			a := &hostAnswer{label: h}
			answers = append(answers, a)
			remotes = append(remotes, a)
		}
	case selfErr == nil && req.Host == self:
		answers = append(answers, localAnswer(self, stderr, o.Local))
	case slices.Contains(hosts, req.Host):
		a := &hostAnswer{label: req.Host}
		answers = append(answers, a)
		remotes = append(remotes, a)
	case hostsErr == nil:
		say(stderr, "crew: crews --legacy: unknown host '%s'\n", req.Host)
		answers = append(answers, &hostAnswer{label: req.Host, why: "unknown host"})
	default:
		answers = append(answers, &hostAnswer{label: req.Host, why: "settings hosts cannot be read"})
	}

	var wg sync.WaitGroup
	for _, a := range remotes {
		wg.Go(func() { askHost(ctx, a, timeout, o.Run) })
	}
	wg.Wait()

	for _, a := range answers {
		if a.why != "" {
			say(stdout, "%s\tunknown\n", a.label)
			failed = true
			continue
		}
		for _, l := range a.lines {
			say(stdout, "%s\t%s\n", a.label, l)
		}
	}
	for _, a := range remotes {
		if a.why != "" {
			say(stderr, "crew: crews --legacy: %s: %s\n", a.label, a.why)
		}
	}
	if failed {
		return 1
	}
	return 0
}

// localAnswer runs the local query; its stderr is ours, so it passes through.
func localAnswer(label string, stderr io.Writer, local func(stdout, stderr io.Writer) int) *hostAnswer {
	a := &hostAnswer{label: label}
	var out bytes.Buffer
	if rc := local(&out, stderr); rc != 0 {
		a.why = fmt.Sprintf("exit %d", rc)
		say(stderr, "crew: crews --legacy: %s: %s\n", label, a.why)
		return a
	}
	a.lines = strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if out.Len() == 0 {
		a.lines = nil
	}
	return a
}

// askHost fills a from one host's answer. The far stderr is discarded: it is
// untrusted text and never shown.
func askHost(ctx context.Context, a *hostAnswer, timeout time.Duration, run Runner) {
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := &cappedWriter{limit: farAnswerCap}
	rc := run(hctx, a.label, slices.Clone(farArgv), out, io.Discard)
	switch {
	case errors.Is(hctx.Err(), context.DeadlineExceeded):
		a.why = fmt.Sprintf("no answer within %s", timeout)
	case out.over:
		a.why = "answer over 1 MiB"
	case rc == 2 || rc == 64:
		a.why = fmt.Sprintf("refused (exit %d): here, or by a crew on %s that predates this query", rc, a.label)
	case rc != 0:
		a.why = fmt.Sprintf("exit %d", rc)
	default:
		lines, ok := farLines(out.buf.String())
		if !ok {
			a.why = "malformed far answer"
			return
		}
		a.lines = lines
	}
}

// farLines splits a far answer into `<abs path>\t<crew id>` lines, false when
// any line is anything else.
func farLines(s string) ([]string, bool) {
	if s == "" {
		return nil, true
	}
	if !strings.HasSuffix(s, "\n") {
		return nil, false
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for _, l := range lines {
		if !utf8.ValidString(l) || strings.IndexFunc(l, func(r rune) bool {
			return (r != '\t' && unicode.IsControl(r)) || unicode.Is(unicode.Cf, r)
		}) >= 0 {
			return nil, false
		}
		path, id, ok := strings.Cut(l, "\t")
		if !ok || !strings.HasPrefix(path, "/") || !farCrewID.MatchString(id) {
			return nil, false
		}
	}
	return lines, true
}

// cappedWriter keeps at most limit bytes and fails every write past it, so a
// far host cannot grow this process without bound.
type cappedWriter struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

var errAnswerCap = errors.New("far answer over cap")

func (w *cappedWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		w.over = true
		return 0, errAnswerCap
	}
	return w.buf.Write(p)
}
