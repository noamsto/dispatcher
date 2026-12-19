package engines

// Canonical maps a dispatcher engine label to its current id. "cursor" is the
// deprecated alias of "grok"; every other label is unchanged.
func Canonical(label string) string {
	if label == "cursor" {
		return "grok"
	}
	return label
}
