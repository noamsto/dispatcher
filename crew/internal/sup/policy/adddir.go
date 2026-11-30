package policy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unicode"
)

// GrantEnv is what dispatch's `_add_dir_ok` reads from its environment: $HOME,
// $XDG_STATE_HOME, $DISPATCH_GRANT_ROOTS and $crew_dir. Environ is the env git
// runs with (minus the repo-location and config overrides) and the source of
// GIT_CONFIG_GLOBAL and XDG_CONFIG_HOME. Git defaults to "git".
type GrantEnv struct {
	Home, StateHome string
	GrantRoots      []string
	CrewDir         string
	Git             string
	Environ         []string
}

var secretDirs = []string{
	".ssh", ".gnupg", ".aws", ".config", ".claude", ".codex", ".kube", ".docker", ".password-store",
	".local/share/keyrings", ".cargo", ".azure", ".terraform.d", ".gradle", ".m2", ".mozilla", ".var",
}

// symlinkHopBudget and realpathLinkBudget bound a symlink walk; the kernel
// itself gives up on a path after 40 follows.
const (
	symlinkHopBudget   = 40
	realpathLinkBudget = 40
)

// shUnder is the shell's [[ "$a/" == "$b/"* ]]: a equals or lies inside b, as
// strings.
func shUnder(a, b string) bool { return strings.HasPrefix(a+"/", b+"/") }

// grantOK is permission-check's grant_ok: a grant line spelled cleanly, a real
// directory and not a symlink, then AddDirOK.
func grantOK(ctx context.Context, line string, e GrantEnv) (string, error) {
	for _, r := range line {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("grant %q holds a control character", line)
		}
	}
	if !lexClean(line) {
		return "", fmt.Errorf("grant %q is not spelled cleanly", line)
	}
	fi, err := os.Lstat(line)
	if err != nil {
		return "", err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return "", fmt.Errorf("grant %q is not a directory", line)
	}
	return AddDirOK(ctx, line, e)
}

// AddDirOK is dispatch's `_add_dir_ok`: dir's canonical form when it may be
// granted to a worker as an extra directory, else an error. Any failure along
// the way refuses.
func AddDirOK(ctx context.Context, dir string, e GrantEnv) (string, error) {
	p, err := grantBase(dir, e)
	if err != nil {
		return "", err
	}
	if err := secretChainsOK(ctx, p, e); err != nil {
		return "", err
	}
	links, err := grantScan(ctx, p)
	if err != nil {
		return "", err
	}
	prot, err := gitProtectedDirs(ctx, p, e)
	if err != nil {
		return "", err
	}
	chains, err := protectedChains(p, prot)
	if err != nil {
		return "", err
	}
	hino, err := protectedHardLinks(chains)
	if err != nil {
		return "", err
	}
	if len(hino) > 0 {
		hl, own, err := hardLinkIn(ctx, p, hino)
		if err != nil {
			return "", err
		}
		if hl != "" {
			return "", fmt.Errorf("%s holds hard link %s to git hooks or config file %s; grant a dir without it", p, hl, own)
		}
	}
	if err := grantLinksOK(ctx, p, links, chains, hino); err != nil {
		return "", err
	}
	return p, nil
}

// grantBase runs the silent checks: shape, roots, $HOME, crew dir, state dir
// and the secrets dirs as spelled and resolved. It returns the canonical path.
func grantBase(dir string, e GrantEnv) (string, error) {
	if !strings.HasPrefix(dir, "/") || strings.Contains(dir, "\n") {
		return "", fmt.Errorf("grant %q is not an absolute single-line path", dir)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("grant %q is not a directory", dir)
	}
	p, err := realpathE(dir)
	if err != nil {
		return "", err
	}
	h, err := realpathE(e.Home)
	if err != nil {
		return "", err
	}
	hs := strings.TrimSuffix(e.Home, "/")
	if p == "/" || shUnder(h, p) || shUnder(hs, p) {
		return "", fmt.Errorf("grant %s is / or $HOME or above it", p)
	}
	if !insideGrantRoot(p, h, hs, e.GrantRoots) {
		return "", fmt.Errorf("grant %s is inside no grant root", p)
	}
	if e.CrewDir != "" {
		c, err := realpathM(e.CrewDir)
		if err != nil || shUnder(p, c) || shUnder(c, p) {
			return "", fmt.Errorf("grant %s overlaps the crew dir", p)
		}
	}
	state := e.StateHome
	if state == "" {
		state = e.Home + "/.local/state"
	}
	if err := disjoint(p, state+"/crew", "the crew state dir"); err != nil {
		return "", err
	}
	for _, s := range secretDirs {
		if err := disjoint(p, h+"/"+s, "secrets dir"); err != nil {
			return "", err
		}
	}
	return p, nil
}

