package preview

import (
	"context"
	"net"
	"testing"
)

func TestLocalProbeNeverDialsBeyondLoopback(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	e := localEnv(newFakeHerdr())
	if e.PortListening(context.Background(), port) {
		t.Fatal("a port listening only on a non-loopback address counted as a local preview")
	}
}
