package schedules

import (
	"context"

	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
)

type Host interface {
	BotLock() ports.BotLock
	Maintenance() ports.MaintenancePort
	OutcomeModel() schedcore.Model
	Emit(ctx context.Context, kind string, payload map[string]any)
	PushNotice(ctx context.Context, t Transition)
	PushBotUnavailable(ctx context.Context, sched Schedule, occurrenceID, reason string)
	PaneText(kind, prompt string) (text string, empty bool)
	RestartIdle(ctx context.Context, botID string) (runID string, err error)
	AnnounceRevoked(ctx context.Context, turnID string, revoked lcq.Revoked)
	PublishPrompt(ctx context.Context, botID, messageID string)
	EmitTurn(ctx context.Context, turnID string)
	Kick(botID string)
	KickPaced(botID string)
	ScheduleFlush(botID string)
	Dispatch(ctx context.Context, occurrenceID string)
	Spawn(name string, fn func(ctx context.Context))
}
