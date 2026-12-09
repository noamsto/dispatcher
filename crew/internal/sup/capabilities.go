package sup

import (
	"github.com/noamsto/dispatcher/crew/internal/sup/agy"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/claude"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/grok"
	"github.com/noamsto/dispatcher/crew/internal/sup/pi"
)

// factories start an engine child and build its argv. They live here, not in
// the capability package, so policy never imports the engine adapters.
type factories struct {
	New  func(event.Options) (event.Engine, error)
	Args func(event.Options) ([]string, error)
}

var bindings = map[string]factories{
	"claude": {New: claude.New, Args: claude.Args},
	"pi":     {New: pi.New, Args: pi.Args},
	"grok":   {New: grok.New, Args: grok.Args},
	"agy":    {New: agy.New, Args: agy.Args},
}

// engineFor is name's registry entry and factories; false when either is missing.
func engineFor(name string) (capability.Engine, factories, bool) {
	caps, ok := capability.Lookup(name)
	f, bound := bindings[name]
	if !ok || !bound {
		return capability.Engine{}, factories{}, false
	}
	return caps, f, true
}
