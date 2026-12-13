package reap

import (
	_ "embed"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/identity"
	"github.com/noamsto/dispatcher/crew/internal/jqrun"
	"github.com/noamsto/dispatcher/crew/internal/marks"
)

//go:embed forget.jq
var forgetProg string

// forget is `_reap_forget`: drop the reaped branch's grants, protocol-dirs,
// leads and tasks files and its sessions' await marks, phase-status and
// directive-delivery records, by exact derived path, and its --read-repo
// export copies (each <name> dir with its <name>.source sidecar under
// artifacts/<branch>/refs, then refs itself once empty). The rest of
// artifacts/<branch> stays: it can hold a --discard patch. Best-effort
// throughout. A layout-2 crewID adds its own log's sessions, whose marks live
// under its store dir.
func (r *run) forget(branch, crewID string) {
	// The branch comes from a self-asserted bus row; a .. component would
	// resolve the derived paths outside the crew dir.
	if strings.HasPrefix(branch, "/") || slices.ContainsFunc(strings.Split(branch, "/"), func(c string) bool {
		return c == "" || c == "." || c == ".."
	}) {
		return
	}
	dir := r.paths.Dir
	parent := ""
	if i := strings.LastIndex(branch, "/"); i >= 0 {
		parent = branch[:i]
	}
	for _, cat := range []string{"grants", "protocol-dirs", "leads", "tasks"} {
		if chainBad(dir+"/"+cat, parent) != "" {
			continue
		}
		leaf := dir + "/" + cat + "/" + branch
		if fi, err := os.Lstat(leaf); err == nil && fi.Mode().IsRegular() {
			rmF(leaf)
		}
	}

	if chainBad(dir+"/artifacts", branch) == "" {
		forgetRefs(dir+"/artifacts", branch)
	}

	raws, err := readRaws(r.paths.Log)
	if bc, cerr := r.paths.Crew(crewID); crewID != "" && cerr == nil && bc.Layout == 2 {
		if more, merr := readRaws(bc.Log); merr == nil {
			raws, err = append(raws, more...), nil
		}
	}
	if err != nil {
		return
	}
	pairs, err := jqrun.RunAny(forgetProg, raws, r.nowSec(), map[string]any{"b": branch})
	if err != nil {
		return
	}
	for _, pair := range cells(pairs) {
		c, id := pair[0], pair[1]
		if c == "" || id == "" {
			continue
		}
		markDir := dir
		if bc, err := r.paths.Crew(c); err == nil {
			markDir = bc.State
		}
		rmF(marks.Path(markDir, c, id))
		rmF(marks.LockPath(markDir, c, id))
		key := sanitize(id)
		rmF(dir + "/phase-status/" + key + "." + strconv.FormatUint(uint64(identity.CKsum([]byte(id))), 10))
		d := dir + "/directive-delivery/" + key
		if fi, err := os.Lstat(d); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if data, err := os.ReadFile(d); err == nil && line2(string(data)) == id {
			rmF(d)
		}
	}
}

var refNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// forgetRefs removes only export-shaped entries of artifacts/<branch>/refs: a
// former branch literally named <branch>/refs keeps its whole artifacts dir
// there. os.Root only confines resolution to artifacts and still follows
// symlinks inside it, so each component down to refs is opened through its
// parent handle and compared (SameFile) with its Lstat; every read and removal
// then goes through the pinned refs handle.
func forgetRefs(artifacts, branch string) {
	cur, err := os.OpenRoot(artifacts)
	if err != nil {
		return
	}
	handles := []*os.Root{cur}
	defer func() {
		for _, h := range handles {
			_ = h.Close()
		}
	}()
	var parent *os.Root
	var pinned fs.FileInfo
	walked := ""
	for _, c := range strings.Split(branch+"/refs", "/") {
		walked += c
		fi, err := cur.Lstat(c)
		if err != nil || !fi.IsDir() {
			return
		}
		if forgetRefsBeforeOpen != nil {
			forgetRefsBeforeOpen(walked)
		}
		walked += "/"
		next, err := cur.OpenRoot(c)
		if err != nil {
			return
		}
		handles = append(handles, next)
		if st, err := next.Stat("."); err != nil || !os.SameFile(st, fi) {
			return
		}
		parent, cur, pinned = cur, next, fi
	}
	ents, err := fs.ReadDir(cur.FS(), ".")
	if err != nil {
		return
	}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".source")
		if !ok || !e.Type().IsRegular() || !refNameRe.MatchString(name) || strings.HasSuffix(name, ".source") {
			continue
		}
		if fi, err := cur.Lstat(name); err == nil && fi.IsDir() {
			_ = cur.RemoveAll(name)
		}
		_ = cur.Remove(e.Name())
	}
	if fi, err := parent.Lstat("refs"); err == nil && os.SameFile(fi, pinned) {
		_ = parent.Remove("refs")
	}
}

// forgetRefsBeforeOpen is a test hook run between forgetRefs's Lstat and
// OpenRoot of each path component, given the path walked so far (relative to
// artifacts); nil in production.
var forgetRefsBeforeOpen func(walked string)

// sanitize is `tr -c 'A-Za-z0-9._-' '_'`, bytewise.
func sanitize(s string) string {
	b := []byte(s)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			b[i] = '_'
		}
	}
	return string(b)
}

// line2 is `$(sed -n 2p file)`.
func line2(data string) string {
	lines := strings.SplitN(data, "\n", 3)
	if len(lines) < 2 {
		return ""
	}
	return lines[1]
}

// chainBad is `_chain_bad <root> <relpath>`: the first path from root down
// through each component of relpath that is a symlink or exists as a
// non-directory, else "".
func chainBad(root, rel string) string {
	p := root
	parts := []string{""}
	if rel != "" {
		parts = append(parts, strings.Split(rel, "/")...)
	}
	for _, part := range parts {
		if part != "" {
			p += "/" + part
		}
		if fi, err := os.Lstat(p); err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir()) {
			return p
		}
	}
	return ""
}
