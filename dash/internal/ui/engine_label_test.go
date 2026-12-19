package ui

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestEngineLabel(t *testing.T) {
	if got, want := engineLabel("claude"), "🧠 claude"; got != want {
		t.Errorf("engineLabel(claude) = %q, want %q", got, want)
	}
	if got, want := ansi.StringWidth(engineLabel("pi")), len("pi")+3; got != want {
		t.Errorf("width = %d, want %d", got, want)
	}
	if got, want := engineLabel("grok"), "🧊 grok"; got != want {
		t.Errorf("engineLabel(grok) = %q, want %q", got, want)
	}
	if got, want := engineLabel("cursor"), "🧊 grok"; got != want {
		t.Errorf("engineLabel(cursor) = %q, want %q", got, want)
	}
	if got := engineLabel("nonesuch"); got != "nonesuch" {
		t.Errorf("unknown engine = %q, want bare name", got)
	}
	if got := engineLabel("a\tb"); got != "a b" {
		t.Errorf("control chars not cleaned: %q", got)
	}
}
