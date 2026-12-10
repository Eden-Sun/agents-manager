package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type Peers struct {
	Messages   func() *messages.Service
	Stop       func() *stop.Service
	Poller     func() *poller.Service
	Queue      func() *queue.Service
	Prompt     func() *prompt.Orchestrator
	AgyBusy    func() *agybusy.Tracker
	Compacting func() *compacting.Tracker
	Reconcile  func() *reconcile.Runner

	CodexHistory    func() codexrollout.CodexHistoryHost
	TranscriptRoots func(bot db.Bot) transcriptread.Roots
	PollerObserved  func() poller.Observed
	DefaultHerdr    func() lcaux.DefaultSessionHerdr

	ChildDoneAfterCompletedTurn func(turn ports.TurnID)
	ScheduleDeferredLive        func(bot ports.BotID)
	IsProbeWorkspace            func(ctx context.Context, host ports.HostID, session ports.SessionID, workspaceID string) bool

	JudgeKeyReady   func(ctx context.Context) bool
	QuestionPending func(ctx context.Context, bot db.Bot, run db.Run, tool string) bool

	BeforeIdleClose  func(ctx context.Context, run db.Run, turn db.Turn) (stuckturns.Recovery, error)
	SweepDeadPanes   func(ctx context.Context)
	RetainRuns       func(ctx context.Context, active []ports.RunID)
	SweepChildAlerts func(ctx context.Context)
	SweepChildDone   func(ctx context.Context)

	ClearTurnError      func(ctx context.Context, run ports.RunID, bot ports.BotID) error
	ObserveClaudeScreen func(bot ports.BotID, text string)
	ObserveCompaction   func(ctx context.Context, run ports.RunID, text string) bool
	CaptureUsageNotices func(ctx context.Context, bot ports.BotID, run ports.RunID) error
	TryFallback         func(ctx context.Context, run ports.RunID, expected *ports.TurnID) (bool, error)

	MarkRunExited     func(ctx context.Context, runID, reason string)
	DismissCompletion func(ctx context.Context, pane, kind, screen, text string) (bool, error)

	EmitDaemonStatus           func(ctx context.Context)
	WatchPane                  func(ctx context.Context, host, session, paneID string)
	UnwatchPane                func(ctx context.Context, host, session, paneID string)
	ScheduleCodexNoticeCapture func(botID, runID string)
	ClaudeWorkingReport        func(ctx context.Context, run db.Run) lcaux.ClaudeWorkingState
	CreateImportedBot          func(ctx context.Context, projectID, botID, agentName, kind string, pickName func(map[string]struct{}) string) (string, error)

	RefreshBackgroundJobs func(ctx context.Context, run db.Run, kind string) bool
	StopPreview           func(ctx context.Context, bot ports.BotID, fence *ports.HostFence) bool
	CancelAPIErrorNudge   func(bot ports.BotID)
	RecordDelivery        func(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord, at string)
	RestoreAgyEcho        func(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string)
	Trash                 func() stop.Trash

	WriteRemotePrivateFile func(ctx context.Context, fence ports.HostFence, dir, name string, data []byte) error
	ModelsList             func(ctx context.Context, host, kind string) (map[string]any, error)
	CodexHooks             func() setup.CodexHooks
	CLIHooks               func() setup.CLIHooks
	RemoteGuard            func() setup.RemoteGuard

	Nudger       func() *prompt.Nudger
	Prompts      func() *prompt.Prompts
	ComposeReply func(text string, replyJSON *string) string
	StartHerdr   func(ctx context.Context, host string, session ports.SessionID, fence *ports.HostFence) (start.HerdrClient, bool)

	StartForkSources  func() start.ForkSources
	StartNamingPolicy func() start.NamingPolicy
	StartIdentities   func() start.Identities
	StartLauncher     func() start.Launcher
	StartFlags        func() start.Flags
	StartTranscripts  func() start.Transcripts
	StartEffects      func() start.Effects
	StartAPIBots      func() start.APIBots
	StartChildOps     func() start.ChildOps
	StartChildSafety  func() start.ChildSafety
	StartSends        func() start.Sends
	StartPreflight    func() start.Preflight

	StopAPIBots   func() stop.APIBots
	HookProcessor func() spoolreplay.Processor
	WakeHookInbox func()

	LateProofLoop   func(ctx context.Context)
	AgyImagesLoop   func(ctx context.Context)
	AttachSweepLoop func(ctx context.Context)
	SurveyLoop      func(ctx context.Context)

	ComposerWarning  func(runID string) bool
	AgyWaiting       func(statusJSON *string, runID string, onScreen uint32) any
	HookDetails      func(runID string) (tasks any, crons any)
	BlockedReason    func(runID string) any
	PromptSuggestion func(runID string, status *string) any
	TurnErrorKind    func(turnError string) *string
}

func use[T any](get func() *T) (*T, error) {
	if get == nil {
		return nil, ErrNotWired
	}
	v := get()
	if v == nil {
		return nil, ErrNotWired
	}
	return v, nil
}
