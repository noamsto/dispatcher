package cleanup

import (
	"regexp"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/style"
)

var sgrRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func styledItem() *Item {
	status := []string{"M  a.go", " M b.go", "?? c.go"}
	for range 10 {
		status = append(status, " M x\x1b]0;pwn\x07.go")
	}
	return &Item{
		Repo:     "/r/repo/.git",
		Branch:   "feat/x",
		Codename: "kestrel",
		tmux:     "colour141",
		Reason:   "merged upstream and nothing left to do here but remove the stale checkout directory",
		State:    "pr_open",
		Worktree: "/home/user/git/.worktrees/org/repo/feat-some-quite-long-branch-name-here",
		Status:   status,
		Diffstat: "a.go | 3 ++-\n b.go | 2 --\n 2 files changed, 1 insertion(+), 3 deletions(-)",
	}
}

func render(it *Item, st style.Style) string {
	var b strings.Builder
	it.render(&b, st, "")
	return b.String()
}

func TestRenderStyled(t *testing.T) {
	st := style.Style{On: true, Width: 40}
	it := styledItem()
	it.Diffstat = strings.Repeat("f.go | 2 +-\n", 10) + it.Diffstat
	out := render(it, st)

	if strings.Contains(sgrRE.ReplaceAllString(out, ""), "\x1b") {
		t.Errorf("worker ESC survived: %q", out)
	}
	if !strings.Contains(out, "\x1b[1;38;5;141mkestrel\x1b[0m") {
		t.Errorf("codename not in tmux colour: %q", out)
	}
	plainOut := sgrRE.ReplaceAllString(out, "")
	lines := strings.Split(plainOut, "\n")
	for _, want := range []string{"  reason:      ", "  last:        ", "  worktree:    ", "  uncommitted: 13", "  diffstat:    "} {
		found := false
		for _, l := range lines {
			if strings.HasPrefix(l, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing aligned line %q in\n%s", want, plainOut)
		}
	}
	hang := strings.Repeat(" ", valueCol)
	for i, l := range lines {
		if strings.HasPrefix(l, "  reason:") {
			if !strings.HasPrefix(lines[i+1], hang) || strings.HasPrefix(lines[i+1], hang+" ") {
				t.Errorf("reason not hung at value column: %q", lines[i+1])
			}
		}
	}
	for _, l := range lines {
		if len([]rune(l)) > st.Width && !strings.Contains(l, "files changed") {
			t.Errorf("line over width: %q", l)
		}
	}
	for _, n := range []string{"5", "4"} {
		if !strings.Contains(plainOut, hang+"… "+n+" more\n") {
			t.Errorf("missing '… %s more' line: %s", n, plainOut)
		}
	}
	if !strings.Contains(plainOut, "x?]0;pwn?.go") {
		t.Errorf("control chars not replaced: %s", plainOut)
	}
	if !strings.Contains(out, st.Green("+")) || !strings.Contains(out, st.Red("-")) {
		t.Errorf("diffstat graph not coloured: %q", out)
	}
	sum := hang + " 2 files changed, 1 insertion(+), 3 deletions(-)"
	if !strings.Contains(plainOut, "\n"+sum+"\n") {
		t.Errorf("summary not on its own line: %s", plainOut)
	}
	if strings.Contains(plainOut, "?\n"+sum) {
		t.Errorf("summary joined with '?': %s", plainOut)
	}
	if !strings.Contains(out, st.Blue("pr_open")) {
		t.Errorf("state word not coloured: %q", out)
	}
}

func TestRenderZeroStyleIsPlain(t *testing.T) {
	it := &Item{
		Repo:     "/r/repo/.git",
		Branch:   "feat/x",
		Reason:   "merged",
		Worktree: "/w",
		State:    "done",
		Status:   []string{"M  a.go"},
		Diffstat: "a.go | 1 +",
	}
	want := "repo: feat/x\n" +
		"  reason:   merged\n" +
		"  last:     done\n" +
		"  issue/PR: no PR\n" +
		"  worktree: /w\n" +
		"  uncommitted: 1\n" +
		"    M  a.go\n" +
		"  diffstat:\n" +
		"    a.go | 1 +\n"
	if got := render(it, style.Style{}); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}
