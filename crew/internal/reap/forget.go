package reap

import (
	_ "embed"
	"os"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/identity"
	"github.com/noamsto/dispatcher/crew/internal/jqrun"
	"github.com/noamsto/dispatcher/crew/internal/marks"
)

//go:embed forget.jq
var forgetProg string

// forget is `_reap_forget`: drop the reaped branch's grants, protocol-dirs and
// leads files and its sessions' await marks, phase-status and
// directive-delivery records, by exact derived path, and its --read-repo
// reference copies (the artifacts/<branch>/refs tree). artifacts/<branch>
// itself stays: it can hold a --discard patch. Best-effort throughout. A layout-2 crewID
// adds its own log's sessions, whose marks live under its store dir.
func (r *run) forget(branch, crewID string) {
	dir := r.paths.Dir
	parent := ""
	if i := strings.LastIndex(branch, "/"); i >= 0 {
		parent = branch[:i]
	}
	for _, cat := range []string{"grants", "protocol-dirs", "leads"} {
		if chainBad(dir+"/"+cat, parent) != "" {
			continue
		}
		leaf := dir + "/" + cat + "/" + branch
		if fi, err := os.Lstat(leaf); err == nil && fi.Mode().IsRegular() {
			rmF(leaf)
		}
	}

	if chainBad(dir+"/artifacts", branch) == "" {
		refs := dir + "/artifacts/" + branch + "/refs"
		if fi, err := os.Lstat(refs); err == nil && fi.IsDir() {
			_ = os.RemoveAll(refs)
		}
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
