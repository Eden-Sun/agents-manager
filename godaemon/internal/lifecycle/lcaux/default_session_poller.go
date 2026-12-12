package lcaux

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const DefaultSessionPollInterval = 8 * time.Second

type DefaultSessionPoller struct {
	Clock ports.Clock
	Sync  func(ctx context.Context) error
}

func NewDefaultSessionPoller(clock ports.Clock, deps DefaultSessionDeps) DefaultSessionPoller {
	return DefaultSessionPoller{Clock: clock, Sync: func(ctx context.Context) error { return SyncDefaultSession(ctx, deps) }}
}

type defaultSessionPollLog int

const (
	defaultSessionPollQuiet defaultSessionPollLog = iota
	defaultSessionPollAbsent
	defaultSessionPollWarn
)

func noteDefaultSessionPoll(last *string, err error) (defaultSessionPollLog, *string) {
	if err == nil {
		return defaultSessionPollQuiet, nil
	}
	if SessionAbsent(err) {
		return defaultSessionPollAbsent, last
	}
	message := err.Error()
	if last != nil && *last == message {
		return defaultSessionPollQuiet, last
	}
	return defaultSessionPollWarn, &message
}

func (p DefaultSessionPoller) Run(ctx context.Context) {
	var last *string
	for {
		if p.Clock.Sleep(ctx, DefaultSessionPollInterval) != nil {
			return
		}
		err := p.Sync(ctx)
		if ctx.Err() != nil {
			return
		}
		var log defaultSessionPollLog
		log, last = noteDefaultSessionPoll(last, err)
		switch log {
		case defaultSessionPollAbsent:
			slog.Debug("default session not running", "session", "default", "error", err)
		case defaultSessionPollWarn:
			slog.Warn("default session poll failed", "session", "default", "error", err)
		case defaultSessionPollQuiet:
		}
	}
}
