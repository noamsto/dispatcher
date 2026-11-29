package ghtest

import (
	"os"
	"path/filepath"
	"testing"
)

// Bins puts one /bin/sh script per name (a body, run as `sh`) on a PATH of its
// own, so no gh or forged of the host runs.
func Bins(t testing.TB, scripts map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}
