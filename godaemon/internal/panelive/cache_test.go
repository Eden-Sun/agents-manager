package panelive

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestOnlyAReadOnlyVerdictIsReusedAndOnlyWithinTheTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New(func() time.Time { return now })
	c.Record("local", "p", Typeable)
	if c.FreshReadOnly("local", "p") {
		t.Fatal("typeable is never cached")
	}
	c.Record("local", "p", ReadOnly)
	if !c.FreshReadOnly("local", "p") || c.FreshReadOnly("local", "q") || c.FreshReadOnly("mac2", "p") {
		t.Fatal("read-only is cached per host and pane")
	}
	now = now.Add(TTL - time.Millisecond)
	if !c.FreshReadOnly("local", "p") {
		t.Fatal("still fresh just before the TTL")
	}
	now = now.Add(time.Millisecond)
	if c.FreshReadOnly("local", "p") {
		t.Fatal("stale at the TTL")
	}
	c.Record("local", "p", ReadOnly)
	c.Record("local", "p", Agent)
	if c.FreshReadOnly("local", "p") {
		t.Fatal("a newer non-read-only verdict drops the entry")
	}
	c.Record("local", "p", ReadOnly)
	c.Forget("local", "p")
	if c.FreshReadOnly("local", "p") {
		t.Fatal("forget drops the entry")
	}
	c.Record("local", "p", ReadOnly)
	c.Clear()
	if c.FreshReadOnly("local", "p") {
		t.Fatal("clear drops everything")
	}
}

func TestTheTTLMatchesTheRustShell(t *testing.T) {
	b, err := os.ReadFile("../../../daemon/src/shell.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "const LIVE_TTL: std::time::Duration = std::time::Duration::from_secs(3);") || TTL != 3*time.Second {
		t.Fatal("LIVE_TTL drifted")
	}
}
