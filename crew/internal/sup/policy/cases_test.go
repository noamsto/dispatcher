package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

type caseBefore struct {
	Op      string          `json:"op"`
	Text    string          `json:"text"`
	Tool    string          `json:"tool"`
	Input   json.RawMessage `json:"input"`
	Verdict event.Verdict   `json:"verdict"`
}

type caseRow struct {
	ID          string          `json:"id"`
	Engine      string          `json:"engine"`
	Tool        string          `json:"tool"`
	Input       json.RawMessage `json:"input"`
	ReasonType  string          `json:"reason_type"`
	BlockedPath string          `json:"blocked_path"`
	World       []string        `json:"world"`
	Before      []caseBefore    `json:"before"`
	Want        string          `json:"want"`
	Reason      string          `json:"reason"`
	Tags        []string        `json:"tags"`
}

// caseWorld is the directory tree a case row runs against; it mirrors the
// world tests/permission-check.bats builds in setup().
type caseWorld struct {
	root, wt, art, grant, ro, out, crew, sup, sock, state, policy, home, crew2, l2 string
	grantFile                                                                      string
}

func newCaseWorld(t *testing.T) caseWorld {
	t.Helper()
	root := isolate(t)
	j := filepath.Join
	w := caseWorld{
		root:   root,
		wt:     j(root, "wt"),
		grant:  j(root, "grant"),
		ro:     j(root, "ro"),
		out:    j(root, "outside"),
		crew:   j(root, "repo", ".git", "crew"),
		sock:   j(root, "run", "crew", "sup"),
		state:  j(root, "state", "crew"),
		home:   j(root, "home"),
		crew2:  j(root, "other", ".git", "crew"),
		policy: j(root, "state", "crew", "policy"),
		l2:     j(root, "state", "crew", "crews", "c1"),
	}
	w.art = j(w.crew, "artifacts", "feat", "441-x")
	w.sup = j(w.crew, "sup", "k")
	w.grantFile = j(w.crew, "grants", "feat", "441-x")
	for _, d := range []string{
		j(w.wt, "docs"), w.grant, w.ro, w.out, w.art, w.sup, w.sock, w.policy, j(w.crew, "grants", "feat"),
		j(w.crew2, "sup", "k"), j(w.l2, "sup", "k"), j(root, "config"),
	} {
		mkdir(t, d)
	}
	for _, p := range []string{
		j(w.wt, "README.md"), j(w.wt, "docs", "x.md"), j(w.wt, "a"), j(w.grant, "notes.md"), j(w.ro, "r.md"),
		j(w.out, "o.txt"), j(w.art, "n.md"), j(w.sup, "sup.json"), j(w.sup, "session.json"),
		j(w.crew2, "sup", "k", "sup.json"), j(w.l2, "sup", "k", "session.lock"),
	} {
		mkfile(t, p)
	}
	if err := os.WriteFile(j(w.grant, ".env"), []byte("FAKE=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.grantFile, []byte(w.grant+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

// tag applies one world tag; it reports whether the tag is known.
func (w caseWorld) tag(t *testing.T, name string) bool {
	t.Helper()
	j := filepath.Join
	switch name {
	case "link-out":
		symlink(t, w.out, j(w.wt, "out"))
	case "dangling":
		symlink(t, j(w.root, "nope", "x"), j(w.wt, "dangle"))
	case "loop":
		symlink(t, j(w.wt, "loopb"), j(w.wt, "loopa"))
		symlink(t, j(w.wt, "loopa"), j(w.wt, "loopb"))
	case "sup-link":
		symlink(t, w.sup, j(w.wt, "suplink"))
	case "env-link":
		if err := os.WriteFile(j(w.wt, ".env"), []byte("FAKE=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		symlink(t, j(w.wt, ".env"), j(w.wt, "notes"))
	case "art-link":
		elsewhere := j(w.root, "elsewhere")
		mkdir(t, elsewhere)
		if err := os.RemoveAll(w.art); err != nil {
			t.Fatal(err)
		}
		symlink(t, elsewhere, w.art)
	case "grants-link":
		elsewhere := j(w.root, "elsewhere-grants")
		if err := os.WriteFile(elsewhere, []byte(w.grant+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(w.grantFile); err != nil {
			t.Fatal(err)
		}
		symlink(t, elsewhere, w.grantFile)
	case "deny-guard", "real-guards":
	default:
		return false
	}
	return true
}

func (w caseWorld) substitute(raw string) string {
	return strings.NewReplacer(
		"{wt}", w.wt, "{art}", w.art, "{grant}", w.grant, "{ro}", w.ro, "{crew}", w.crew, "{sup}", w.sup,
		"{sock}", w.sock, "{policy}", w.policy, "{crew2}", w.crew2, "{l2}", w.l2, "{out}", w.out,
	).Replace(raw)
}

func (w caseWorld) context(t *testing.T, engine string, tags []string) Context {
	t.Helper()
	j := filepath.Join
	bash := bashPath(t)
	var g Guards
	switch {
	case slices.Contains(tags, "real-guards"):
		g = realGuards(t)
	case slices.Contains(tags, "deny-guard"):
		deny := writeStub(t, "echo '"+denyJSON+"'")
		g = Guards{SecretRead: deny, TmuxServer: deny, PublicLeak: deny, Bash: bash}
	default:
		pass := writeStub(t, "exit 0")
		g = Guards{SecretRead: pass, TmuxServer: pass, PublicLeak: pass, Bash: bash}
	}
	if g.Env == nil {
		g.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w.home}
	}
	g.Timeout = 30 * time.Second
	return Context{
		Engine:      engine,
		Work:        w.wt,
		Branch:      "feat/441-x",
		CrewDir:     w.crew,
		RepoCrewDir: w.crew,
		SocketDir:   w.sock,
		StateRoot:   w.state,
		Home:        w.home,
		GrantRoots:  []string{w.grant},
		RORoots:     []string{w.ro},
		WorkerID:    "worker:feat/441-x#s1",
		LaunchMode:  "auto",
		Guards:      g,
		Environ: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + w.home,
			"XDG_CONFIG_HOME=" + j(w.root, "config"),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
		},
	}
}

func caseRequest(r caseRow) *event.Request {
	class := event.ClassPermission
	switch r.Tool {
	case "AskUserQuestion", "ask_user":
		class = event.ClassQuestion
	case "ExitPlanMode", "plan":
		class = event.ClassPlan
	}
	return &event.Request{
		ID: "r1", Engine: r.Engine, Class: class, Tool: r.Tool, Input: r.Input,
		DecisionReasonType: r.ReasonType, BlockedPath: r.BlockedPath,
	}
}

var (
	caseWants         = []string{"allow_once", "deny", "escalate"}
	grammarWorldFree  = []string{"{wt}", "{art}", "{grant}", "{ro}"}
	casePlaceholderRe = []string{
		"{wt}", "{art}", "{grant}", "{ro}", "{crew}", "{sup}", "{sock}", "{policy}", "{crew2}", "{l2}", "{out}",
	}
)

func lintCases(t *testing.T, rows []caseRow, raw []byte) {
	t.Helper()
	seen := map[string]bool{}
	for _, r := range rows {
		if r.ID == "" || seen[r.ID] {
			t.Errorf("row id %q is empty or duplicated", r.ID)
		}
		seen[r.ID] = true
		if !slices.Contains(caseWants, r.Want) {
			t.Errorf("%s: want %q not in %v", r.ID, r.Want, caseWants)
		}
		if !slices.Contains(capability.Names(), r.Engine) {
			t.Errorf("%s: engine %q", r.ID, r.Engine)
		}
		if !slices.Contains(r.Tags, "grammar") {
			continue
		}
		if r.Engine != "claude" || r.Tool != "Bash" || r.ReasonType != "workingDir" {
			t.Errorf("%s: grammar rows are claude Bash with reason_type workingDir", r.ID)
		}
		if r.Want != "allow_once" && r.Want != "escalate" {
			t.Errorf("%s: grammar rows want allow_once or escalate, got %s", r.ID, r.Want)
		}
		if len(r.World) != 0 || len(r.Before) != 0 || r.BlockedPath != "" {
			t.Errorf("%s: grammar rows have no world, before or blocked_path", r.ID)
		}
		text := string(r.Input) + r.Reason
		for _, p := range grammarWorldFree {
			text = strings.ReplaceAll(text, p, "")
		}
		for _, p := range casePlaceholderRe {
			if strings.Contains(text, p) {
				t.Errorf("%s: grammar rows may use only %v, found %s", r.ID, grammarWorldFree, p)
			}
		}
	}
	if len(seen) == 0 || !strings.Contains(string(raw), `"grammar"`) {
		t.Error("case table has no rows or no grammar rows")
	}
}

func TestPolicyCaseTable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []caseRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	lintCases(t, rows, raw)

	for _, row := range rows {
		t.Run(row.ID, func(t *testing.T) {
			w := newCaseWorld(t)
			for _, tag := range row.World {
				if !w.tag(t, tag) {
					t.Fatalf("unknown world tag %q", tag)
				}
			}
			// Substitution is textual on the row's own JSON, so a placeholder
			// works in any field.
			enc, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var r caseRow
			if err := json.Unmarshal([]byte(w.substitute(string(enc))), &r); err != nil {
				t.Fatal(err)
			}
			c := w.context(t, r.Engine, r.World)
			p, err := New(c)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range r.Before {
				switch b.Op {
				case "observe":
					p.Observe(event.Event{Kind: event.KindToolResult, Text: b.Text})
				case "grant":
					p.Grant(caseRequest(caseRow{ID: r.ID, Engine: r.Engine, Tool: b.Tool, Input: b.Input}), b.Verdict)
				default:
					t.Fatalf("unknown before op %q", b.Op)
				}
			}
			wantOutcome(t, r.ID, p.Decide(caseRequest(r)), r.Want, r.Reason)
		})
	}
}
