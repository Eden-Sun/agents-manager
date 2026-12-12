package extaccess

import (
	"context"
	"net/netip"
	"testing"
)

func TestThePreviewPortIsReadOnlyOnceAtStartup(t *testing.T) {
	port := uint16(18000)
	var probed []uint16
	a := New(Deps{
		PreviewPort: func() uint16 { return port },
		PreviewLoopback: func(_ context.Context, p uint16) bool {
			probed = append(probed, p)
			return true
		},
		Interfaces: func() ([]netip.Addr, error) { return nil, nil },
	}, false)
	ctx := context.Background()
	a.Start(ctx, false)
	if got, ok := a.previewPort(); !ok || got != 18000 {
		t.Fatalf("preview port after start = %d, %v", got, ok)
	}
	port = 18001
	a.ready.Store(false)
	a.startListeners(ctx, false, a.d.Interfaces)
	if got, ok := a.previewPort(); !ok || got != 18000 {
		t.Fatalf("preview port after a later start = %d, %v; want the startup value kept", got, ok)
	}
	if len(probed) == 0 || probed[len(probed)-1] != 18000 {
		t.Fatalf("loopback probes used ports %v, want the startup port last", probed)
	}
}
