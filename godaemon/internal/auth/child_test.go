package auth

import "testing"

func TestAChildCannotStageSlidesForItsParent(t *testing.T) {
	if childMethodAllowed("PUT", "/api/bots/parent/meeting/slides", "parent") {
		t.Fatal("a child token reaches the staged slide route")
	}
}
