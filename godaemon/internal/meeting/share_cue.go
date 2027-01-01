package meeting

import (
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	shareQuiet = time.Second
	peopleGone = 2500 * time.Millisecond
	sharePoll  = time.Second
	shareNoisy = 30 * time.Second
)

type shareCue struct {
	seen, told, sending bool
	noSound             bool
	done                <-chan voicecall.CueEnd
	heard               time.Time
	cancelled           map[bool]time.Time
}

func (c *shareCue) logCancelled(r *session, sharing bool, now time.Time) {
	if last, ok := c.cancelled[sharing]; ok && now.Sub(last) < shareNoisy {
		return
	}
	if c.cancelled == nil {
		c.cancelled = map[bool]time.Time{}
	}
	c.cancelled[sharing] = now
	logShareCue(r, sharing, "cancelled")
}

func logShareCue(r *session, sharing bool, result string) {
	state := "stopped"
	if sharing {
		state = "sharing"
	}
	slog.Info("meeting: share_cue", "meeting", r.view.ID, "state", state, "result", result)
}

func (p *slidePages) confirm(phase string) {
	switch phase {
	case "sharing":
		p.confirmed = true
	case "idle", "lost":
		p.confirmed = false
		p.dropMarkLocked()
	}
}

func (s *Service) watchShare(r *session) {
	t := time.NewTicker(sharePoll)
	defer t.Stop()
	for {
		select {
		case <-r.ctx.Done():
			s.shareNeverCame(r)
			return
		case <-t.C:
		}
		s.mu.Lock()
		call, _ := r.call.(cuer)
		s.mu.Unlock()
		if call != nil {
			call.LoadShare()
		}
		s.readShare(r)
	}
}

func (s *Service) shareNeverCame(r *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.cue.noSound && r.cue.seen != r.cue.told {
		logShareCue(r, r.cue.seen, "skipped")
	}
}

func (s *Service) readShare(r *session) {
	s.mu.Lock()
	pages, told := r.slides, r.cue.told
	s.mu.Unlock()
	if pages == nil || !s.slideMu.TryLock() {
		return
	}
	pages.mu.Lock()
	before, revived, attempt, over := pages.stampLocked(), pages.revived, pages.currentAttempt, pages.currentAttempt == pages.overAttempt && !pages.confirmed && !told
	pages.mu.Unlock()
	s.slideMu.Unlock()
	if attempt == 0 || over {
		return
	}
	_, phase, _, err := s.slideStateInfo(r.ctx, r.view.ID)
	if err != nil {
		return
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	if pages.stampLocked() != before || pages.revived != revived {
		return
	}
	pages.confirm(phase)
	if phase == "idle" || phase == "lost" {
		pages.overAttempt = attempt
	}
}

func (s *Service) syncCue(r *session) {
	now := time.Now()
	c := &r.cue
	if r.view.RepeatSeq != 0 {
		r.voice.cueDropped()
	}
	if c.done != nil {
		select {
		case end := <-c.done:
			c.done = nil
			switch end {
			case voicecall.CuePlayed:
				r.voice.cueSent(now)
			case voicecall.CueInterrupted:
				r.voice.cueInterrupted(now)
			case voicecall.CueCancelled:
				r.voice.cueDropped()
			}
			if end == voicecall.CuePlayed {
				c.told = c.sending
				logShareCue(r, c.sending, "played")
			} else {
				c.logCancelled(r, c.sending, now)
			}
		default:
		}
		return
	}
	if r.slides == nil {
		return
	}
	r.slides.mu.Lock()
	sharing := r.slides.confirmed
	r.slides.mu.Unlock()
	if sharing != c.seen {
		c.seen = sharing
		if sharing == c.told {
			logShareCue(r, sharing, "skipped")
		}
	}
	call, ok := r.call.(cuer)
	if !ok || sharing == c.told || !s.shareQuiet(r, now) {
		return
	}
	done, ready := call.ShareCue(sharing)
	c.noSound = !ready
	if done != nil {
		c.done, c.sending = done, sharing
		r.voice.cueStarted()
	}
}

func (s *Service) shareQuiet(r *session, now time.Time) bool {
	v := r.voice
	return r.view.State == InMeeting && r.view.Ready && r.view.Listen && !r.view.Reconnecting && r.view.RepeatSeq == 0 && v.presentation != presentingPhase &&
		now.Sub(r.cue.heard) >= peopleGone && now.Sub(v.lastLoud) >= shareQuiet && v.state != holding &&
		!slices.ContainsFunc(v.held, func(p piece) bool { return audible(&p.frame) }) &&
		!now.Before(v.admitted) && !now.Before(v.repeatDue) && !now.Before(v.passUntil) && (v.askedAt.IsZero() || now.Sub(v.askedAt) >= answerStale)
}

func (r *session) hearPeople(f *Frame) {
	if !audible(f) {
		r.voice.peopleRun = 0
		return
	}
	r.cue.heard = time.Now()
	if r.voice.peopleRun++; r.voice.peopleRun >= loudFrames {
		r.voice.peopleSpoke()
	}
}
