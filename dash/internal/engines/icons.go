package engines

// icons mirrors tmux-og's process-icons.nix harness icons.
var icons = map[string]string{
	"claude":       "🧠",
	"codex":        "🤖",
	"cursor":       "🧊",
	"cursor-agent": "🧊",
	"agent":        "🧊",
	"grok":         "🧊",
	"agy":          "🛸",
	"pi":           "🥧",
}

// Icon is the harness emoji (two cells wide) for an engine label, or "" for
// an unknown engine.
func Icon(label string) string { return icons[label] }

// DisplayName is the name crew-dash shows for an engine label. The grok
// engine and its cursor alias both display as grok.
func DisplayName(label string) string {
	return Canonical(label)
}