// disjoint refuses p inside or above d, as spelled or resolved.
func disjoint(p, d, what string) error {
	r, err := realpathM(d)
	if err != nil {
		return fmt.Errorf("cannot resolve %s %s: %w", what, d, err)
	}
	for _, c := range []string{d, r} {
		if shUnder(p, c) || shUnder(c, p) {
			return fmt.Errorf("grant %s overlaps %s %s", p, what, c)
		}
	}
	return nil
}

func insideGrantRoot(p, h, hs string, roots []string) bool {
	ok := false
	for _, g := range roots {
		if !strings.HasPrefix(g, "/") {
			continue
		}
		r, err := realpathE(g)
		if err != nil || r == "/" || shUnder(h, r) || shUnder(hs, r) {
			continue
		}
		if shUnder(p, r) {
			ok = true
		}
	}
	return ok
}

// secretChainsOK walks every symlink up to two levels inside each existing
// secrets dir: a grant holding a hop could retarget it, and one inside the
// final target exposes what the link names.
func secretChainsOK(ctx context.Context, p string, e GrantEnv) error {
	h, err := realpathE(e.Home)
	if err != nil {
		return err
	}
	for _, s := range secretDirs {
		d := h + "/" + s
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			continue
		}
		var links []string
		err := find(ctx, d, findOpts{followStart: true, maxDepth: 2}, func(path string, fi fs.FileInfo, _ int) (bool, error) {
			if fi.Mode()&fs.ModeSymlink != 0 {
				links = append(links, path)
			}
			return false, nil
		})
		if err != nil {
			return fmt.Errorf("find failed scanning %s for symlinks: %w", d, err)
		}
		for _, l := range links {
			hops, err := symlinkChainHops(l)
			if err != nil {
				return fmt.Errorf("symlink chain too deep or unreadable resolving %s: %w", l, err)
			}
			for _, hop := range hops {
				if shUnder(hop, p) {
					return fmt.Errorf("grant %s holds hop %s of secrets link %s", p, hop, l)
				}
			}
			if shUnder(p, hops[len(hops)-1]) {
				return fmt.Errorf("grant %s lies inside the target of secrets link %s", p, l)
			}
		}
	}
	return nil
}

