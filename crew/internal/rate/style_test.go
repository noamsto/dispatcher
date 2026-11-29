package rate

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/style"
)

var sgrRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripSGR(s string) string { return sgrRE.ReplaceAllString(s, "") }

func runStyled(t *testing.T, store *string, req Request, on bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ratings.jsonl")
	if err := os.WriteFile(path, []byte(*store), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Run(req, bus.Paths{}, "/repo", &out, &errb, Options{
		StorePath: path,
		Git:       fakeGit(widgetsOrigin, "/repo"),
		Clock:     clock.Clock{Now: func() time.Time { return adviseNow }},
		Style:     style.Style{On: on},
	})
	if code != 0 || errb.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	return out.String()
}

func TestStyledReportStripsToThePlainReport(t *testing.T) {
	store := readTestdata(t, "worked_example.jsonl")
	req := Request{Report: true, Pooled: true}
	plain := runStyled(t, &store, req, false)
	got := runStyled(t, &store, req, true)
	if got == plain {
		t.Fatal("forced-colour report carries no SGR")
	}
	if stripSGR(got) != plain {
		t.Errorf("stripped styled report =\n%s\nwant\n%s", stripSGR(got), plain)
	}
}

func TestStyledReportMarksHeaderSmallSamplesAndMerge(t *testing.T) {
	store := readTestdata(t, "worked_example.jsonl")
	got := runStyled(t, &store, Request{Report: true, Pooled: true}, true)
	st := style.Style{On: true}
	lines := strings.Split(got, "\n")

	for _, name := range []string{"engine", "merge%", "cost"} {
		if !strings.Contains(lines[0], st.Bold(name)) {
			t.Errorf("header lacks bold %q: %q", name, lines[0])
		}
	}
	if !strings.Contains(got, st.Dim("0.5(2)!")) && !strings.Contains(got, st.Dim("67!")) {
		t.Errorf("no dimmed ! cell:\n%q", got)
	}
	if !strings.Contains(got, st.Dim("67!")) {
		t.Errorf("! cell not dimmed with its ! kept:\n%q", got)
	}
	if strings.Contains(got, st.Dim("90(10)")) {
		t.Error("a measured cell was dimmed")
	}
	if regexp.MustCompile(`\x1b\[(?:1|38;[0-9;]+)m\s|\s\x1b\[0m`).MatchString(got) {
		t.Error("SGR wraps padding")
	}
	legend := "! own sample < 5 \u2014 anecdote, not evidence.   value(k) = measured over k of n runs.   \u2014 = unmeasured."
	if !strings.Contains(got, st.Dim(legend)) {
		t.Errorf("legend not dimmed:\n%q", got)
	}
}

func TestStyledReportShadesWithinTier(t *testing.T) {
	closed := func(id string) string {
		r := mergedRow("acme/widgets", id, "claude", "sonnet", "deep", "high")
		r = strings.Replace(r, `"pr_state":"MERGED"`, `"pr_state":"CLOSED"`, 1)
		return strings.Replace(r, `"outcome":"merged"`, `"outcome":"closed"`, 1)
	}
	store := storeOf(
		mergedRow("acme/widgets", "a1", "claude", "opus", "deep", "high"),
		mergedRow("acme/widgets", "a2", "claude", "opus", "deep", "high"),
		mergedRow("acme/widgets", "a3", "claude", "opus", "deep", "high"),
		mergedRow("acme/widgets", "a4", "claude", "opus", "deep", "high"),
		mergedRow("acme/widgets", "a5", "claude", "opus", "deep", "high"),
		mergedRow("acme/widgets", "b1", "claude", "sonnet", "deep", "high"),
		mergedRow("acme/widgets", "b2", "claude", "sonnet", "deep", "high"),
		mergedRow("acme/widgets", "b3", "claude", "sonnet", "deep", "high"),
		closed("b4"), closed("b5"),
	)
	req := Request{Report: true}
	got := runStyled(t, store, req, true)
	if stripSGR(got) != runStyled(t, store, req, false) {
		t.Fatal("styled output does not strip to the plain output")
	}
	st := style.Style{On: true}
	if !strings.Contains(got, st.Green("100")) || !strings.Contains(got, st.Red("60")) {
		t.Errorf("merge%% not shaded green/red:\n%q", got)
	}
}

func TestStyledAdviseStripsToThePlainAdvice(t *testing.T) {
	store := adviseFixture()
	req := Request{Advise: true, Args: []string{"claude", "standard"}}
	plain := runStyled(t, store, req, false)
	got := runStyled(t, store, req, true)
	if stripSGR(got) != plain {
		t.Errorf("stripped styled advice =\n%s\nwant\n%s", stripSGR(got), plain)
	}
	st := style.Style{On: true}
	title := strings.SplitN(plain, "\n", 2)[0]
	if !strings.HasPrefix(got, st.Bold(title)+"\n") {
		t.Errorf("title not bold:\n%q", got)
	}
	if !strings.Contains(got, st.Dim("100% (2 of 2 settled)!")) {
		t.Errorf("! figure not dimmed with its ! kept:\n%q", got)
	}
}

func TestStyledAdviseShadesMergeAcrossRows(t *testing.T) {
	good := advRows("acme/widgets", "opus", 6)
	bad := advRows("acme/widgets", "sonnet", 5)
	for i := range bad[:2] {
		bad[i] = strings.Replace(bad[i], `"pr_state":"MERGED"`, `"pr_state":"CLOSED"`, 1)
		bad[i] = strings.Replace(bad[i], `"outcome":"merged"`, `"outcome":"closed"`, 1)
	}
	store := storeOf(append(good, bad...)...)
	req := Request{Advise: true, Args: []string{"claude", "standard"}}
	got := runStyled(t, store, req, true)
	if stripSGR(got) != runStyled(t, store, req, false) {
		t.Fatal("styled output does not strip to the plain output")
	}
	st := style.Style{On: true}
	if !strings.Contains(got, st.Green("100% (6 of 6 settled)")) {
		t.Errorf("higher merge not green:\n%q", got)
	}
	if !strings.Contains(got, "\x1b[38;2;243;139;168m") {
		t.Errorf("lower merge not red:\n%q", got)
	}
}
