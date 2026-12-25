package start

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	startPauseBase = 3 * time.Minute
	startPauseCap  = 30 * time.Minute
)

type startPause struct {
	since ports.MonoTime
	wait  time.Duration
}

func (s *Service) KickPaced(ctx context.Context, botID ports.BotID) {
	if s.startsPaused(botID) {
		return
	}
	s.Kick(ctx, botID)
}

func (s *Service) ClearStartPause(botID ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pauses, botID)
}

func (s *Service) startsPaused(botID ports.BotID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pauses[botID]
	return ok && s.d.Clock.Since(p.since) < p.wait
}

func (s *Service) pauseStarts(botID ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wait := min(max(2*s.pauses[botID].wait, startPauseBase), startPauseCap)
	s.pauses[botID] = startPause{since: s.d.Clock.MonoNow(), wait: wait}
	slog.Info("啟動失敗：排程先停一段時間再替這顆 bot 啟動", "bot", botID, "wait", wait)
}