// grantScan refuses a grant holding a .git or .claude entry (itself
// included) and returns its symlinks, staying on p's filesystem.
func grantScan(ctx context.Context, p string) ([]string, error) {
	var links []string
	var hit string
	err := find(ctx, p, findOpts{maxDepth: -1, xdev: true}, func(path string, fi fs.FileInfo, _ int) (bool, error) {
		if name := path[strings.LastIndexByte(path, '/')+1:]; name == ".git" || name == ".claude" {
			hit = path
			return true, nil
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			links = append(links, path)
		}
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("find failed scanning %s for embedded repos: %w", p, err)
	}
	if hit != "" {
		return nil, fmt.Errorf("%s contains a .git or .claude entry (%s); grant its narrowest subdir instead", p, hit)
	}
	return links, nil
}

// chains holds every hop and every final target of the protected paths, each
// beside the protected path it came from.
type chains struct {
	hops, hopOwn, res, resOwn []string
}

func protectedChains(p string, prot []string) (chains, error) {
	var c chains
	for _, gd := range prot {
		hops, err := symlinkChainHops(gd)
		if err != nil {
			return c, fmt.Errorf("symlink chain too deep or unreadable resolving %s: %w", gd, err)
		}
		hit := false
		for _, hop := range hops {
			hit = hit || shUnder(hop, p)
			c.hops = append(c.hops, hop)
			c.hopOwn = append(c.hopOwn, gd)
		}
		last := hops[len(hops)-1]
		hit = hit || shUnder(p, last)
		c.res = append(c.res, last)
		c.resOwn = append(c.resOwn, gd)
		if hit {
			return c, fmt.Errorf("%s overlaps git hooks, git dir or config file %s; grant a dir outside it", p, gd)
		}
	}
	return c, nil
}

// protectedHardLinks maps dev:ino to the protected path for every protected
// regular file with other hard links.
func protectedHardLinks(c chains) (map[string]string, error) {
	hino := map[string]string{}
	for i, f := range c.res {
		if fi, err := os.Stat(f); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		fi, err := os.Lstat(f)
		if err != nil {
			return nil, fmt.Errorf("cannot stat the git hooks and config files: %w", err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if uint64(st.Nlink) > 1 {
			hino[inodeKey(st)] = c.resOwn[i]
		}
	}
	return hino, nil
}

func inodeKey(st *syscall.Stat_t) string { return fmt.Sprintf("%d:%d", uint64(st.Dev), uint64(st.Ino)) }

func statDev(path string) (uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return uint64(fi.Sys().(*syscall.Stat_t).Dev), nil
}

// hardLinkIn is `_hard_link_in`: the first regular file under dir, on dir's
// filesystem, sharing an inode with a protected file, and that file. dir is
// not scanned when no protected file is on its device.
func hardLinkIn(ctx context.Context, dir string, hino map[string]string) (hl, own string, err error) {
	d, err := statDev(dir)
	if err != nil {
		return "", "", fmt.Errorf("cannot stat %s: %w", dir, err)
	}
	prefix := fmt.Sprintf("%d:", d)
	hit := false
	for k := range hino {
		hit = hit || strings.HasPrefix(k, prefix)
	}
	if !hit {
		return "", "", nil
	}
	err = find(ctx, dir, findOpts{maxDepth: -1, xdev: true}, func(path string, fi fs.FileInfo, _ int) (bool, error) {
		st := fi.Sys().(*syscall.Stat_t)
		if !fi.Mode().IsRegular() || uint64(st.Nlink) < 2 {
			return false, nil
		}
		if o, ok := hino[inodeKey(st)]; ok {
			hl, own = path, o
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return "", "", fmt.Errorf("find failed scanning %s for hard links: %w", dir, err)
	}
	return hl, own, nil
}

// grantLinksOK resolves every symlink in the grant: git reports protected dirs
// resolved, so a link whose outside target holds a protected hop, lies inside
// a protected target, or reaches a hard link of a protected file is refused.
func grantLinksOK(ctx context.Context, p string, links []string, c chains, hino map[string]string) error {
	var hdirs, hlinks []string
	for _, l := range links {
		res, err := realpathM(l)
		if err != nil {
			return fmt.Errorf("cannot resolve the symlinks in %s: %w", p, err)
		}
		lt := strings.TrimSuffix(res, "/") + "/"
		if strings.HasPrefix(lt, p+"/") {
			continue
		}
		if own := linkOverlap(lt, c); own != "" {
			return fmt.Errorf("%s holds symlink %s to %s, which overlaps git hooks, git dir or config file %s; grant a dir without it", p, l, res, own)
		}
		if len(hino) == 0 {
			continue
		}
		fi, err := os.Stat(res)
		switch {
		case err != nil:
		case fi.IsDir():
			hdirs = append(hdirs, res)
			hlinks = append(hlinks, l)
		case fi.Mode().IsRegular():
			if own, ok := hino[inodeKey(fi.Sys().(*syscall.Stat_t))]; ok {
				return fmt.Errorf("%s holds symlink %s to %s, a hard link to git hooks or config file %s; grant a dir without it", p, l, res, own)
			}
		}
	}
	return outsideHardLinksOK(ctx, p, hdirs, hlinks, hino)
}

func linkOverlap(lt string, c chains) string {
	for i, hop := range c.hops {
		if strings.HasPrefix(strings.TrimSuffix(hop, "/")+"/", lt) {
			return c.hopOwn[i]
		}
	}
	for i, r := range c.res {
		if strings.HasPrefix(lt, strings.TrimSuffix(r, "/")+"/") {
			return c.resOwn[i]
		}
	}
	return ""
}

// outsideHardLinksOK scans each outside dir a grant link names once; a nested
// dir is dropped only when an ancestor's same-filesystem scan reaches it.
func outsideHardLinksOK(ctx context.Context, p string, hdirs, hlinks []string, hino map[string]string) error {
	rep := map[string]string{}
	var order []string
	for i, d := range hdirs {
		if _, ok := rep[d]; !ok {
			rep[d] = hlinks[i]
			order = append(order, d)
		}
	}
	// an unstattable dir keeps an empty device, so it is never deduped away
	// and hardLinkIn still fails closed on it
	dev := map[string]string{}
	for _, d := range order {
		if n, err := statDev(d); err == nil {
			dev[d] = fmt.Sprint(n)
		}
	}
	for _, d := range order {
		if reachedFromAncestor(d, order, dev) {
			continue
		}
		hl, own, err := hardLinkIn(ctx, d, hino)
		if err != nil {
			return err
		}
		if hl != "" {
			return fmt.Errorf("%s holds symlink %s to %s, which holds hard link %s to git hooks or config file %s; grant a dir without it", p, rep[d], d, hl, own)
		}
	}
	return nil
}

func reachedFromAncestor(d string, dirs []string, dev map[string]string) bool {
	for _, anc := range dirs {
		if anc == d || !shUnder(d, anc) || dev[d] == "" || dev[d] != dev[anc] {
			continue
		}
		walk := anc
		reach := true
		for _, comp := range strings.Split(strings.TrimPrefix(d, anc+"/"), "/") {
			walk += "/" + comp
			if n, err := statDev(walk); err != nil || fmt.Sprint(n) != dev[anc] {
				reach = false
				break
			}
		}
		if reach {
			return true
		}
	}
	return false
}

// realpathE is `realpath -e`: the kernel must resolve p as given (so no `..`
// past a non-directory), then symlinks are resolved.
func realpathE(p string) (string, error) {
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	return realpath(p)
}

// realpathM is GNU `realpath -m`: every existing symlink is resolved, missing
// components and `..` are taken lexically. A symlink revisited with the same
// remaining path is a loop and kept as a plain name, as gnulib does; a chain
// that never repeats yet keeps growing fails where gnulib would spin.
func realpathM(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p = wd + "/" + p
	}
	dest, rest := "", p
	seen := map[string]bool{}
	follows := 0
	for {
		rest = strings.TrimLeft(rest, "/")
		if rest == "" {
			break
		}
		comp := rest
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			comp, rest = rest[:i], rest[i:]
		} else {
			rest = ""
		}
		switch comp {
		case ".":
			continue
		case "..":
			dest = dest[:max(strings.LastIndexByte(dest, '/'), 0)]
			continue
		}
		parent := dest
		dest += "/" + comp
		fi, err := os.Lstat(dest)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		key := inodeKey(fi.Sys().(*syscall.Stat_t)) + ":" + rest
		if seen[key] {
			continue
		}
		seen[key] = true
		target, err := os.Readlink(dest)
		if err != nil {
			continue
		}
		if follows++; follows > realpathLinkBudget {
			return "", fmt.Errorf("realpath %s: too many symlinks", p)
		}
		dest = parent
		if strings.HasPrefix(target, "/") {
			dest = ""
		}
		rest = target + rest
	}
	if dest == "" {
		return "/", nil
	}
	return dest, nil
}

// symlinkChainHops is `_symlink_chain_hops`: every symlink's own location met
// walking path a component at a time (a `..` in a target backs out of what is
// actually resolved so far), every dir a `..` backs out of, and the resolved
// path last. A component that cannot be lstat'ed reads as not a symlink.
func symlinkChainHops(path string) ([]string, error) {
	var out []string
	resolved := ""
	budget := symlinkHopBudget
	queue := splitPath(strings.TrimPrefix(path, "/"))
	for len(queue) > 0 {
		comp := queue[0]
		queue = queue[1:]
		switch comp {
		case "", ".":
			continue
		case "..":
			if resolved != "" {
				out = append(out, resolved)
			}
			resolved = resolved[:max(strings.LastIndexByte(resolved, '/'), 0)]
			continue
		}
		next := resolved + "/" + comp
		fi, err := os.Lstat(next)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if budget--; budget <= 0 {
			return nil, errors.New("symlink hop budget exhausted")
		}
		out = append(out, next)
		target, err := os.Readlink(next)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(target, "/") {
			target = resolved + "/" + target
		}
		resolved = ""
		queue = append(splitPath(strings.TrimPrefix(target, "/")), queue...)
	}
	return append(out, resolved), nil
}

// splitPath is bash's `IFS=/ read -a`: empty fields kept, one trailing empty
// field dropped.
func splitPath(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "/"), "/")
}

// findOpts mirrors the find flags in use: followStart is -H, maxDepth < 0 is
// unlimited, xdev stops descent into dirs on another filesystem than start.
type findOpts struct {
	followStart bool
	minDepth    int
	maxDepth    int
	xdev        bool
}

// find visits start and everything below it like find(1) without -L,
// stopping when visit says so. Any read error, or ctx ending, fails the walk.
func find(ctx context.Context, start string, o findOpts, visit func(path string, fi fs.FileInfo, depth int) (stop bool, err error)) error {
	var fi fs.FileInfo
	var err error
	if o.followStart {
		fi, err = os.Stat(start)
	}
	if !o.followStart || err != nil {
		fi, err = os.Lstat(start)
	}
	if err != nil {
		return err
	}
	rootDev := fi.Sys().(*syscall.Stat_t).Dev
	var walk func(path string, fi fs.FileInfo, depth int) (bool, error)
	walk = func(path string, fi fs.FileInfo, depth int) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if depth >= o.minDepth {
			if stop, err := visit(path, fi, depth); stop || err != nil {
				return stop, err
			}
		}
		if !fi.IsDir() || (o.maxDepth >= 0 && depth >= o.maxDepth) || (o.xdev && fi.Sys().(*syscall.Stat_t).Dev != rootDev) {
			return false, nil
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return false, err
		}
		for _, ent := range entries {
			child := strings.TrimSuffix(path, "/") + "/" + ent.Name()
			cfi, err := os.Lstat(child)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return false, err
			}
			if stop, err := walk(child, cfi, depth+1); stop || err != nil {
				return stop, err
			}
		}
		return false, nil
	}
	_, err = walk(start, fi, 0)
	return err
}

