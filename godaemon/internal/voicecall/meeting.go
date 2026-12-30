package voicecall

import (
	"context"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const (
	NoticeReady = "ready"

	WhoUser   = "user"
	WhoClaude = "claude"

	introLead = 400 * time.Millisecond
)

type MeetingCall struct {
	Name  string
	Style string
	Intro func() [][]byte
}

type Said struct {
	Who   string
	Text  string
	Intro bool
	Echo  bool
	At    time.Time
}

type Introducer interface {
	Introduced(callID, name, style string, from, to time.Time)
}

type SpeakerTracker interface {
	SpeakerStart(callID, name string, at time.Time)
	SpeakerStop(callID, name string, at time.Time)
	SpeakerReset(callID string, at time.Time)
}

type DeliveryTracker interface {
	Delivered(callID string, key uint64, text string, at time.Time, delivery, reason string)
}

type MeetingReservation struct {
	svc      *Service
	botID    string
	admitted bool
}

func (s *Service) ReserveMeeting() (*MeetingReservation, bool) {
	return s.reserveMeetingFor("")
}

func (s *Service) reserveMeetingFor(botID string) (*MeetingReservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.current != nil || s.meeting != nil {
		return nil, false
	}
	s.meeting = &MeetingReservation{svc: s, botID: botID}
	return s.meeting, true
}

func (s *Service) ReserveMeetingFor(_ context.Context, botID string) (*MeetingReservation, bool) {
	return s.reserveMeetingFor(botID)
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

func (c *Call) Listen(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deaf = !on
	if c.deaf {
		c.mic.clear()
	}
}

func (c *Call) SpeakerStart(name string, at time.Time) {
	if t, ok := c.s.Talk.(SpeakerTracker); ok {
		t.SpeakerStart(c.ID, name, at)
	}
}

func (c *Call) SpeakerStop(name string, at time.Time) {
	if t, ok := c.s.Talk.(SpeakerTracker); ok {
		t.SpeakerStop(c.ID, name, at)
	}
}

func (c *Call) SpeakerReset(at time.Time) {
	if t, ok := c.s.Talk.(SpeakerTracker); ok {
		t.SpeakerReset(c.ID, at)
	}
}

func (c *Call) Delivered(key uint64, text string, at time.Time, delivery, reason string) {
	if t, ok := c.s.Talk.(DeliveryTracker); ok {
		t.Delivered(c.ID, key, text, at, delivery, reason)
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
		c.intro, c.introUntil = slices.Clone(frames), from.Add(time.Duration(len(frames))*frameTime+introline.Late)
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
		c.introUntil = now.Add(introline.Late)
		c.mu.Unlock()
		if t, ok := c.s.Talk.(Introducer); ok {
			t.Introduced(c.ID, c.meeting.Name, c.meeting.Style, from, now)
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
