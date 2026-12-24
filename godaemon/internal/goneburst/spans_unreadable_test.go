package goneburst

import (
	"context"
	"slices"
	"testing"
)

func TestAWaveSeenWhileTheWindowsWereUnreadableIsAlertedOnceTheyReadAgain(t *testing.T) {
	f := newFx(t)
	readable := f.b.D.Spans
	f.b.D.Spans = func(context.Context, string) ([]Span, bool) { return nil, false }
	for _, r := range f.top("a", "b", "c") {
		f.exit(r, "pane exited", false, 0)
	}
	if len(f.pushed) != 0 {
		t.Fatalf("no alert while the windows are unreadable: %v", f.pushed)
	}
	f.b.D.Spans = readable
	f.exit(f.top("d")[0], "pane exited", false, 0)
	if len(f.pushed) != 1 || !slices.Equal(names(f.pushed[0]), []string{"a", "b", "c", "d"}) {
		t.Fatalf("the kept wave is alerted with the next exit: %v", f.pushed)
	}
}
