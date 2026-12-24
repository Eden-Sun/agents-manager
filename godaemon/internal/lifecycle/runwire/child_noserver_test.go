package runwire

import (
	"slices"
	"testing"
)

func TestAnAgyChildRestartKeepsItsOwnServerExactlyOnce(t *testing.T) {
	count := func(args []string) int {
		n := 0
		for _, a := range args {
			if a == "--no-server" {
				n++
			}
		}
		return n
	}
	for name, in := range map[string][]string{
		"plain":           {"--model", "gemini"},
		"already in args": {"--no-server", "--model", "gemini"},
		"none":            nil,
	} {
		if got := ownServerArgs("agy", slices.Clone(in)); count(got) != 1 {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := ownServerArgs("codex", []string{"-m", "x"}); count(got) != 0 {
		t.Errorf("codex: %v", got)
	}
}
