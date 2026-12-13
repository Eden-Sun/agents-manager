package hostwire

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type dependentLog struct {
	order    []string
	liveErr  error
	bots     map[string][]string
	emitFail bool
}

func (d *dependentLog) wire(h *HostChanges) {
	emit := h.Emit
	h.Emit = func(ctx context.Context, kind string, payload any) error {
		if d.emitFail {
			return errors.New("bus closed")
		}
		d.order = append(d.order, kind)
		return emit(ctx, kind, payload)
	}
	h.DaemonStatus = func(context.Context) { d.order = append(d.order, "daemon_status") }
	h.LiveBots = func(_ context.Context, host string) ([]string, error) {
		d.order = append(d.order, "live_bots:"+host)
		return d.bots[host], d.liveErr
	}
	h.BotStatus = func(_ context.Context, bot string) { d.order = append(d.order, "bot_status:"+bot) }
}

func (d *dependentLog) take() []string {
	got := d.order
	d.order = nil
	return got
}

func TestHostChangedThenPushesDaemonStatusAndEveryLiveBotOfThatHostLikeRust(t *testing.T) {
	auth, _, h, _ := changesFixture(t)
	ctx := context.Background()
	d := &dependentLog{bots: map[string][]string{"gpu": {"b-old", "b-new"}}}
	d.wire(&h)
	fence, err := auth.Fence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatal(err)
	}
	if !h.Publish(ctx, *fence) {
		t.Fatal("a current fence must publish")
	}
	want := []string{"host_changed", "daemon_status", "live_bots:gpu", "bot_status:b-old", "bot_status:b-new"}
	if got := d.take(); !slices.Equal(got, want) {
		t.Fatalf("emit_host_changed order = %v, want %v", got, want)
	}

	d.liveErr = errors.New("database is locked")
	h.Publish(ctx, *fence)
	if got := d.take(); !slices.Equal(got, []string{"host_changed", "daemon_status", "live_bots:gpu"}) {
		t.Fatalf("unreadable live bots still sends host_changed and daemon_status, then no bot_status: %v", got)
	}
	d.liveErr = nil

	d.emitFail = true
	if h.Publish(ctx, *fence) {
		t.Fatal("a host_changed that was not emitted must not count as published")
	}
	if got := d.take(); len(got) != 0 {
		t.Fatalf("nothing follows a host_changed that was not emitted: %v", got)
	}
	d.emitFail = false

	auth.Reconnect("gpu")
	if h.Publish(ctx, *fence) {
		t.Fatal("a stale fence must not publish")
	}
	if got := d.take(); len(got) != 0 {
		t.Fatalf("a stale fence sends neither daemon_status nor bot_status: %v", got)
	}
}
