package main

import (
	"strings"
	"testing"
)

func TestBaseCLIRejectsBothFlags(t *testing.T) {
	e, _ := decideRepo(t)
	code, _, stderr := crewRun(t, e, "base", "--ref", "--sha")
	if code != 1 || !strings.Contains(stderr, "usage: crew base") {
		t.Fatalf("code = %d, stderr = %q", code, stderr)
	}
}
