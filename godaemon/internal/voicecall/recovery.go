package voicecall

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"
)

const pendingFile = "pending.json"

func (s *Service) PrepareRecovery(audio *ALSA) func(context.Context) {
	s.records = audio
	s.recovering = make(chan struct{})
	return func(ctx context.Context) {
		defer close(s.recovering)
		if ctx.Err() != nil {
			return
		}
		if err := audio.Prepare(); err != nil {
			slog.Warn("voice call: the audio files could not be written", "error", err)
		}
		left, err := audio.Leftover()
		if err != nil {
			slog.Warn("voice call: the record of the previous call could not be read", "error", err)
		}
		var pending doubted
		raw, err := os.ReadFile(audio.path(pendingFile))
		if err == nil {
			err = json.Unmarshal(raw, &pending)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("voice call: the pending hang-up could not be read", "error", err)
		}
		legacy := err != nil || pending.BotID == "" || pending.RunID == "" || left != nil && *left != pending.Owner
		if legacy {
			if left == nil {
				return
			}
			pending = doubted{Owner: *left, Until: time.Now().Add(s.Timing.RetryFor)}
		}
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return
		}
		s.unsure = &pending
		if legacy {
			s.savePending()
		}
		s.mu.Unlock()
		attempt, cancel := context.WithTimeout(ctx, s.Timing.HangUp)
		defer cancel()
		if s.settle(attempt) || ctx.Err() != nil {
			return
		}
		if !time.Now().Before(pending.Until) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.stopped && s.unsure == &pending {
				slog.Warn("voice call: hang-up unconfirmed after the final startup check", "bot", pending.BotID)
				s.clearPending()
				s.unsure = nil
			}
			return
		}
		slog.Warn("voice call: startup could not confirm the previous hang-up, retrying in the background", "bot", pending.BotID)
		s.retryHangUp(4)
	}
}

func (s *Service) pendingPath() string {
	if s.host != "" {
		return pendingHostFile(s.host)
	}
	return pendingFile
}

func (s *Service) savePending() {
	if s.records == nil {
		return
	}
	raw, err := json.Marshal(s.unsure)
	if err == nil {
		err = os.MkdirAll(s.records.Dir, 0o700)
	}
	if err == nil {
		err = s.records.install(s.pendingPath(), raw)
	}
	if err != nil {
		slog.Warn("voice call: the pending hang-up could not be saved", "error", err)
	}
}

func (s *Service) clearPending() {
	if s.records == nil {
		return
	}
	var err error
	if s.host == "" || s.local {
		err = s.records.Settled()
	}
	if err = errors.Join(err, s.records.remove(s.pendingPath())); err != nil {
		slog.Warn("voice call: the pending hang-up could not be removed", "error", err)
	}
}
