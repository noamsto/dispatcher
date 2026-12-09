package sup

import (
	"slices"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
)

func TestEveryRegisteredEngineIsBound(t *testing.T) {
	bound := make([]string, 0, len(bindings))
	for name := range bindings {
		bound = append(bound, name)
	}
	slices.Sort(bound)
	if names := capability.Names(); !slices.Equal(bound, names) {
		t.Fatalf("bound engines %v, registry %v", bound, names)
	}
}
