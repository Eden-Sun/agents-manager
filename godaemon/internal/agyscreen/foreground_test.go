package agyscreen

import (
	"strings"
	"testing"
)

func TestForegroundBusyNeedsAComposerUnderARuleAndALiveIndicator(t *testing.T) {
	rule := strings.Repeat("─", 30)
	cases := map[string]bool{
		rule + "\n>\n" + rule + "\n  esc to cancel": true,
		rule + "\n> \n" + rule + "\n  ready":        false,
		">\n  esc to cancel":                        false,
		rule + "\n  esc to cancel":                  false,
		rule + "\n> 1. Yes\n  esc to cancel":        false,
		rule + "\n│ > │\n  esc to cancel":           true,
	}
	for screen, want := range cases {
		if got := ForegroundBusy(screen); got != want {
			t.Fatalf("%q: got %v want %v", screen, got, want)
		}
	}
}
