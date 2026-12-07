package reap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// squashOnMain lands the given name/body pairs as one commit on main and
// points origin/main at it, the way a squash merge folds a branch's commits.
func (f *fx) squashOnMain(files ...string) {
	f.t.Helper()
	for i := 0; i < len(files); i += 2 {
		if err := os.WriteFile(filepath.Join(f.main, files[i]), []byte(files[i+1]), 0o644); err != nil {
			f.t.Fatal(err)
		}
		runGit(f.t, f.main, "add", files[i])
	}
	runGit(f.t, f.main, "commit", "-q", "-m", "squash")
	runGit(f.t, f.main, "update-ref", "refs/remotes/origin/main", "main")
}

const squashLabel = "; content on main via squash"

func TestContentLandedSquashMergedPRIsReaped(t *testing.T) {
	f := tipPastFx(t, 0)
	f.squashOnMain("later.txt", "x\n")
	f.portBOK(Request{})
	f.wantOut("crew reap: reaped feat/r (MERGED" + squashLabel + ")")
	f.portBWantAbsent(f.wt)
	if f.portBBranchExists() {
		t.Fatal("branch kept")
	}
}

func TestContentLandedButDirtyIsKept(t *testing.T) {
	f := tipPastFx(t, 0)
	f.squashOnMain("later.txt", "x\n")
	if err := os.WriteFile(filepath.Join(f.wt, "scratch.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.portBOK(Request{})
	if out := f.stdout.String(); !strings.Contains(out, "keeping feat/r — ") || !strings.Contains(out, "uncommitted changes") {
		t.Fatalf("out %q", out)
	}
	f.portBWantPresent(f.wt)
	f.portBWantPresent(filepath.Join(f.wt, "scratch.txt"))
	if !f.portBBranchExists() {
		t.Fatal("branch deleted")
	}
}

func TestContentNotOnMainIsKept(t *testing.T) {
	f := tipPastFx(t, 0)
	f.squashOnMain("other.txt", "z\n")
	f.portBOK(Request{})
	f.wantOut("crew reap: keeping feat/r — its tip has commits past "+prURL, "crew reap: nothing reclaimed")
	f.portBWantPresent(f.wt)
}

func TestContentLandedTamperedGitIsKept(t *testing.T) {
	f := tipPastFx(t, 0)
	f.squashOnMain("later.txt", "x\n")
	elsewhere := filepath.Join(f.root, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.wt, ".git"), []byte("gitdir: "+elsewhere+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.portBOK(Request{})
	if out := f.stdout.String(); !strings.Contains(out, "its .git does not point at its git admin dir") {
		t.Fatalf("out %q", out)
	}
	f.portBWantPresent(f.wt)
}

func TestContentLandedClosedIssueSquashIsReaped(t *testing.T) {
	f := portFIssueFx(t)
	f.portBCommit("more.txt", "m\n")
	f.squashOnMain("work.txt", "x\n", "more.txt", "m\n")
	f.portBOK(Request{})
	f.wantOut("crew reap: reaped feat/r (issue #5 CLOSED" + squashLabel + ")")
	f.portBWantAbsent(f.wt)
	if f.portBBranchExists() {
		t.Fatal("branch kept")
	}
}

func TestContentLandedConflictIsKept(t *testing.T) {
	f := tipPastFx(t, 0)
	f.squashOnMain("later.txt", "y\n")
	f.portBOK(Request{})
	f.wantOut("crew reap: keeping feat/r — its tip has commits past "+prURL, "crew reap: nothing reclaimed")
	f.portBWantPresent(f.wt)
}

func TestContentLandedPushedModeKeepsBranch(t *testing.T) {
	f := portEPushedFx(t)
	f.portBCommit("work.txt", "x\n")
	f.portBCommit("more.txt", "m\n")
	f.squashOnMain("work.txt", "x\n", "more.txt", "m\n")
	f.portBOK(Request{})
	f.wantOut("crew reap: reaped feat/r (no PR, work pushed" + squashLabel + ")")
	f.portBWantAbsent(f.wt)
	if !f.portBBranchExists() {
		t.Fatal("branch deleted")
	}
}
