package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// layoutFixture is newDecideFixture with the crew's own dir where each layout
// keeps it: layout 1 under the repo crew dir, layout 2 under the state root.
// Artifacts and grants stay in the repo crew dir either way. It also makes the
// worker's private temporary dir.
func layoutFixture(t *testing.T, engine string, layout int) (f decideFixture, tmp string) {
	t.Helper()
	f = newDecideFixture(t, engine)
	f.c.CrewDir = filepath.Join(f.crew, "crews", "c1")
	if layout == 2 {
		f.c.CrewDir = filepath.Join(f.root, "state", "crew", "crews", "c1")
	}
	mkdir(t, f.c.CrewDir)
	tmp = filepath.Join(f.root, "cache", "dispatcher", "tmp", "0123456789abcdef")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	f.c.TmpDir = tmp
	return f, tmp
}

func writeOf(engine, path string) *event.Request {
	if engine == "pi" {
		return permReq("pi", "write", pathIn(path))
	}
	return claudeReq("Write", filePath(path))
}

func removeAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

func TestDecideWorkerWriteRoots(t *testing.T) {
	j := filepath.Join
	type tc struct{ name, path, want, reason string }
	for _, engine := range []string{"claude", "pi"} {
		for _, layout := range []int{1, 2} {
			prefix := fmt.Sprintf("%s layout %d", engine, layout)

			t.Run(prefix+" artifacts dir present", func(t *testing.T) {
				f, tmp := layoutFixture(t, engine, layout)
				p := f.policy(t)
				for _, c := range []tc{
					{"new artifacts file", j(f.artifacts, "review.diff"), "allow_once", "under a writable root"},
					{"new nested artifacts file", j(f.artifacts, "d", "issue.d2"), "allow_once", "under a writable root"},
					{"new tmp file", j(tmp, "pr-body.md"), "allow_once", "under a writable root"},
					{"new nested tmp file", j(tmp, "d", "e"), "allow_once", "under a writable root"},
					{"another branch's artifacts", j(f.crew, "artifacts", "feat", "y", "n.md"), "deny", "crew dir"},
					{"the branch's grants", j(f.crew, "grants", "feat", "x"), "deny", "crew dir"},
					{"the crew's own dir", j(f.c.CrewDir, "n"), "deny", "crew dir"},
					{"shared /tmp", "/tmp/x", "escalate", "not under a writable root"},
					{"beside the tmp dir", j(filepath.Dir(tmp), "other", "x"), "escalate", "not under a writable root"},
					{"home", j(f.c.Home, "x"), "escalate", "not under a writable root"},
					{"artifacts .claude skill", j(f.artifacts, ".claude", "skills", "x", "SKILL.md"), "deny", "worker dir .claude"},
					{"artifacts nested .Claude", j(f.artifacts, "d", ".Claude", "agents", "a.md"), "deny", "worker dir .claude"},
					{"tmp .claude skill", j(tmp, ".claude", "skills", "x", "SKILL.md"), "deny", "worker dir .claude"},
					{"tmp clone .git", j(tmp, "clone", ".git", "config"), "deny", "worker dir .git"},
					{"tmp .claude-ish name", j(tmp, ".claude.bak"), "allow_once", "under a writable root"},
				} {
					wantOutcome(t, prefix+" "+c.name, p.Decide(writeOf(engine, c.path)), c.want, c.reason)
				}
			})

			for _, absent := range []string{"leaf", "artifacts"} {
				t.Run(prefix+" artifacts dir absent: "+absent, func(t *testing.T) {
					f, _ := layoutFixture(t, engine, layout)
					gone := f.artifacts
					if absent == "artifacts" {
						gone = j(f.crew, "artifacts")
					}
					removeAll(t, gone)
					p := f.policy(t)
					for _, path := range []string{j(f.artifacts, "review.diff"), j(f.artifacts, "d", "issue.d2")} {
						wantOutcome(t, prefix+" "+path, p.Decide(writeOf(engine, path)), "allow_once", "under a writable root")
					}
					wantOutcome(t, prefix+" other branch", p.Decide(writeOf(engine, j(f.crew, "artifacts", "feat", "y", "n"))), "deny", "crew dir")
				})
			}

			t.Run(prefix+" artifacts link to outside", func(t *testing.T) {
				f, _ := layoutFixture(t, engine, layout)
				symlink(t, f.outside, j(f.artifacts, "out"))
				p := f.policy(t)
				wantOutcome(t, prefix+" through link", p.Decide(writeOf(engine, j(f.artifacts, "out", "n"))), "escalate", "not under a writable root")
			})

			t.Run(prefix+" artifacts dir is a link to outside", func(t *testing.T) {
				f, _ := layoutFixture(t, engine, layout)
				removeAll(t, f.artifacts)
				symlink(t, f.outside, f.artifacts)
				p := f.policy(t)
				wantOutcome(t, prefix+" linked dir", p.Decide(writeOf(engine, j(f.artifacts, "n"))), "escalate", "not under a writable root")
			})

			t.Run(prefix+" branch parent is a link", func(t *testing.T) {
				f, _ := layoutFixture(t, engine, layout)
				parent := filepath.Dir(f.artifacts)
				removeAll(t, parent)
				mkdir(t, j(f.outside, "x"))
				symlink(t, f.outside, parent)
				p := f.policy(t)
				wantOutcome(t, prefix+" linked parent", p.Decide(writeOf(engine, j(f.artifacts, "n"))), "escalate", "not under a writable root")
			})
		}
	}
}

