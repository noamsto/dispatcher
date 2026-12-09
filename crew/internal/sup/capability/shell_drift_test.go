package capability

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/drift"
)

var shellPath = filepath.Join("..", "..", "..", "..", "adapters", "core", "launcher-common.sh")

// TestShellMirrorMatchesRegistry keeps the bash mirror in launcher-common.sh
// (engine list and the two session-id shapes) equal to this registry. Bash
// stays lowercase-only for pre-minted ids, as _uuid_re always was.
func TestShellMirrorMatchesRegistry(t *testing.T) {
	raw, err := os.ReadFile(shellPath)
	if err != nil {
		drift.Missing(t, shellPath, err)
	}
	src := string(raw)
	grab := func(re string) string {
		m := regexp.MustCompile(`(?m)` + re).FindStringSubmatch(src)
		if m == nil {
			t.Fatalf("%s: no line matching %s", shellPath, re)
		}
		return m[1]
	}

	var want []string
	for _, name := range Startable() {
		e, _ := Lookup(name)
		source := "pre_minted"
		if e.SessionIDSource == ServerMinted {
			source = "server_minted"
		}
		want = append(want, name+":"+source)
	}
	if got := strings.Fields(grab(`^_sup_engines=\((.*)\)$`)); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("_sup_engines = %v, want %v", got, want)
	}
	if got := grab(`^_sup_server_minted_re='(.*)'$`); got != ServerMintedPattern {
		t.Errorf("_sup_server_minted_re = %q, want %q", got, ServerMintedPattern)
	}
	wantPre := strings.ReplaceAll(PreMintedPattern, "A-F", "")
	if got := grab(`^_sup_pre_minted_re='(.*)'$`); got != wantPre {
		t.Errorf("_sup_pre_minted_re = %q, want %q", got, wantPre)
	}
}
