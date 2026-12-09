package mgr

import (
	"testing"
	"time"
)

func TestDisconnectedSinceKeepsTheFirstDropAndClearsOnConnect(t *testing.T) {
	r := &run{}
	r.markDown()
	first := r.status().DisconnectedSince
	if first == "" {
		t.Fatal("never connected counts as down")
	}
	time.Sleep(1100 * time.Millisecond)
	r.markDown()
	if got := r.status().DisconnectedSince; got != first {
		t.Fatalf("a retry must not push the drop time forward: %q -> %q", first, got)
	}
	r.markUp()
	if got := r.status(); !got.Connected || got.DisconnectedSince != "" {
		t.Fatalf("connected must clear the drop time: %+v", got)
	}
	r.markDown()
	if got := r.status().DisconnectedSince; got == "" || got < first {
		t.Fatalf("a new drop starts a new time: %q vs %q", got, first)
	}
}
