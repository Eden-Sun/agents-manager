package preview

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
)

func TestPortProbeDetectsIPv6OnlyListeners(t *testing.T) {
	var mu sync.Mutex
	var checked []string
	listening := loopbackPortListening(5173, func(addr string) bool {
		mu.Lock()
		checked = append(checked, addr)
		mu.Unlock()
		return strings.HasPrefix(addr, "[")
	})
	if !listening || !strings.Contains(strings.Join(checked, " "), "[::1]:5173") {
		t.Fatal(checked)
	}
}

func TestLocalProbesSeeARealListenerAndItsRelease(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	if !LocalPortListening(context.Background(), port) || LocalPortReleased(port) {
		t.Fatal("listener not seen")
	}
	_ = ln.Close()
	if LocalPortListening(context.Background(), port) || !LocalPortReleased(port) {
		t.Fatal("release not seen")
	}
}
