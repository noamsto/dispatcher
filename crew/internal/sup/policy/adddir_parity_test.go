package policy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/drift"
)

const grantCheckLib = "../../../../adapters/core/grant-check.sh"

// TestAddDirOKParity runs dispatch's own _add_dir_ok over every fixture and
// requires AddDirOK to agree on accept/refuse and the canonical path.
func TestAddDirOKParity(t *testing.T) {
	lib, err := filepath.Abs(grantCheckLib)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lib); err != nil {
		drift.Missing(t, lib, err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		drift.Missing(t, "bash", err)
	}
	for _, f := range grantFixtures(t) {
		shOut, shErr := shellAddDirOK(bash, lib, f)
		got, goErr := AddDirOK(context.Background(), f.dir, f.env)
		t.Logf("%s: Go refusal: %v", f.name, goErr)
		if (shErr == nil) != (goErr == nil) {
			t.Errorf("%s: shell ok=%v (%v), Go ok=%v (%v)", f.name, shErr == nil, shErr, goErr == nil, goErr)
			continue
		}
		if shErr == nil && shOut != got+"\n" {
			t.Errorf("%s: shell printed %q, Go returned %q", f.name, shOut, got)
		}
		if f.ok != (goErr == nil) {
			t.Errorf("%s: both answered ok=%v, fixture expects %v", f.name, goErr == nil, f.ok)
		}
	}
}

func shellAddDirOK(bash, lib string, f grantFixture) (string, error) {
	cmd := exec.Command(bash, "-c", `. "$1"; crew_dir="$2" _add_dir_ok "$3"`, "_", lib, f.env.CrewDir, f.dir)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + f.env.Home,
		"XDG_STATE_HOME=" + f.env.StateHome,
		"DISPATCH_GRANT_ROOTS=" + strings.Join(f.env.GrantRoots, ":"),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	}
	for _, kv := range f.env.Environ {
		if strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		err = fmt.Errorf("%w: %s", err, ee.Stderr)
	}
	return string(out), err
}
