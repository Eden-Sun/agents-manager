package delivery

import (
	"os"
	"testing"
)

func TestAQuestionAboveTheCallLineIsAnOpenMenu(t *testing.T) {
	for _, name := range []string{"bash", "edit"} {
		raw, err := os.ReadFile("testdata/claude-2.1.358-call-" + name + "-question.txt")
		if err != nil {
			t.Fatal(err)
		}
		if !ClaudeOpenChoiceMenu(string(raw)) {
			t.Fatalf("%s: a call waiting for this answer would end after ten seconds", name)
		}
	}
}
