package engines

import "testing"

func TestIcon(t *testing.T) {
	for label, want := range map[string]string{
		"claude":       "🧠",
		"codex":        "🤖",
		"cursor":       "🧊",
		"cursor-agent": "🧊",
		"agent":        "🧊",
		"grok":         "🧊",
		"agy":          "🛸",
		"pi":           "🥧",
		"":             "",
		"nonesuch":     "",
	} {
		if got := Icon(label); got != want {
			t.Errorf("Icon(%q) = %q, want %q", label, got, want)
		}
	}
}
