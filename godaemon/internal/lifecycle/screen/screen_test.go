package screen

import "testing"

func TestCodexIdlePrompt(t *testing.T) {
	if !IsCodexIdlePrompt("› Ask Codex to do anything") {
		t.Error("idle placeholder not recognised")
	}
	if IsCodexIdlePrompt("› 幫我修這個 bug") {
		t.Error("user draft counted as idle placeholder")
	}
}

func TestCodexStatusRowsAreNoise(t *testing.T) {
	for _, s := range []string{
		"gpt-5.6-sol high · ~/p · Context 3% used · 5h 82% left · weekly 97% left",
		"· 5h 82% left · weekly 97% left",
		"gpt-5.5-codex · ~/project",
		"? for shortcuts",
		"← for agents · ? for shortcuts",
		"⚠ 2 warnings · f2 to view",
	} {
		if !IsNoise(s) {
			t.Errorf("IsNoise(%q) = false", s)
		}
	}
	for _, s := range []string{"還剩 · 3 tasks left", "Time left · about 5 minutes"} {
		if IsNoise(s) {
			t.Errorf("IsNoise(%q) = true", s)
		}
	}
}
