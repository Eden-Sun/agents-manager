package herdrupgrade

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

type Timing struct {
	IdleMax     time.Duration
	IdlePoll    time.Duration
	RestartMax  time.Duration
	RestartPoll time.Duration
}

func DefaultTiming() Timing {
	return Timing{
		IdleMax:     30 * time.Minute,
		IdlePoll:    5 * time.Second,
		RestartMax:  120 * time.Second,
		RestartPoll: time.Second,
	}
}

type Ops interface {
	InstallPath(ctx context.Context, session string) (string, error)
	CLIPath(ctx context.Context, server string) (path string, found bool, err error)
	Staging(ctx context.Context, version string) (string, error)
	Cleanup(ctx context.Context, version string) error
	Download(ctx context.Context, version, dest string) error
	VerifyDownload(ctx context.Context, version, path string) error
	PreflightRestart(ctx context.Context, session, install string) error
	BinaryVersion(ctx context.Context, path string) (string, error)
	Swap(ctx context.Context, staging, install, from string) (backup string, err error)
	SwapOutcomeUncertain() bool
	Rollback(ctx context.Context, backup, install string) error
	RestartServer(ctx context.Context, session string) error
}

type Bots interface {
	RestartBotResumeNative(ctx context.Context, botID ports.BotID) (ports.RunID, error)
	RelayToParent(ctx context.Context, parentBotID ports.BotID, text, requestID string) error
}

type MaintenanceWindows interface {
	OpenAs(ctx context.Context, minutes int64, actor, reason string) (*Window, error)
	CloseAs(ctx context.Context, win Window, actor string, reason *string) ([]string, error)
}

type Hosts interface {
	IsSharedHost(ctx context.Context, host string) bool
	SessionForHost(host string) (string, bool)
}

type Upstream interface {
	BehindTargetForHost(kind, host string) (string, bool)
	NoteInstalled(ctx context.Context, emit upstreamupdate.Emitter, kind, host, version string)
}

var _ Upstream = (*upstreamupdate.Watch)(nil)

type Pinger interface {
	PingHost(ctx context.Context, host string) (herdr.Pong, error)
}

const (
	relayAttempts = 12
	relayGap      = 10 * time.Second
)

func (s *Service) notifyParent(ctx context.Context, parentBotID, text, requestID string) error {
	var last error
	for range relayAttempts {
		if last = s.d.Bots.RelayToParent(ctx, parentBotID, text, requestID); last == nil {
			return nil
		}
		if err := s.d.Clock.Sleep(ctx, relayGap); err != nil {
			return last
		}
	}
	return last
}
