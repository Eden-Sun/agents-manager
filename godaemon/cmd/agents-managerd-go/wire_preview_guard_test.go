package main

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type countingTunnels struct {
	opens, closes atomic.Int64
}

func (t *countingTunnels) Open(context.Context, string, uint16) (uint16, uint64, error) {
	t.opens.Add(1)
	return 40000, 7, nil
}
func (t *countingTunnels) Close(context.Context, string, uint16, uint16) { t.closes.Add(1) }
func (*countingTunnels) Generation(context.Context, string) (uint64, bool) {
	return 7, true
}

type gatedTunnels struct {
	calls   atomic.Int64
	entered chan struct{}
	release chan struct{}
}

func (*gatedTunnels) Open(context.Context, string, uint16) (uint16, uint64, error) {
	return 0, 0, errors.New("unused")
}
func (*gatedTunnels) Close(context.Context, string, uint16, uint16) {}
func (g *gatedTunnels) Generation(context.Context, string) (uint64, bool) {
	if g.calls.Add(1) == 2 {
		close(g.entered)
		<-g.release
	}
	return 0, false
}

func TestPreviewShadowModeNeverOpensATunnelEvenWithAWorkingSource(t *testing.T) {
	c := shadowCore(t, nil)
	ops := &countingTunnels{}
	if _, _, err := ops.Open(wireCtx, "m4p", 5173); err != nil {
		t.Fatal("control: the source itself opens")
	}
	ops.opens.Store(0)
	c.preview.sources.tunnels = ops
	before := c.deny.Calls()
	if _, err := c.preview.proxy.Open(wireCtx, "b1", "m4p", 5173); err == nil {
		t.Fatal("shadow mode opened a preview forward")
	}
	if ok := c.preview.proxy.Ensure(wireCtx, "b1", "m4p", 5173); ok == nil || *ok {
		t.Fatalf("a shadow re-open must report failure, got %v", ok)
	}
	if _, ok := c.preview.proxy.Tunnel("b1"); ok {
		t.Fatal("no forward may be registered in shadow mode")
	}
	c.preview.proxy.CloseFor(wireCtx, "b1")
	if o, cl := ops.opens.Load(), ops.closes.Load(); o != 0 || cl != 0 {
		t.Fatalf("shadow mode reached the tunnel source: %d opens, %d closes", o, cl)
	}
	if n := c.deny.Calls() - before; n != 2 {
		t.Fatalf("both forward attempts must be refused by the shadow seal, got %d", n)
	}
}

func TestPreviewWatcherLoopJoinsAnInFlightWatcherOnShutdown(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/w','p','m4p','t')")
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','tok','t')")
	wireExec(t, c, "INSERT INTO bot_previews (bot_id, host, port, dir, status, started_at, updated_at, source) VALUES ('b1','m4p',5173,'/w','running','t','t','attached')")
	c.recover = slices.DeleteFunc(c.recover, func(s step) bool { return s.name == "preview reconcile_all" })
	c.loops = slices.DeleteFunc(c.loops, func(l loop) bool { return l.name == "preview-watcher" })
	c.rt.Mode = ports.ModeLive
	if err := wirePreview(c); err != nil {
		t.Fatal(err)
	}
	c.rt.Mode = ports.ModeReplay
	gate := &gatedTunnels{entered: make(chan struct{}), release: make(chan struct{})}
	c.preview.sources.tunnels = gate
	released := false
	release := func() {
		if !released {
			released = true
			close(gate.release)
		}
	}
	defer release()
	if err := c.start(wireCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gate.entered:
	case <-time.After(20 * time.Second):
		t.Fatalf("the preview watcher never ticked (%d generation reads)", gate.calls.Load())
	}
	c.bgWait = 300 * time.Millisecond
	if left := c.shutdown(nil); !slices.Contains(left, "preview-watcher") {
		t.Fatalf("shutdown must still be waiting on the in-flight watcher, left %v", left)
	}
	release()
	joined := make(chan struct{})
	go func() {
		c.preview.service.Wait()
		close(joined)
	}()
	select {
	case <-joined:
	case <-time.After(20 * time.Second):
		t.Fatal("the released watcher never finished")
	}
}

func TestPreviewShadowSealKeepsCloseAwayFromTheTunnelSource(t *testing.T) {
	c := shadowCore(t, nil)
	ops := &countingTunnels{}
	c.preview.sources.tunnels = ops
	previewTunnels{c: c}.Close(wireCtx, "m4p", 40000, 5173)
	if ops.closes.Load() != 1 {
		t.Fatal("control: an unsealed adapter closes through the source")
	}
	ops.closes.Store(0)
	if c.preview.tunnels == nil {
		t.Fatal("the assembled tunnel adapter must be kept")
	}
	c.preview.tunnels.Close(wireCtx, "m4p", 40000, 5173)
	if n := ops.closes.Load(); n != 0 {
		t.Fatalf("the shadow-sealed adapter reached the tunnel source: %d closes", n)
	}
}