// gitScrub lists the env that would point git at another repo or inject
// config; git must answer from the human's own config.
var gitScrub = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true,
	"GIT_CONFIG": true, "GIT_CONFIG_PARAMETERS": true, "GIT_CONFIG_COUNT": true,
}

func (e GrantEnv) gitEnv(extra []string) []string {
	env := []string{}
	for _, kv := range e.Environ {
		k, _, _ := strings.Cut(kv, "=")
		if gitScrub[k] || strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

func (e GrantEnv) getenv(key string) string {
	v := ""
	for _, kv := range e.Environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == key {
			v = val
		}
	}
	return v
}

// git runs git; unsetOK treats exit 1 (a `config --get*` with nothing set) as
// empty output.
func (e GrantEnv) git(ctx context.Context, extra []string, unsetOK bool, args ...string) ([]byte, error) {
	bin := e.Git
	if bin == "" {
		bin = "git"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = e.gitEnv(extra)
	out, err := cmd.Output()
	var ee *exec.ExitError
	if unsetOK && errors.As(err, &ee) && ee.ExitCode() == 1 {
		return out, nil
	}
	return out, err
}

// nulRecords splits NUL-terminated records, dropping an unterminated tail as
// the shell's NUL-delimited read loop does.
func nulRecords(b []byte) []string {
	parts := strings.Split(string(b), "\x00")
	return parts[:len(parts)-1]
}

func joinRel(base, s string) string {
	if strings.HasPrefix(s, "/") {
		return s
	}
	return base + "/" + s
}

func dirOf(f string) string {
	if i := strings.LastIndexByte(f, '/'); i >= 0 {
		return f[:i]
	}
	return f
}

// gitConfigTarget is `_git_config_target`: the include target v names, a `~`
// or `%(prefix)` value expanded by git itself, any other relative value
// joined to f's dir.
func gitConfigTarget(ctx context.Context, e GrantEnv, f, v string) (string, error) {
	if strings.HasPrefix(v, "~") || strings.HasPrefix(v, "%(prefix)") {
		out, err := e.git(ctx, []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=probe.v", "GIT_CONFIG_VALUE_0=" + v}, false,
			"-C", "/", "config", "--type=path", "--get", "probe.v")
		if err != nil {
			return "", err
		}
		v = strings.TrimSuffix(string(out), "\n")
	}
	return joinRel(dirOf(f), v), nil
}

// gitConfigFiles is `_git_config_files`: every config file git reads for a, as
// git spells its origin, then every include target, existing or not. A
// `:(optional)` include counts both literally and stripped.
func gitConfigFiles(ctx context.Context, e GrantEnv, a string) ([]string, error) {
	out, err := e.git(ctx, nil, false, "-C", a, "config", "--show-origin", "-z", "--list")
	if err != nil {
		return nil, fmt.Errorf("git cannot list the config files of %s: %w", a, err)
	}
	var files []string
	recs := nulRecords(out)
	last := ""
	for i := 0; i+1 < len(recs); i += 2 {
		f := recs[i]
		if !strings.HasPrefix(f, "file:") || f == last {
			continue
		}
		last = f
		files = append(files, joinRel(a, strings.TrimPrefix(f, "file:")))
	}
	out, err = e.git(ctx, nil, true, "-C", a, "config", "--show-origin", "-z", "--get-regexp", `^include(if\..*)?\.path$`)
	if err != nil {
		return nil, fmt.Errorf("git cannot list the config includes of %s: %w", a, err)
	}
	recs = nulRecords(out)
	for i := 0; i+1 < len(recs); i += 2 {
		f := recs[i]
		if !strings.HasPrefix(f, "file:") {
			continue
		}
		f = joinRel(a, strings.TrimPrefix(f, "file:"))
		v := recs[i+1]
		if _, after, ok := strings.Cut(v, "\n"); ok {
			v = after
		}
		for {
			t, err := gitConfigTarget(ctx, e, f, v)
			if err != nil {
				return nil, fmt.Errorf("git cannot list the config includes of %s: %w", a, err)
			}
			files = append(files, t)
			if !strings.HasPrefix(v, ":(optional)") {
				break
			}
			v = strings.TrimPrefix(v, ":(optional)")
		}
	}
	return files, nil
}

// hookEntries is `_hook_entries`: every entry directly in dir that is a
// symlink or a hard-linked regular file, since git runs hooks through them.
func hookEntries(ctx context.Context, dir string) ([]string, error) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, nil
	}
	var out []string
	err := find(ctx, dir, findOpts{followStart: true, minDepth: 1, maxDepth: 1}, func(path string, fi fs.FileInfo, _ int) (bool, error) {
		if fi.Mode()&fs.ModeSymlink != 0 || (fi.Mode().IsRegular() && uint64(fi.Sys().(*syscall.Stat_t).Nlink) > 1) {
			out = append(out, path)
		}
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("find failed scanning hooks dir %s: %w", dir, err)
	}
	return out, nil
}

// hooksPathDirs is `_hooks_path_dirs`: every dir a raw core.hooksPath value may
// name, literal and with each leading `:(optional)` stripped, each followed by
// its hookEntries. With no worktree a relative form is skipped.
func hooksPathDirs(ctx context.Context, e GrantEnv, wt, v string) ([]string, error) {
	var out []string
	for {
		if wt != "" || strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~") || strings.HasPrefix(v, "%(prefix)") {
			d, err := gitConfigTarget(ctx, e, wt+"/.", v)
			if err != nil {
				return nil, err
			}
			entries, err := hookEntries(ctx, d)
			if err != nil {
				return nil, err
			}
			out = append(append(out, d), entries...)
		}
		if !strings.HasPrefix(v, ":(optional)") {
			return out, nil
		}
		v = strings.TrimPrefix(v, ":(optional)")
	}
}

