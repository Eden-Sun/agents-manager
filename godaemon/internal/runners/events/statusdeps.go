package events

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StatusStore interface {
	ActiveRunsForPane(ctx context.Context, host, pane, session, fallback string) ([]db.Run, error)
	BotHandedOffTo(ctx context.Context, bot string) (*string, error)
	SetAgentStatus(ctx context.Context, runID, status string) error
	InFlightTurn(ctx context.Context, runID string) (bool, error)
	RunByID(ctx context.Context, runID string) (*db.Run, error)
	BotKind(ctx context.Context, bot string) (string, error)
}

type ClaudeReceipt interface {
	ClaudeWorkingReport(ctx context.Context, run db.Run) (observed.Report, error)
}

type DangerousRmStatus interface {
	OnHerdrStatus(runID string)
}

type DangerousRmBlocked interface {
	OnBlocked(run db.Run)
}

type StatusObservers interface {
	ObserveAgentStatus(runID, status string)
	ObserveIdleStatus(runID, status string)
}

type BotStatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot string)
}

type StallCanceller interface {
	CancelStall(ctx context.Context, runID string)
}

type ResumeNudger interface {
	PokeResumeNudge(bot string)
}

type SurveyDismisser interface {
	DismissSurveyIfShown(ctx context.Context, run db.Run)
}

type CodexNoticeCapture interface {
	ScheduleCodexNoticeCapture(bot, runID string)
}

type ChildAlerts interface {
	OnChildBlocked(run db.Run)
	Forget(bot string)
}

type CodexMigration interface {
	OnBlocked(run db.Run)
}

type BlockedReasons interface {
	Observe(ctx context.Context, run db.Run)
	Forget(runID string)
}

type CodexAsyncQuestions interface {
	Observe(ctx context.Context, run db.Run)
}

type FalseBlockedSettler interface {
	SettleFalseBlocked(ctx context.Context, run db.Run) (bool, error)
}

type SessionPauser interface {
	OnIdle(run db.Run)
}

type ExternalTurnBegin interface {
	Begin(ctx context.Context, run db.Run)
}

type RemoteDrainer interface {
	DrainCoalesced(ctx context.Context, host, bot string) (int, error)
}

type FallbackTimers interface {
	Disarm(ctx context.Context, runID string)
	Arm(ctx context.Context, runID, bot string)
}

type PromptSuggestions interface {
	Forget(runID string)
	OnIdle(run db.Run)
}

type ComposerDraftWatch interface {
	OnNotIdle(run db.Run)
	OnIdle(run db.Run)
}

type QueueFlush interface {
	FlushQueued(bot ports.BotID)
	DeferredLive(bot ports.BotID)
}

type UpdateRestarter interface {
	Schedule(bot string)
}

type IdleTranscriptSync interface {
	Spawn(runID, bot string)
}

type StatusDeps struct {
	Registry *Registry
	Store    StatusStore
	Sessions Sessions
	Tasks    ports.BgTasks

	Receipt        ClaudeReceipt
	DangerousRm    DangerousRmStatus
	DangerousBlock DangerousRmBlocked
	Observers      StatusObservers
	Emitter        BotStatusEmitter
	Stall          StallCanceller
	Nudge          ResumeNudger
	Survey         SurveyDismisser
	CodexNotice    CodexNoticeCapture
	ChildAlerts    ChildAlerts
	CodexMigration CodexMigration
	BlockedReasons BlockedReasons
	CodexQuestions CodexAsyncQuestions
	FalseBlocked   FalseBlockedSettler
	SessionPause   SessionPauser
	ExternalTurns  ExternalTurnBegin
	RemoteDrain    RemoteDrainer
	Fallback       FallbackTimers
	Prompt         PromptSuggestions
	Composer       ComposerDraftWatch
	Queue          QueueFlush
	Restart        UpdateRestarter
	Transcript     IdleTranscriptSync
}
