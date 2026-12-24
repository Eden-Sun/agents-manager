package extaccess

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"testing"
)

type logCapture struct {
	slog.Handler
	mu   *sync.Mutex
	seen *[]string
}

func (c logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c logCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	*c.seen = append(*c.seen, r.Level.String()+" "+r.Message)
	return nil
}

func captureLogs(t *testing.T) func(want string) int {
	t.Helper()
	prev := slog.Default()
	var mu sync.Mutex
	var seen []string
	slog.SetDefault(slog.New(logCapture{slog.DiscardHandler, &mu, &seen}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func(want string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, line := range seen {
			if line == want {
				n++
			}
		}
		return n
	}
}

func TestARepeatedBindFailureWarnsOnceUntilItChangesOrClears(t *testing.T) {
	count := captureLogs(t)
	const warning, dropped = "WARN external listener unavailable", "INFO external listener no longer wanted"
	var fail error
	a := New(Deps{Port: 7800, Listen: func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		if fail != nil {
			return nil, fail
		}
		return net.Listen("tcp", "127.0.0.1:0")
	}}, true)
	ips := []netip.Addr{netip.MustParseAddr("192.0.2.1")}
	pass := func(ips []netip.Addr, strict bool) error {
		t.Helper()
		sockets, err := a.bindExternal(context.Background(), ips, strict)
		closeSockets(sockets)
		return err
	}
	fail = errors.New("address already in use")
	for range 3 {
		if err := pass(ips, false); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(warning); n != 1 {
		t.Fatalf("three passes with the same failure warned %d times", n)
	}
	fail = nil
	_ = pass(ips, false)
	fail = errors.New("address already in use")
	_ = pass(ips, false)
	if n := count(warning); n != 2 {
		t.Fatalf("failure, success, failure warned %d times, want 2", n)
	}
	fail = errors.New("permission denied")
	_ = pass(ips, false)
	_ = pass(ips, false)
	if n := count(warning); n != 3 {
		t.Fatalf("a changed error warned %d times in total, want 3", n)
	}
	_ = pass(nil, false)
	_ = pass(nil, false)
	if n := count(dropped); n != 1 {
		t.Fatalf("an address that left the target set was reported %d times", n)
	}
	_ = pass(ips, false)
	if n := count(warning); n != 4 {
		t.Fatalf("a failure after the address returned warned %d times in total, want 4", n)
	}
	if err := pass(ips, true); err == nil || count(warning) != 4 {
		t.Fatalf("strict mode returns the error and does not warn: %v, %d warnings", err, count(warning))
	}
}