func TestDecideTmpDirRefused(t *testing.T) {
	j := filepath.Join
	for _, c := range []struct {
		name   string
		mutate func(t *testing.T, f *decideFixture, tmp string) string
	}{
		{"symlink to a private dir", func(t *testing.T, f *decideFixture, tmp string) string {
			link := j(f.root, "tmplink")
			symlink(t, tmp, link)
			f.c.TmpDir = link
			return j(link, "n")
		}},
		{"group-readable", func(t *testing.T, f *decideFixture, tmp string) string {
			if err := os.Chmod(tmp, 0o750); err != nil {
				t.Fatal(err)
			}
			return j(tmp, "n")
		}},
		{"missing", func(t *testing.T, f *decideFixture, tmp string) string {
			removeAll(t, tmp)
			return j(tmp, "n")
		}},
		{"home", func(t *testing.T, f *decideFixture, tmp string) string {
			f.c.TmpDir = f.c.Home
			return j(f.c.Home, "n")
		}},
		{"an ancestor of home", func(t *testing.T, f *decideFixture, tmp string) string {
			f.c.TmpDir = f.root
			if err := os.Chmod(f.root, 0o700); err != nil {
				t.Fatal(err)
			}
			return j(f.root, "n")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, tmp := layoutFixture(t, "pi", 1)
			path := c.mutate(t, &f, tmp)
			wantOutcome(t, c.name, f.policy(t).Decide(writeOf("pi", path)), "escalate", "not under a writable root")
		})
	}
}

func TestNewTmpDirRelative(t *testing.T) {
	f, _ := layoutFixture(t, "pi", 1)
	f.c.TmpDir = "rel/tmp"
	if _, err := New(f.c); err == nil {
		t.Fatal("New accepted a relative tmp dir")
	}
}

func TestArtifactsCanon(t *testing.T) {
	root := isolate(t)
	crew := root + "/crew"
	mkdir(t, crew+"/artifacts/feat")
	for _, c := range []struct {
		branch, want string
		ok           bool
	}{
		{"feat/x", crew + "/artifacts/feat/x", true},
		{"other/x", crew + "/artifacts/other/x", true},
		{"feat", crew + "/artifacts/feat", true},
		{"feat/../x", "", false},
		{"./x", "", false},
	} {
		got, ok := artifactsCanon(crew, c.branch)
		if got != c.want || ok != c.ok {
			t.Errorf("artifactsCanon(%q) = %q, %v; want %q, %v", c.branch, got, ok, c.want, c.ok)
		}
	}
	if _, ok := artifactsCanon(root+"/missing", "feat/x"); ok {
		t.Error("artifactsCanon accepted a crew dir that does not exist")
	}
	mkfile(t, crew+"/artifacts/file")
	if _, ok := artifactsCanon(crew, "file/x"); ok {
		t.Error("artifactsCanon accepted a branch component that is a file")
	}
}
