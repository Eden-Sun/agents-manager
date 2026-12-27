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
		if err == nil && pending.BotID != "" && pending.RunID != "" && (left == nil || *left == pending.Owner) {
			s.unsure = &pending
		} else if left != nil {
			s.doubt(*left)
		} else {
			return
		}
		if !time.Now().Before(s.unsure.Until) {
			s.clearPending()
			s.unsure = nil
			return
		}
		ctx, cancel := context.WithTimeout(ctx, min(s.Timing.HangUp, time.Until(s.unsure.Until)))
		defer cancel()
		if !s.settle(ctx) {
			s.settleLater()
		}
	}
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
		err = s.records.install(pendingFile, raw)
	}
	if err != nil {
		slog.Warn("voice call: the pending hang-up could not be saved", "error", err)
	}
}

func (s *Service) clearPending() {
	if s.records != nil {
		if err := errors.Join(s.records.Settled(), s.records.remove(pendingFile)); err != nil {
			slog.Warn("voice call: the pending hang-up could not be removed", "error", err)
		}
	}
}
