package herdrintegration

import (
	"context"
	"testing"
)

type cancelOps struct {
	*fakeOps
	cancel        context.CancelFunc
	installCtxErr error
	lastStatusErr error
}

func (c *cancelOps) Install(ctx context.Context, host, name string) (string, error) {
	c.cancel()
	c.installCtxErr = ctx.Err()
	return c.fakeOps.Install(ctx, host, name)
}

func (c *cancelOps) Status(ctx context.Context, host string) (string, error) {
	c.lastStatusErr = ctx.Err()
	return c.fakeOps.Status(ctx, host)
}

func TestAnInstallAndItsRereadOutliveACancelledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := newFakeOps("local", sampleStatus)
	base.afterInstall = "claude: current (v11) (/home/u/.claude/hooks/herdr-agent-state.sh)\n"
	ops := &cancelOps{fakeOps: base, cancel: cancel}
	w := NewWatch()
	w.Sweep(context.Background(), ops, local)

	out, err := w.Install(ctx, ops, "local", "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("the request context was never cancelled; the test proves nothing")
	}
	if ops.installCtxErr != nil {
		t.Fatalf("install ran under a cancelled request context: %v", ops.installCtxErr)
	}
	if ops.lastStatusErr != nil {
		t.Fatalf("re-read after install ran under a cancelled request context: %v", ops.lastStatusErr)
	}
	if out["state"] != StateCurrent {
		t.Fatalf("state = %v, want current after the install finished", out["state"])
	}
}
