package voicecall

import (
	"context"
	"slices"
	"time"
)

const (
	NoticeReady = "ready"

	WhoUser   = "user"
	WhoClaude = "claude"

	introLead  = 400 * time.Millisecond
	introHeard = 15 * time.Second
)

type MeetingCall struct {
	Intro    func() [][]byte
	Sentence string
}

type Said struct {
	Who   string
	Text  string
	Intro bool
}

type Introducer interface {
	Introduced(callID string, from, to time.Time)
}

type MeetingReservation struct {
	svc      *Service
	admitted bool
}

func (s *Service) ReserveMeeting() (*MeetingReservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.current != nil || s.meeting != nil {
		return nil, false
	}
	s.meeting = &MeetingReservation{svc: s}
	return s.meeting, true
}

func (r *MeetingReservation) Start(ctx context.Context, botID string, m MeetingCall) (*Call, *Link, *Refusal) {
	return r.svc.start(ctx, botID, r, &m)
}

func (r *MeetingReservation) Release() {
	s := r.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.meeting == r {
		s.meeting = nil
	}
}

func (c *Call) introduce(ctx context.Context, dev Device) (ending, bool) {
	var frames [][]byte
	if c.meeting.Intro != nil {
		frames = c.meeting.Intro()
	}
	if len(frames) > 0 {
		if end, stop := c.pause(ctx, dev, introLead); stop {
			return end, true
		}
		from := time.Now()
		c.mu.Lock()
		c.intro, c.introUntil = slices.Clone(frames), from.Add(time.Duration(len(frames))*frameTime+introHeard)
		c.mu.Unlock()
		for playing := true; playing; {
			if end, stop := c.pause(ctx, dev, frameTime); stop {
				return end, true
			}
			c.mu.Lock()
			playing = len(c.intro) > 0
			c.mu.Unlock()
		}
		now := time.Now()
		c.mu.Lock()
		c.introUntil = now.Add(introHeard)
		c.mu.Unlock()
		if t, ok := c.s.Talk.(Introducer); ok {
			t.Introduced(c.ID, from, now)
		}
	}
	c.trace.mark(stepIntroduced)
	return ending{}, false
}

func (c *Call) introFrame() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.intro) == 0 {
		return nil, false
	}
	f := c.intro[0]
	c.intro = c.intro[1:]
	return f, true
}
