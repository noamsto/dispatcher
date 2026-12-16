package policy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Root is an allowed read root: an operand matches it as Spelled or as Canon
// (symlinks resolved). Immutable roots allow walks and hard links.
type Root struct {
	Spelled, Canon string
	Immutable      bool
}

// realpath is `realpath -e`: every component must exist; the result is
// absolute with symlinks resolved.
func realpath(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Abs(r)
}

// lexClean reports whether p is absolute with no `.` or `..` component, no
// `//` and no trailing `/` (so `/` itself is not clean).
func lexClean(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	q := p + "/"
	return !strings.Contains(q, "//") && !strings.Contains(q, "/./") && !strings.Contains(q, "/../")
}

// SecretPath matches case-blind: a case-insensitive filesystem (macOS) opens
// `.ENV` as `.env`.
func SecretPath(p string) bool {
	l := strings.ToLower(p)
	base := l[strings.LastIndexByte(l, '/')+1:]
	if strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") ||
		strings.HasPrefix(base, "id_") || strings.Contains(base, "credentials") ||
		strings.HasSuffix(base, ".netrc") || strings.Contains(base, "secret") {
		return true
	}
	for _, part := range strings.Split(l, "/") {
		switch part {
		case ".ssh", ".gnupg", ".aws", ".kube", ".docker", ".password-store", "keyrings":
			return true
		}
	}
	return false
}

// CheckPaths holds every operand of c to its kind under some root, the first
// failing operand's refusal as the error.
func CheckPaths(c Command, roots []Root) error {
	for _, o := range c.Operands {
		if err := pathCheck(o, c.Base, roots); err != nil {
			return err
		}
	}
	return nil
}

// pathCheck passes when the operand passes underRoot for any root it lies
// under, as spelled or canonicalised; otherwise the last root's failure is the
// reason.
func pathCheck(o Operand, base string, roots []Root) error {
	p := o.Path
	reason := "path: not under an allowed root: " + o.Path
	if !strings.HasPrefix(p, "/") {
		if base == "" {
			return errors.New("path: a relative operand without a leading cd: " + o.Path)
		}
		p = base + "/" + p
	}
	if !lexClean(p) {
		return errors.New("path: a . or .. component, // or a trailing /: " + o.Path)
	}
	if SecretPath(p) {
		return errors.New("path: a secret: " + o.Path)
	}
	for _, root := range roots {
		for _, r := range []string{root.Spelled, root.Canon} {
			var rem string
			switch {
			case p == r:
			case strings.HasPrefix(p, r+"/"):
				rem = p[len(r):]
			default:
				continue
			}
			fail := underRoot(p, rem, root, o.Kind)
			if fail == "" {
				return nil
			}
			reason = fail
		}
	}
	return errors.New(reason)
}

// underRoot checks that p is rem below root: no symlink from the root's
// canonical form down, it resolves to exactly canonical root + rem, and it is
// of kind. It returns the failure text, "" on a pass.
func underRoot(p, rem string, root Root, kind PathKind) string {
	if rem != "" {
		q := root.Canon
		for _, part := range strings.Split(rem[1:], "/") {
			q += "/" + part
			if fi, err := os.Lstat(q); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				return "path: a symlink component: " + p
			}
		}
	}
	resolved, err := realpath(p)
	if err != nil || resolved != root.Canon+rem {
		return "path: does not resolve to itself: " + p
	}
	if SecretPath(resolved) {
		return "path: a secret: " + p
	}

	var isFile, isDir bool
	if fi, err := os.Stat(resolved); err == nil {
		isFile, isDir = fi.Mode().IsRegular(), fi.IsDir()
	}
	if kind == KindFileOrWalk {
		kind = KindFile
		if isDir {
			kind = KindWalk
		}
	}
	switch kind {
	case KindFile, KindFileOrWalk:
		if !isFile {
			return "path: not a regular file: " + p
		}
	case KindDir:
		if !isDir {
			return "path: not a directory: " + p
		}
	case KindFileOrDir:
		if !isFile && !isDir {
			return "path: not a regular file or directory: " + p
		}
	case KindWalk:
		if !root.Immutable {
			return "path: a directory walk outside an immutable root: " + p
		}
		if !isFile && !isDir {
			return "path: not a regular file or directory: " + p
		}
	}

	// A hard link from a writable root to a file outside every root would pass
	// each rule above. Immutable roots are exempt: the Nix store hard-links
	// identical files.
	if !root.Immutable && isFile {
		var st syscall.Stat_t
		if err := syscall.Stat(resolved, &st); err != nil || st.Nlink != 1 {
			return "path: a hard-linked file: " + p
		}
	}
	return ""
}

// CommandTouched returns c's operands made absolute against its Base, as
// CheckPaths sees them; a relative operand with no Base is skipped.
func CommandTouched(c Command) []string {
	var out []string
	for _, o := range c.Operands {
		p := o.Path
		if !strings.HasPrefix(p, "/") {
			if c.Base == "" {
				continue
			}
			p = c.Base + "/" + p
		}
		out = append(out, p)
	}
	return out
}

