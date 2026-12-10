package turnclose

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recorder struct {
	calls []string
	err   error
}

func (r *recorder) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	r.calls = append(r.calls, "fence:"+string(host))
	return &ports.HostFence{HostID: host, Generation: 7}, r.err
}

func (r *recorder) OnAuthFailure(_ context.Context, bot db.Bot, fence *ports.HostFence) error {
	r.calls = append(r.calls, "auth_failure:"+bot.ID+":"+fenceHost(fence))
	return r.err
}

func (r *recorder) OnTurnOK(_ context.Context, bot db.Bot, fence *ports.HostFence) error {
	r.calls = append(r.calls, "ok:"+bot.ID+":"+fenceHost(fence))
	return r.err
}

func (r *recorder) ClearLimitHitForBot(_ context.Context, bot db.Bot) error {
	r.calls = append(r.calls, "clear:"+bot.ID+":"+bot.Kind)
	return r.err
}

func (r *recorder) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	r.calls = append(r.calls, "status:"+string(bot))
	return r.err
}

func fenceHost(f *ports.HostFence) string {
	if f == nil {
		return "-"
	}
	return string(f.HostID)
}

func services(t *testing.T, rec *recorder) *Services {
	t.Helper()
	store, _ := open(t)
	svc, err := NewServices(ServicesDeps{Mode: ports.ModeReplay, Store: store, Fences: rec, Logins: rec, Limits: rec})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestTurnCloseServicesReachTheBotRowAndItsHost(t *testing.T) {
	rec := &recorder{}
	svc := services(t, rec)
	fence, err := svc.TurnCloseFence(ctx, "b")
	if err != nil || fence == nil || fence.HostID != "m4p" {
		t.Fatal(fence, err)
	}
	if err := LoginAfterReply(ctx, svc, "claude", "b", "Not logged in · Please run /login", fence); err != nil {
		t.Fatal(err)
	}
	if err := LoginAfterReply(ctx, svc, "claude", "b", "done", nil); err != nil {
		t.Fatal(err)
	}
	if err := ClearCodexLimitAfterReply(ctx, svc, "codex", "b", "done"); err != nil {
		t.Fatal(err)
	}
	if err := svc.TurnCloseClearLimit(ctx, "gone"); err != nil {
		t.Fatal(err)
	}
	want := []string{"fence:m4p", "auth_failure:b:m4p", "ok:b:-", "clear:b:claude"}
	if !slices.Equal(rec.calls, want) {
		t.Fatal(rec.calls)
	}
	if svc.PortMode() != ports.ModeReplay {
		t.Fatal(svc.PortMode())
	}
}

func TestTurnCloseServicesPassFailuresThrough(t *testing.T) {
	boom := errors.New("boom")
	svc := services(t, &recorder{err: boom})
	if _, err := svc.TurnCloseFence(ctx, "b"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if err := svc.TurnCloseOK(ctx, "b", nil); !errors.Is(err, boom) {
		t.Fatal(err)
	}
}

func TestTurnCloseServicesRefuseMissingDeps(t *testing.T) {
	rec := &recorder{}
	var typedNil *recorder
	store, _ := open(t)
	for name, d := range map[string]ServicesDeps{
		"mode":      {Store: store, Fences: rec, Logins: rec, Limits: rec},
		"store":     {Mode: ports.ModeReplay, Fences: rec, Logins: rec, Limits: rec},
		"fences":    {Mode: ports.ModeReplay, Store: store, Logins: rec, Limits: rec},
		"typed nil": {Mode: ports.ModeReplay, Store: store, Fences: rec, Logins: typedNil, Limits: rec},
		"limits":    {Mode: ports.ModeReplay, Store: store, Fences: rec, Logins: rec},
	} {
		if _, err := NewServices(d); !errors.Is(err, ErrMissingDeps) {
			t.Error(name, err)
		}
	}
}

func TestSinkEmitterPublishesBotStatus(t *testing.T) {
	rec := &recorder{}
	SinkEmitter{Sink: rec}.EmitBotStatus(ctx, "b")
	rec.err = errors.New("down")
	SinkEmitter{Sink: rec}.EmitBotStatus(ctx, "b")
	if !slices.Equal(rec.calls, []string{"status:b", "status:b"}) {
		t.Fatal(rec.calls)
	}
}

type valueDeps struct{}

func (valueDeps) Fence(context.Context, ports.HostID) (*ports.HostFence, error) { return nil, nil }
func (valueDeps) OnAuthFailure(context.Context, db.Bot, *ports.HostFence) error { return nil }
func (valueDeps) OnTurnOK(context.Context, db.Bot, *ports.HostFence) error      { return nil }
func (valueDeps) ClearLimitHitForBot(context.Context, db.Bot) error             { return nil }

func TestTurnCloseServicesAcceptValueDepsAndRefuseATypedNilStore(t *testing.T) {
	store, _ := open(t)
	v := valueDeps{}
	if _, err := NewServices(ServicesDeps{Mode: ports.ModeReplay, Store: store, Fences: v, Logins: v, Limits: v}); err != nil {
		t.Fatal("value-typed deps are not nil", err)
	}
	var nilStore *db.CoreStore
	if _, err := NewServices(ServicesDeps{Mode: ports.ModeReplay, Store: nilStore, Fences: v, Logins: v, Limits: v}); !errors.Is(err, ErrMissingDeps) {
		t.Fatal(err)
	}
}

func TestTurnCloseServicesSurfaceReadErrorsInsteadOfGuessing(t *testing.T) {
	rec := &recorder{}
	svc := services(t, rec)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.TurnCloseFence(gone, "b"); err == nil {
		t.Fatal("an unreadable host must not fall back to a fence for some other host")
	}
	if err := svc.TurnCloseAuthFailure(gone, "b", nil); err == nil {
		t.Fatal("an unreadable bot must not look like a missing bot")
	}
	if len(rec.calls) != 0 {
		t.Fatal(rec.calls)
	}
}