// readGitfile reads up to the first NUL with trailing CR/LF dropped.
func readGitfile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

func isRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// gitProtectedDirs is `_git_protected_dirs`: for every repo whose worktree
// contains p, its hooks/git/common dirs and .git entry, the gitfile's gitdir:
// and commondir as spelled, config files and include targets and
// core.hooksPath dirs; then the global core.hooksPath dirs, the global and
// system config files, and the global config candidates.
func gitProtectedDirs(ctx context.Context, p string, e GrantEnv) ([]string, error) {
	var out []string
	a := p
	for {
		if _, err := os.Lstat(a + "/.git"); err == nil {
			repo, err := repoProtected(ctx, e, a)
			if err != nil {
				return nil, err
			}
			out = append(out, repo...)
		}
		if a == "/" {
			break
		}
		a = a[:strings.LastIndexByte(a, '/')]
		if a == "" {
			a = "/"
		}
	}
	vals, err := e.git(ctx, nil, true, "-C", "/", "config", "-z", "--get-all", "core.hooksPath")
	if err != nil {
		return nil, fmt.Errorf("git cannot read the global core.hooksPath: %w", err)
	}
	for _, v := range nulRecords(vals) {
		dirs, err := hooksPathDirs(ctx, e, "", v)
		if err != nil {
			return nil, fmt.Errorf("git cannot read the global core.hooksPath: %w", err)
		}
		out = append(out, dirs...)
	}
	files, err := gitConfigFiles(ctx, e, "/")
	if err != nil {
		return nil, err
	}
	out = append(out, files...)
	if g := e.getenv("GIT_CONFIG_GLOBAL"); g != "" {
		if strings.HasPrefix(g, "/") {
			out = append(out, g)
		}
		return out, nil
	}
	xdg := e.getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = e.Home + "/.config"
	}
	for _, c := range []string{e.Home + "/.gitconfig", xdg + "/git/config"} {
		if strings.HasPrefix(c, "/") {
			out = append(out, c)
		}
	}
	return out, nil
}

