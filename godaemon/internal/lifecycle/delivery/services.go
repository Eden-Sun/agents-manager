package delivery

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const ClaudeResumePendingReason = "cold_resume_pending"

type Pane interface {
	ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error)
	PaneSize(ctx context.Context, pane string) (cols uint32, ok bool, err error)
	AgentSessionBound(ctx context.Context, target string) bool
}

type Host interface {
	PaneFor(ctx context.Context, run db.Run) (Pane, error)
	PaneTypedMemo(runID ports.RunID) bool
	PaneTyped(ctx context.Context, runID ports.RunID) (bool, error)
	ProjectHostIsLocal(ctx context.Context, projectID string) (bool, error)
	LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	CodexHome(ctx context.Context, bot db.Bot) (string, bool)
}

type DeadPanes interface {
	PaneTargetStale(ctx context.Context, pane Pane, run db.Run) bool
}

type AgyScreen interface {
	BlockingDialog(screen string) (reason string, ok bool)
}

type AgyInsertGate interface {
	Refuses(runID ports.RunID, screen string) (reason string, ok bool)
}

type ClaudeResumeMenu interface {
	AcceptIfShown(ctx context.Context, run db.Run) error
}

type CodexCwdPrompt interface {
	AnswerIfShown(ctx context.Context, run db.Run) (bool, error)
}

type CodexNotices interface {
	ObserveHookReview(ctx context.Context, run db.Run, screen string)
	ObserveBanner(ctx context.Context, run db.Run, shown bool)
}

type Services struct {
	Clock     ports.Clock
	Files     ports.LocalFS
	Host      Host
	DeadPanes DeadPanes
	AgyScreen AgyScreen
	AgyInsert AgyInsertGate
	Resume    ClaudeResumeMenu
	CwdPrompt CodexCwdPrompt
	Notices   CodexNotices
	Marker    PaneMarker
	Guard     PromptGuard
	AgyState  AgyInsertState
	Late      LateProof
	History   CodexHistory
	Store     *db.CoreStore
	Typing    TypingStart
}

type TypingStart interface {
	TypingStarts(ctx context.Context, bot ports.BotID) (allowed bool)
}

func (s Services) recognizers() Recognizers {
	if s.AgyScreen == nil {
		return Recognizers{}
	}
	return Recognizers{AgyBlockingDialog: func(screen string) bool {
		_, ok := s.AgyScreen.BlockingDialog(screen)
		return ok
	}}
}

const (
	composerReadLines   = DeliverScanLines
	unreadableRetryWait = 1600 * time.Millisecond
	unreadablePoll      = 200 * time.Millisecond
	youngRunAge         = 60 * time.Second
	youngRunReadyWait   = 10 * time.Second
)