// Touches reports whether some touched path is the grant line or lies under
// it, as spelled or canonicalised. Path checks only match root prefixes, so a
// grant nothing touches can never match: skipping its costly validation
// changes no decision.
func Touches(touched []string, line string) bool {
	c, err := realpath(line)
	if err != nil {
		c = line
	}
	for _, p := range touched {
		for _, r := range []string{line, c} {
			if p == r || strings.HasPrefix(p, r+"/") {
				return true
			}
		}
	}
	return false
}

// RootsInput locates the roots BuildRoots derives. CrewDir is the repo crew
// dir, the one holding artifacts and grants. TmpDir is the worker's private
// temporary dir, "" for none.
type RootsInput struct {
	Home, Work, CrewDir, Branch, TmpDir string
	RORoots                             []string // trusted, immutable
}

// BuildRoots returns the allowed roots, each dropped when it fails its check:
// the worktree, the branch's artifacts dir (created or not), the worker's
// private temporary dir, each grant some touched path lies under (only those
// reach validate, which returns the grant's canonical dir), and the read-only
// roots as immutable.
func BuildRoots(in RootsInput, touched []string, validate func(line string) (string, error)) ([]Root, error) {
	var roots []Root
	add := func(spelled, canon string, immutable bool) {
		if !lexClean(canon) {
			return
		}
		if !lexClean(spelled) {
			spelled = canon
		}
		roots = append(roots, Root{spelled, canon, immutable})
	}

	h, err := realpath(in.Home)
	if err != nil {
		return nil, errors.New("path: HOME does not resolve")
	}

	if fi, err := os.Lstat(in.Work); err == nil && fi.IsDir() {
		if c, err := realpath(in.Work); err == nil && !strings.HasPrefix(h+"/", c+"/") {
			add(in.Work, c, false)
		}
	}

	if c, ok := artifactsCanon(in.CrewDir, in.Branch); ok {
		add(in.CrewDir+"/artifacts/"+in.Branch, c, false)
	}

	if c, ok := tmpCanon(in.TmpDir, h); ok {
		add(in.TmpDir, c, false)
	}

	grants := in.CrewDir + "/grants/" + in.Branch
	if branchDirsOK(in.CrewDir+"/grants", in.Branch, false) {
		if fi, err := os.Lstat(grants); err == nil && fi.Mode().IsRegular() {
			if data, err := os.ReadFile(grants); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if line == "" || !Touches(touched, line) {
						continue
					}
					c, err := validate(line)
					if err != nil {
						continue
					}
					add(line, c, false)
				}
			}
		}
	}

	for _, d := range in.RORoots {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			continue
		}
		if c, err := realpath(d); err == nil {
			add(d, c, true)
		}
	}
	return roots, nil
}

// artifactsCanon is the canonical form of crewDir/artifacts/<branch>, which
// need not exist yet: every component from crewDir/artifacts down that exists
// must be a dir, not a symlink, and the first missing one starts a tail that is
// appended to the deepest existing dir's real path. A write's target resolves
// the same way, so it lands under this root only through real dirs.
func artifactsCanon(crewDir, branch string) (string, bool) {
	existing := crewDir
	var tail []string
	for _, part := range append([]string{"artifacts"}, strings.Split(branch, "/")...) {
		switch part {
		case "":
			continue
		case ".", "..":
			return "", false
		}
		if len(tail) == 0 {
			fi, err := os.Lstat(existing + "/" + part)
			if err == nil && fi.IsDir() {
				existing += "/" + part
				continue
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return "", false
			}
		}
		tail = append(tail, part)
	}
	c, err := realpath(existing)
	if err != nil {
		return "", false
	}
	return filepath.Join(append([]string{c}, tail...)...), true
}

// tmpCanon is the canonical form of the worker's private temporary dir: a
// real dir (not a symlink) the user owns, closed to group and other, that is
// not home and holds no home (home is its canonical form).
func tmpCanon(tmp, home string) (string, bool) {
	if tmp == "" {
		return "", false
	}
	fi, err := os.Lstat(tmp)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return "", false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return "", false
	}
	c, err := realpath(tmp)
	if err != nil || strings.HasPrefix(home+"/", c+"/") {
		return "", false
	}
	return c, true
}

// branchDirsOK reports whether every dir from base down to the branch's
// parent (or its leaf, withLeaf) is a dir, not a symlink.
func branchDirsOK(base, branch string, withLeaf bool) bool {
	// Split as bash `IFS=/ read -ra` does: no fields for "", one trailing
	// delimiter ends a field without adding an empty one.
	var parts []string
	if branch != "" {
		parts = strings.Split(strings.TrimSuffix(branch, "/"), "/")
	}
	if !withLeaf {
		if len(parts) == 0 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	dir := base
	for _, part := range append([]string{""}, parts...) {
		if part != "" {
			dir += "/" + part
		}
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}
