package repomap

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Request is `crew repo-map`'s argv.
type Request struct {
	Root     string // default: the current directory
	Budget   *int   // default: DefaultBudget
	Seeds    []string
	Spec     string // a task spec file whose named repo files become seeds
	CacheDir string
	Out      string // default: stdout
}

// Run writes the map to Out (or stdout) and a one-line account of the
// generation to stderr: files, tokens, seeds, time and whether the cache hit.
// It returns the process exit code.
func Run(req Request, cwd string, stdout, stderr io.Writer) int {
	opts := Options{Root: req.Root, Seeds: req.Seeds, CacheDir: req.CacheDir}
	if opts.Root == "" {
		opts.Root = cwd
	}
	if req.Budget != nil {
		opts.Budget = *req.Budget
	}
	if req.Spec != "" {
		b, err := os.ReadFile(req.Spec)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "crew: repo-map: %v\n", err)
			return 1
		}
		opts.Spec = string(b)
	}

	start := time.Now()
	res, err := Generate(opts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "crew: repo-map: %v\n", err)
		return 1
	}
	if req.Out == "" {
		_, _ = io.WriteString(stdout, res.Text)
	} else if err := writeAtomic(req.Out, res.Text); err != nil {
		_, _ = fmt.Fprintf(stderr, "crew: repo-map: %v\n", err)
		return 1
	}
	src := "generated"
	if res.Cached {
		src = "cached"
	}
	_, _ = fmt.Fprintf(stderr, "crew: repo-map: %d files, ~%d tokens, %d seeds, %s in %dms\n",
		res.Files, tokens(res.Text), res.Seeds, src, time.Since(start).Milliseconds())
	return 0
}

func writeAtomic(dest, text string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".repomap.*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}
