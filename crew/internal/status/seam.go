package status

import (
	"encoding/json"

	"github.com/noamsto/dispatcher/crew/internal/jqrun"
)

// ReviewSeamPosted reports whether the log holds a live review seam for the
// branch of session from: the gate's review fold, run without a task doc. A nil
// log holds none.
func ReviewSeamPosted(lines []string, crew, from, engine string) (bool, error) {
	if lines == nil {
		return false, nil
	}
	docs := make([]any, len(lines))
	for i, l := range lines {
		docs[i] = l
	}
	v, err := jqrun.RunAny(seamProg, docs, 0, seamVars(crew, from, taskDoc{engine: engine}), jqrun.WithJQFromJSON())
	if err != nil {
		return false, err
	}
	return v == json.Number("1"), nil
}
