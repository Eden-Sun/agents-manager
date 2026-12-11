package runwire

import (
	"context"
	"log/slog"

	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type KickPusher interface {
	SpawnAgyKickstartPush(ctx context.Context, title, body, tag string)
}

type KickNotify struct {
	Events Emitter
	Pusher KickPusher
	Flush  func(botID string)
}

var _ rq.KickNotifier = KickNotify{}

func (n KickNotify) Emit(ctx context.Context, data map[string]any) {
	if err := n.Events.Emit(ctx, "agy_kickstart", data); err != nil && ctx.Err() == nil {
		slog.Warn("agy kickstart: emitting the event failed", "error", err)
	}
}

func (n KickNotify) Push(ctx context.Context, title, body, tag string) {
	n.Pusher.SpawnAgyKickstartPush(ctx, title, body, tag)
}

func (n KickNotify) FlushQueued(botID string) { n.Flush(botID) }

type ExpiryPusher interface {
	SpawnLoginExpiryPush(ctx context.Context, host, account, stage string, expiresAtMS int64)
}

type ExpiryClearer interface {
	ClearLoginExpiry(host, account string)
}

type LoginExpiryPush struct {
	Push    ExpiryPusher
	Cleared ExpiryClearer
}

var _ rq.LoginExpiryPush = LoginExpiryPush{}

func (p LoginExpiryPush) Spawn(ctx context.Context, host, account, stage string, expiresAtMS int64) {
	p.Push.SpawnLoginExpiryPush(ctx, host, account, stage, expiresAtMS)
}

func (p LoginExpiryPush) Clear(_ context.Context, host, account string) {
	p.Cleared.ClearLoginExpiry(host, account)
}
