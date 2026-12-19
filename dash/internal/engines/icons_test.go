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

func TestDisplayName(t *testing.T) {
	for in, want := range map[string]string{"cursor": "grok", "grok": "grok", "pi": "pi", "claude": "claude", "": ""} {
		if got := DisplayName(in); got != want {
			t.Errorf("DisplayName(%q) = %q, want %q", in, got, want)
		}
	}
}
