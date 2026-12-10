package core

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type APIStartMode struct {
	Fresh          bool
	SessionID      string
	Generation     int64
	ResumeRequired bool
}

type APIStartResult struct {
	RunID   string
	Resumed bool
}

type APIStartErrorKind int

const (
	APIStartUnconfirmed APIStartErrorKind = iota
	APIStartClearedButUnconfirmed
	APIStartRefused
	APIStartActiveRun
	APIStartModelChanged
)

type APIStartError struct {
	Kind     APIStartErrorKind
	Reason   string
	RunID    string
	From, To string
}

func (e *APIStartError) Error() string { return "api native start: " + e.Reason }

type BotLifecycle interface {
	StartBotWith(ctx context.Context, botID string, opts ports.StartOpts) (string, error)
	RestartBotWith(ctx context.Context, botID string, opts ports.StartOpts) (string, error)
	StopBot(ctx context.Context, botID string) (bool, error)
	WakeIdleSleep(ctx context.Context, botID, reason string) (bool, error)
	APINativeStart(ctx context.Context, botID string, mode APIStartMode) (APIStartResult, error)
	AdmitRestart(ctx context.Context, botID string, opts ports.StartOpts) (joined *string, finish func(runID *string))
	ForcedRestartDone(ctx context.Context, botID string)
}
