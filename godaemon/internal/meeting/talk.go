package meeting

import (
	"context"
	"log/slog"
	"time"
)

const (
	qaDefault = 180
	qaLeast   = 30
	qaMost    = 900
)

func logGate(r *session, before Meeting, source string, closingsChanged bool) {
	v := r.view
	if before.Listen == v.Listen && before.Speak == v.Speak && before.Presentation == v.Presentation {
		return
	}
	slog.Info("meeting: gate_transition", "meeting", v.ID, "from_listen", before.Listen, "to_listen", v.Listen, "from_speak", before.Speak, "to_speak", v.Speak,
		"gate", v.Gate, "source", source, "closings_changed", closingsChanged, "presentation", v.Presentation)
}

func (s *Service) closeTalk(r *session) {
	if r.qaTimer != nil {
		r.qaTimer.Stop()
		r.qaTimer = nil
	}
	if r.followTimer != nil {
		r.followTimer.Stop()
		r.followTimer = nil
	}
	s.endRepeat(r, "cleared")
	r.voice.present("")
	r.voice.clearFollowUp()
	r.view.Presentation, r.view.QAUntil, r.view.FollowUpUntil = "", nil, nil
}

func (s *Service) syncFollow(r *session) {
	if r.ctx.Err() != nil {
		return
	}
	now := time.Now()
	was := r.view.FollowUpUntil
	if !r.voice.followOpen(now) {
		if was != nil {
			r.view.FollowUpUntil = nil
			s.publish(r)
		}
		return
	}
	until := r.voice.followUntil.UTC()
	if was != nil && until.Sub(*was).Abs() < time.Second {
		return
	}
	r.view.FollowUpUntil = &until
	s.armFollow(r, until.Sub(now))
	s.publish(r)
}

func (s *Service) armFollow(r *session, in time.Duration) {
	if r.followTimer != nil {
		r.followTimer.Stop()
	}
	r.followTimer = time.AfterFunc(in, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.ctx.Err() != nil {
			return
		}
		now := time.Now()
		if r.voice.followOpen(now) {
			s.armFollow(r, r.voice.followUntil.Sub(now))
			return
		}
		s.syncFollow(r)
	})
}

func (s *Service) Presentation(action string, qaSeconds *int) (Meeting, error) {
	seconds := qaDefault
	if qaSeconds != nil {
		seconds = *qaSeconds
	}
	if action != "start" && action != "qa" && action != "end" || seconds < qaLeast || seconds > qaMost {
		return Meeting{}, ErrInvalid
	}
	s.mu.Lock()
	r := s.current
	if r == nil || r.ctx.Err() != nil || r.view.State != InMeeting || !r.view.Ready {
		s.mu.Unlock()
		return Meeting{}, ErrState
	}
	s.mu.Unlock()
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	s.applyPage(r, s.cfg.Joiner.State(), nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil || r.view.State != InMeeting || !r.view.Ready || action != "end" && (r.view.Speak == SpeakOff || r.view.Reconnecting) {
		return Meeting{}, ErrState
	}
	before := r.view
	if action == "end" {
		r.voice.end(time.Now())
	}
	s.closeTalk(r)
	switch action {
	case "start":
		r.view.Presentation = presentingPhase
	case "qa":
		d := time.Duration(seconds) * time.Second
		until := time.Now().Add(d).UTC()
		r.view.Presentation, r.view.QAUntil = qaPhase, &until
		r.qaTimer = time.AfterFunc(d, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if r.ctx.Err() != nil || r.view.QAUntil != &until {
				return
			}
			ending := r.view
			s.closeTalk(r)
			logGate(r, ending, "qa_expired", false)
			s.publish(r)
		})
	}
	r.voice.present(r.view.Presentation)
	logGate(r, before, "presentation", false)
	s.publish(r)
	return r.view, nil
}

func (s *Service) openInitialCalled(r *session) {
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	j := s.cfg.Joiner
	seen := j.State()
	s.mu.Lock()
	untouched := r.ctx.Err() == nil && !r.pressed && !r.view.Reconnecting && r.view.Gate == 0 && seen.Closings == r.closings
	s.mu.Unlock()
	if !untouched || !bounded(r.ctx, time.Second, func(ctx context.Context) error { return j.SetGates(ctx, true, true, seen.Closings) }) {
		return
	}
	s.applyPage(r, j.State(), &Press{Listen: true, Speak: SpeakCalled})
}
