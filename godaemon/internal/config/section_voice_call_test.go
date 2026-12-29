package config

import (
	"strings"
	"testing"
)

func TestTheGreetingIsOnUnlessSwitchedOff(t *testing.T) {
	on, err := Parse(nil)
	if err != nil || !on.VoiceCall.Greet {
		t.Fatal(on.VoiceCall, err)
	}
	off, err := Parse([]byte("[voice_call]\ngreet = false\n"))
	if err != nil || off.VoiceCall.Greet {
		t.Fatal(off.VoiceCall, err)
	}
	text, err := ownedText(off, nil)
	if err != nil || !strings.Contains(text, "greet = false") {
		t.Fatal(text, err)
	}
}