func repoProtected(ctx context.Context, e GrantEnv, a string) ([]string, error) {
	raw, err := e.git(ctx, nil, false, "-C", a, "rev-parse", "--git-path", "hooks", "--git-dir", "--git-common-dir")
	if err != nil {
		return nil, fmt.Errorf("git cannot resolve the hooks and git dirs of %s: %w", a, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 3 {
		return nil, fmt.Errorf("cannot parse the hooks and git dirs of %s", a)
	}
	// relative to a and spelled as configured: an absolute format would
	// resolve the symlinks the caller must walk hop by hop
	var out []string
	for _, l := range lines {
		out = append(out, joinRel(a, l))
	}
	entries, err := hookEntries(ctx, joinRel(a, lines[0]))
	if err != nil {
		return nil, err
	}
	out = append(append(out, entries...), a+"/.git")
	gd := a + "/.git"
	if isRegular(gd) {
		s, err := readGitfile(gd)
		if err != nil {
			return nil, err
		}
		gd = joinRel(a, strings.TrimPrefix(s, "gitdir: "))
		out = append(out, gd)
	}
	if isRegular(gd + "/commondir") {
		s, err := readGitfile(gd + "/commondir")
		if err != nil {
			return nil, err
		}
		out = append(out, joinRel(gd, s))
	}
	files, err := gitConfigFiles(ctx, e, a)
	if err != nil {
		return nil, err
	}
	out = append(out, files...)
	vals, err := e.git(ctx, nil, true, "-C", a, "config", "-z", "--get-all", "core.hooksPath")
	if err != nil {
		return nil, fmt.Errorf("git cannot read core.hooksPath of %s: %w", a, err)
	}
	for _, v := range nulRecords(vals) {
		dirs, err := hooksPathDirs(ctx, e, a, v)
		if err != nil {
			return nil, fmt.Errorf("cannot resolve core.hooksPath of %s: %w", a, err)
		}
		out = append(out, dirs...)
	}
	return out, nil
}
