package ui

import "github.com/noamsto/dispatcher/dash/internal/engines"

// engineLabel is an engine name led by its harness icon; an engine with no
// icon renders as the bare cleaned name. Pass the bare engine key.
func engineLabel(name string) string {
	if icon := engines.Icon(name); icon != "" {
		return icon + " " + cleanText(engines.DisplayName(name))
	}
	return cleanText(engines.DisplayName(name))
}
