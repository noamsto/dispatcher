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

// DisplayName is the name crew-dash shows for an engine label: the cursor
// engine ships as Grok Build. Ids stay "cursor" everywhere but display.
func DisplayName(label string) string {
	if label == "cursor" {
		return "Grok Build"
	}
	return label
}
