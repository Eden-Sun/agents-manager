package voicecall

import (
	"os"
	"testing"
)

func TestAQuestionAboveTheCallLineKeepsTheCallReadable(t *testing.T) {
	for name, want := range map[string]string{"bash": StateSpeaking, "edit": StateListening} {
		raw, err := os.ReadFile("../lifecycle/delivery/testdata/claude-2.1.358-call-" + name + "-question.txt")
		if err != nil {
			t.Fatal(err)
		}
		if got := readCall(string(raw)); !got.shown || got.state != want {
			t.Fatalf("%s: %+v, want a live call that is %s", name, got, want)
		}
	}
}
