package main

import (
	"context"
	"testing"

)

func TestLiveRemoteRolloutReadIsPortedNotUnavailable(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	wrapped, ok := c.rt.Transcripts.(codexCacheTranscripts)
	if !ok {
		t.Fatalf("rt.Transcripts is %T, want codexCacheTranscripts", c.rt.Transcripts)
	}
	rollout, found, err := wrapped.TranscriptAccess.RemoteCodexRolloutRead(context.Background(), "no-such-run", "no-such-bot", "sess-1", nil, 1024)
	if err != nil {
		t.Fatalf("inner remote rollout read returned %v; the port is not wired", err)
	}
	if found || rollout != nil {
		t.Fatalf("unknown run must read nothing, got found=%v rollout=%v", found, rollout)
	}
}
