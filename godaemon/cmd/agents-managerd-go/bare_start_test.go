package main

import (
	"io"
	"testing"
)

func TestBareStartInsideABotPaneExitsTwoWithoutStarting(t *testing.T) {
	started := 0
	start := func() int { started++; return 0 }
	if code := bareStart("b", io.Discard, start); code != 2 || started != 0 {
		t.Fatalf("inside a bot pane: code=%d started=%d", code, started)
	}
	if code := bareStart("", io.Discard, start); code != 0 || started != 1 {
		t.Fatalf("double-click: code=%d started=%d", code, started)
	}
}
