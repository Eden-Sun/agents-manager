package meeting

import (
	"log/slog"
	"time"
)

func logRepeat(r *session, event string) {
	slog.Info("meeting: repeat", "meeting", r.view.ID, "event", event)
}

func (s *Service) endRepeat(r *session, event string) bool {
	if r.view.RepeatSeq == 0 {
		return false
	}
	if r.repeatTimer != nil {
		r.repeatTimer.Stop()
		r.repeatTimer = nil
	}
	if r.repeatStop != nil {
		close(r.repeatStop)
		r.repeatStop = nil
	}
	r.repeatTurn++
	r.voice.passUntil = time.Time{}
	r.view.RepeatSeq = 0
	logRepeat(r, event)
	return true
}

func (s *Service) syncRepeat(r *session) {
	if !r.voice.passed {
		return
	}
	r.voice.passed = false
	if s.endRepeat(r, "passed") {
		s.publish(r)
	}
}

func (r *session) lastAnswer() (Caption, bool) {
	for i := len(r.captions) - 1; i >= 0; i-- {
		if r.captions[i].Who == "claude" {
			return r.captions[i], true
		}
	}
	return Caption{}, false
}

func (s *Service) Repeat(meetingID string, seq uint64) (Meeting, error) {
	s.mu.Lock()
	r := s.current
	if r == nil || r.ctx.Err() != nil || r.view.State != InMeeting || !r.view.Ready {
		s.mu.Unlock()
		return Meeting{}, ErrState
	}
	if r.view.ID != meetingID {
		v := r.view
		s.mu.Unlock()
		return v, ErrChanged
	}
	s.mu.Unlock()
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	s.applyPage(r, s.cfg.Joiner.State(), nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	last, found := r.lastAnswer()
	switch {
	case r.ctx.Err() != nil || r.view.State != InMeeting || !r.view.Ready:
		return Meeting{}, ErrState
	case r.view.Reconnecting:
		return Meeting{}, ErrRepeatReconnecting
	case r.view.Speak == SpeakOff:
		return Meeting{}, ErrRepeatOff
	case r.view.RepeatSeq != 0:
		return Meeting{}, ErrRepeatWaiting
	case !found || last.Seq != seq:
		return Meeting{}, ErrRepeatStale
	case last.Delivery != answerDropped && last.Delivery != answerPartly:
		return Meeting{}, ErrRepeatHeard
	case r.voice.busy(now):
		return Meeting{}, ErrRepeatSpeaking
	}
	call, ok := r.call.(repeater)
	if !ok {
		return Meeting{}, ErrRepeatUnavailable
	}
	done, ok := call.Repeat()
	if !ok {
		return Meeting{}, ErrRepeatUnavailable
	}
	r.repeatTurn++
	r.view.RepeatSeq = seq
	r.repeatStop = make(chan struct{})
	logRepeat(r, "requested")
	s.publish(r)
	go s.awaitCue(r, r.repeatTurn, done, r.repeatStop)
	return r.view, nil
}

func (s *Service) awaitCue(r *session, turn uint64, done, stop <-chan struct{}) {
	defer s.failOnPanic(r)
	select {
	case <-done:
	case <-stop:
		return
	case <-r.ctx.Done():
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil || r.repeatTurn != turn {
		return
	}
	if !r.voice.silenced && (r.view.Speak != SpeakCalled || r.view.Presentation != "") {
		s.endRepeat(r, "passed")
		r.voice.repeatDue = time.Now().Add(passWindow)
		s.publish(r)
		return
	}
	r.voice.passUntil = time.Now().Add(passWindow)
	r.repeatTimer = time.AfterFunc(passWindow, func() {
		defer s.failOnPanic(r)
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.ctx.Err() == nil && r.repeatTurn == turn && s.endRepeat(r, "expired") {
			s.publish(r)
		}
	})
}
