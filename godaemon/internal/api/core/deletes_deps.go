package core

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type DeleteGuards interface {
	GuardBotDelete(ctx context.Context, botID string, confirm *string) error
	GuardProjectDelete(ctx context.Context, projectID string, confirm *string) error
}

type DeleteIntents interface {
	Begin(ctx context.Context, kind, subject, host string, payload map[string]any) (string, error)
	Abandon(ctx context.Context, id, why string)
	Complete(ctx context.Context, id string)
	SpawnRetry(id, why string)
}

type DeleteLifecycle interface {
	StopBotLocked(ctx context.Context, guard ports.BotLockGuard) error
	MarkRunExited(ctx context.Context, runID, reason string)
	PurgeBotDir(ctx context.Context, botID, host string) bool
}

type DeleteCleanup interface {
	ScheduleRetentionAfterDelete()
	SweepSchedules(botID *string)
	ClearDrafts(ctx context.Context, keys []string)
	RevokeBotShare(ctx context.Context, botID string) error
	RevokeProjectShares(ctx context.Context, projectID string) error
}
