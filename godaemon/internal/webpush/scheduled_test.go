package webpush

import (
	"context"
	"testing"
)

func TestAScheduledWakeupPushesDoneLikeAUserBubbleDid(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	h.addTurn(t, "b-primary", "conv-primary", "run-primary", "woken", "build is green", "user", nil)
	h.exec(t, `UPDATE messages SET role='system', content='{"type":"scheduled","text":"check the build"}' WHERE id='u-woken'`)
	h.s.HandleEvent(ctx, NewMainNotifier(h.clock), turnEv("b-primary", "woken", "completed"))
	if got := h.lastPayload(t); got["body"] != "build is green" {
		t.Fatalf("got %+v", got)
	}
}
