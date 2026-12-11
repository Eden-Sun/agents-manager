package quota

import "testing"

func TestForcedTargetFallsBackToBareWhenAccountIsLoginOnly(t *testing.T) {
	co1 := "cc1"
	ts := []ClaudeTarget{{Key: "claude", Names: []string{"cc0"}}, {Key: "claude:cc1", Names: []string{"cc1"}, LoginOnly: true}}
	got, ok := ForcedTarget(ts, &co1)
	if !ok || got.Key != "claude" {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
	missing := "zz"
	if _, ok := ForcedTarget(ts, &missing); ok {
		t.Fatal("unknown account must not match")
	}
}
