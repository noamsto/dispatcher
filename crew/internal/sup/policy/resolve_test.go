package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// resolveTree builds, under a fresh root:
//
//	work/sub/            work/file
//	work/link -> elsewhere/dir
//	work/dangle -> nope
//	work/loopa <-> work/loopb
//	elsewhere/dir/       elsewhere/x
func resolveTree(t *testing.T) Context {
	t.Helper()
	c := testContext(t)
	root := filepath.Dir(c.Work)
	for _, d := range []string{"work/sub", "elsewhere/dir"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"work/file", "elsewhere/x"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{
		"work/link":   filepath.Join(root, "elsewhere/dir"),
		"work/dangle": filepath.Join(root, "nope"),
		"work/loopa":  filepath.Join(root, "work/loopb"),
		"work/loopb":  filepath.Join(root, "work/loopa"),
	} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestResolve(t *testing.T) {
	c := resolveTree(t)
	w := c.Work
	else_ := filepath.Join(filepath.Dir(w), "elsewhere")
	tests := []struct {
		name, path, want string
		ok               bool
	}{
		{"existing", w + "/sub", w + "/sub", true},
		{"symlinked parent out", w + "/link/new", else_ + "/dir/new", true},
		{"dotdot physical missing leaf", w + "/link/../new", else_ + "/new", true},
		{"dotdot physical existing leaf", w + "/link/../x", else_ + "/x", true},
		{"missing nested tail", w + "/link/n1/n2/f", else_ + "/dir/n1/n2/f", true},
		{"missing tail trailing slash", w + "/sub/n1/", w + "/sub/n1", true},
		{"dangling leaf", w + "/dangle", "", false},
		{"dangling parent", w + "/dangle/new", "", false},
		{"loop", w + "/loopa", "", false},
		{"loop parent", w + "/loopa/x", "", false},
		{"missing tail dotdot", w + "/n1/../x", "", false},
		{"missing tail dot", w + "/n1/./x", "", false},
		{"missing tail empty component", w + "/n1//x", "", false},
		{"file as dir", w + "/file/x", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolve(tt.path)
			want := Target{Lexical: tt.path, Resolved: tt.want, OK: tt.ok}
			if got != want {
				t.Fatalf("resolve(%q) = %+v, want %+v", tt.path, got, want)
			}
		})
	}
}

func TestTargets(t *testing.T) {
	c := resolveTree(t)
	w := c.Work
	else_ := filepath.Join(filepath.Dir(w), "elsewhere")
	ok := func(lex, res string) Target { return Target{Lexical: lex, Resolved: res, OK: true} }
	workT := ok(w, w)
	unres := Target{}
	tests := []struct {
		name   string
		engine string
		req    event.Request
		want   []Target
	}{
		{"claude relative joined to work", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":"sub/f"}`)},
			[]Target{ok(w+"/sub/f", w+"/sub/f")}},
		{"claude notebook path", "claude",
			event.Request{Tool: "NotebookEdit", Input: json.RawMessage(`{"notebook_path":"` + w + `/sub/n.ipynb"}`)},
			[]Target{ok(w+"/sub/n.ipynb", w+"/sub/n.ipynb")}},
		{"claude dotdot judged both ways", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":"link/../x"}`)},
			[]Target{ok(w+"/link/../x", else_+"/x"), ok(w+"/x", w+"/x")}},
		{"claude write no path", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{}`)}, []Target{unres}},
		{"claude write empty path", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":""}`)}, []Target{unres}},
		{"claude write non-string path", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":3}`)}, []Target{unres}},
		{"claude write invalid input", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`[]`)}, []Target{unres}},
		{"claude grep non-string path", "claude",
			event.Request{Tool: "Grep", Input: json.RawMessage(`{"pattern":"x","path":["a"]}`)}, []Target{unres}},
		{"claude grep no path", "claude",
			event.Request{Tool: "Grep", Input: json.RawMessage(`{"pattern":"x"}`)}, []Target{workT}},
		{"claude glob no path", "claude",
			event.Request{Tool: "Glob", Input: json.RawMessage(`{"pattern":"*"}`)}, []Target{workT}},
		{"claude bash", "claude",
			event.Request{Tool: "Bash", Input: json.RawMessage(`{"command":"cat /etc/passwd"}`), BlockedPath: "/etc/passwd"}, nil},
		{"claude blocked and detail paths", "claude",
			event.Request{Tool: "Edit", Input: json.RawMessage(`{"file_path":"` + w + `/sub/a"}`),
				BlockedPath: else_ + "/x", Detail: event.Detail{Path: w + "/sub/a"}},
			[]Target{ok(w+"/sub/a", w+"/sub/a"), ok(else_+"/x", else_+"/x")}},
		{"claude no input path but blocked path", "claude",
			event.Request{Tool: "Read", Input: json.RawMessage(`{}`), BlockedPath: else_ + "/x"},
			[]Target{unres, ok(else_+"/x", else_+"/x")}},
		{"pi at path", "pi",
			event.Request{Tool: "write", Input: json.RawMessage(`{"path":"@sub/f"}`)},
			[]Target{ok(w+"/sub/f", w+"/sub/f")}},
		{"pi home", "pi",
			event.Request{Tool: "write", Input: json.RawMessage(`{"path":"~/x"}`)},
			[]Target{ok(c.Home+"/x", c.Home+"/x")}},
		{"pi bare home", "pi",
			event.Request{Tool: "ls", Input: json.RawMessage(`{"path":"~"}`)},
			[]Target{ok(c.Home, c.Home)}},
		{"pi file url", "pi",
			event.Request{Tool: "edit", Input: json.RawMessage(`{"path":"file://` + else_ + `/x"}`)},
			[]Target{ok(else_+"/x", else_+"/x")}},
		{"pi file url localhost", "pi",
			event.Request{Tool: "edit", Input: json.RawMessage(`{"path":"file://localhost` + else_ + `/x"}`)},
			[]Target{ok(else_+"/x", else_+"/x")}},
		{"pi file url foreign host", "pi",
			event.Request{Tool: "edit", Input: json.RawMessage(`{"path":"file://evil` + else_ + `/x"}`)},
			[]Target{{Lexical: "file://evil" + else_ + "/x"}}},
		{"pi file url encoded slash", "pi",
			event.Request{Tool: "edit", Input: json.RawMessage(`{"path":"file://` + else_ + `%2Fx"}`)},
			[]Target{{Lexical: "file://" + else_ + "%2Fx"}}},
		{"pi relative joined to work", "pi",
			event.Request{Tool: "write", Input: json.RawMessage(`{"path":"sub/f"}`)},
			[]Target{ok(w+"/sub/f", w+"/sub/f")}},
		{"pi unicode space", "pi",
			event.Request{Tool: "write", Input: json.RawMessage(`{"path":"sub/a b　c"}`)},
			[]Target{ok(w+"/sub/a b c", w+"/sub/a b c")}},
		{"pi read no path", "pi",
			event.Request{Tool: "read", Input: json.RawMessage(`{}`)}, []Target{workT}},
		{"pi find empty path", "pi",
			event.Request{Tool: "find", Input: json.RawMessage(`{"path":""}`)}, []Target{workT}},
		{"pi write no path", "pi",
			event.Request{Tool: "write", Input: json.RawMessage(`{"content":"x"}`)}, []Target{unres}},
		{"pi write non-string path", "pi",
			event.Request{Tool: "write", Input: json.RawMessage(`{"path":{}}`)}, []Target{unres}},
		{"pi bash", "pi",
			event.Request{Tool: "bash", Input: json.RawMessage(`{"command":"ls"}`)}, nil},
		{"claude spelling not pi-normalized", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":"@sub/f"}`)},
			[]Target{ok(w+"/@sub/f", w+"/@sub/f")}},
		{"claude home judged both ways", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":"~/x"}`)},
			[]Target{ok(w+"/~/x", w+"/~/x"), ok(c.Home+"/x", c.Home+"/x")}},
		{"claude bare home", "claude",
			event.Request{Tool: "Read", Input: json.RawMessage(`{"file_path":"~"}`)},
			[]Target{ok(w+"/~", w+"/~"), ok(c.Home, c.Home)}},
		{"claude trimmed judged both ways", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":"\ufeff ` + else_ + `/x\n"}`)},
			[]Target{ok(w+"/\ufeff "+else_+"/x\n", w+"/\ufeff "+else_+"/x\n"), ok(else_+"/x", else_+"/x")}},
		{"claude padded home", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":" ~/x"}`)},
			[]Target{ok(w+"/ ~/x", w+"/ ~/x"), ok(c.Home+"/x", c.Home+"/x")}},
		{"claude blank path", "claude",
			event.Request{Tool: "Write", Input: json.RawMessage(`{"file_path":"  "}`)},
			[]Target{ok(w+"/  ", w+"/  "), unres}},
		{"pi padded at path", "pi",
			event.Request{Tool: "write", Input: json.RawMessage(`{"path":" @sub/f"}`)},
			[]Target{ok(w+"/ @sub/f", w+"/ @sub/f"), ok(w+"/sub/f", w+"/sub/f")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := c
			c.Engine = tt.engine
			p, err := New(c)
			if err != nil {
				t.Fatal(err)
			}
			tt.req.Engine = tt.engine
			if got := p.targets(&tt.req); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("targets = %+v\nwant      %+v", got, tt.want)
			}
		})
	}
}
