package voicecall

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	EndHangup      = "hangup"
	EndPhoneLost   = "phone_lost"
	EndTimeout     = "timeout"
	EndBotStopped  = "bot_stopped"
	EndDaemon      = "daemon_stopping"
	EndAudioFailed = "audio_failed"
	EndCallLost    = "call_lost"
	EndBadAudio    = "bad_audio"
	EndBadMessage  = "bad_message"
	EndReplaced    = "replaced"
	EndRefused     = "refused"
	EndNoAnswer    = "call_not_connected"
	EndScreenAsks  = "bot_screen_prompt"

	RefuseBusy         = "call_busy"
	RefuseNotRunning   = "bot_not_running"
	RefuseDialog       = "bot_dialog"
	RefuseDraft        = "bot_draft"
	RefuseNotSupported = "bot_not_supported"
	RefuseNoAudio      = "audio_missing"
	RefuseGone         = "call_gone"
	RefuseRestart      = "bot_needs_restart"
	RefuseEnding       = "call_ending"
)

var (
	ErrOtherRun = errors.New("voicecall: the bot is on another run")
	ErrHungUp   = errors.New("voicecall: hung up before the call was started")
)

type lastLook struct{}

func HungUp(ctx context.Context) bool {
	look, ok := ctx.Value(lastLook{}).(func() bool)
	return ok && look()
}

type ToolState int

const (
	ToolsUnknown ToolState = iota
	ToolsAllowed
	ToolsBlocked
)

type Bot struct {
	Supported bool
	RunID     string
	Running   bool
	Blocked   bool
	Tools     ToolState
}

type Process struct {
	PID   int
	Audio bool
	Tools ToolState
}

type Bots interface {
	Bot(ctx context.Context, id string) (Bot, error)
	Lock(ctx context.Context, id string) (unlock func(), err error)
	Process(ctx context.Context, id, runID string) (Process, error)
	Composer(ctx context.Context, id, runID string) (state string, err error)
	Screen(ctx context.Context, id, runID string) (string, error)
	SendText(ctx context.Context, id, runID, text string) error
	SendKeys(ctx context.Context, id, runID string, keys ...string) error
}

type Talk interface {
	Started(ctx context.Context, botID, runID, callID string, at time.Time)
	Ended(callID string, at time.Time)
}

type Timing struct {
	Poll       time.Duration
	Dial       time.Duration
	Hidden     time.Duration
	Echo       time.Duration
	Ready      time.Duration
	Settle     time.Duration
	Start      time.Duration
	Rejoin     time.Duration
	Limit      time.Duration
	Warn       time.Duration
	HangUp     time.Duration
	Redial     time.Duration
	Lasting    time.Duration
	LostChecks int
}

func DefaultTiming() Timing {
	return Timing{
		Poll: 400 * time.Millisecond, Dial: 100 * time.Millisecond, Hidden: 1200 * time.Millisecond,
		Echo: 2 * time.Second, Ready: 3 * time.Second, Settle: 50 * time.Millisecond, Start: 20 * time.Second,
		Rejoin: 10 * time.Second, Limit: 30 * time.Minute, Warn: time.Minute, HangUp: 3 * time.Second, LostChecks: 3,
		Redial: 2 * time.Second, Lasting: time.Minute,
	}
}

type Service struct {
	Bots   Bots
	Audio  Audio
	Talk   Talk
	NewID  func() string
	Timing Timing

	mu      sync.Mutex
	current *Call
	meeting *MeetingReservation
	unsure  *Owner
	stopped bool
}

type Refusal struct {
	Reason string
	Detail string
}

func (r *Refusal) Error() string { return "voicecall: " + r.Reason }

func (r *Refusal) Text() string {
	if r.Detail != "" {
		return r.Detail
	}
	return r.Reason
}

func (s *Service) Start(ctx context.Context, botID string) (*Call, *Link, *Refusal) {
	if !s.Audio.Ready(botID) {
		return nil, nil, &Refusal{Reason: RefuseNoAudio}
	}
	callCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c := &Call{
		ID: s.NewID(), BotID: botID, s: s, cancel: cancel,
		mic: newRing(), speaker: newRing(), endc: make(chan ending, 1), done: make(chan struct{}),
		view: View{Type: "state", State: StateConnecting},
	}
	if !s.isMeetingGuest(botID) {
		c.limit = s.Timing.Limit
	}
	c.trace.start = time.Now()
	c.view.CallID = c.ID
	s.mu.Lock()
	slot := s.meeting
	host := ""
	if slot != nil && slot.cleanupHost != "" {
		s.mu.Unlock()
		if a, ok := s.Audio.(interface {
			HostOf(context.Context, string) (string, error)
		}); ok {
			if h, err := a.HostOf(ctx, botID); err == nil {
				host = h
			}
		}
		s.mu.Lock()
	}
	if s.stopped || s.current != nil || (s.meeting != nil && (s.meeting != slot || !slot.admit(botID, host))) {
		s.mu.Unlock()
		cancel()
		return nil, nil, &Refusal{Reason: RefuseBusy}
	}
	s.current = c
	s.mu.Unlock()
	link := c.attach()
	spawn("voice call", func() { c.run(callCtx) })
	return c, link, nil
}

func (s *Service) Resume(botID, callID string) (*Call, *Link, *Refusal) {
	s.mu.Lock()
	c := s.current
	s.mu.Unlock()
	if c == nil || callID == "" || c.ID != callID || c.BotID != botID {
		return nil, nil, &Refusal{Reason: RefuseGone}
	}
	link := c.attach()
	if link == nil {
		return nil, nil, &Refusal{Reason: RefuseGone}
	}
	return c, link, nil
}

func (s *Service) HangUp(botID string) {
	s.mu.Lock()
	c := s.current
	s.mu.Unlock()
	if c != nil && c.BotID == botID {
		c.End(EndHangup, "")
	}
}

func (s *Service) ActiveCall() (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	c := s.current
	s.mu.Unlock()
	if c == nil {
		return "", false
	}
	return c.BotID, true
}

func (s *Service) doubt(o Owner) {
	s.mu.Lock()
	s.unsure = &o
	s.mu.Unlock()
}

func (s *Service) Settle(ctx context.Context) bool { return s.settle(ctx) }

func (s *Service) settle(ctx context.Context) bool {
	s.mu.Lock()
	o := s.unsure
	s.mu.Unlock()
	if o == nil {
		return true
	}
	if !s.HangUpLeftover(ctx, *o) {
		return false
	}
	s.mu.Lock()
	if s.unsure == o {
		s.unsure = nil
	}
	s.mu.Unlock()
	return true
}

func (s *Service) release(c *Call) {
	s.mu.Lock()
	if s.current == c {
		s.current = nil
	}
	s.mu.Unlock()
}

func (s *Service) Shutdown(wait time.Duration) {
	s.mu.Lock()
	s.stopped = true
	c := s.current
	s.mu.Unlock()
	if c == nil {
		return
	}
	c.End(EndDaemon, "")
	select {
	case <-c.done:
	case <-time.After(wait):
		slog.Warn("voice call did not end before the daemon stopped", "call", c.ID, "bot", c.BotID)
	}
}

func (s *Service) HangUpLeftover(ctx context.Context, o Owner) (done bool) {
	bot, err := s.Bots.Bot(ctx, o.BotID)
	if err != nil {
		return false
	}
	if bot.RunID != o.RunID || !bot.Running {
		return true
	}
	shown, err := s.pressHangUp(ctx, o.BotID, o.RunID)
	return err == nil && !shown
}

func (s *Service) pressHangUp(ctx context.Context, botID, runID string) (shown bool, err error) {
	unlock, err := s.Bots.Lock(ctx, botID)
	if err != nil {
		return false, err
	}
	defer unlock()
	screen, err := s.Bots.Screen(ctx, botID, runID)
	if errors.Is(err, ErrOtherRun) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !readCall(screen).shown {
		return false, nil
	}
	return true, s.Bots.SendKeys(ctx, botID, runID, "ctrl+x", "h")
}

func (s *Service) isMeetingGuest(botID string) bool {
	guests, ok := s.Bots.(interface{ IsMeetingGuest(string) bool })
	return ok && guests.IsMeetingGuest(botID)
}

type MeetingReservation struct {
	svc         *Service
	cleanupHost string
	admitted    bool
}

func (r *MeetingReservation) admit(botID, host string) bool {
	if r.cleanupHost != "" {
		return host != "" && host != r.cleanupHost
	}
	if r.admitted || !r.svc.isMeetingGuest(botID) {
		return false
	}
	r.admitted = true
	return true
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

func (r *MeetingReservation) Cleanup(host string) {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	r.cleanupHost = host
	r.admitted = true
}

func (r *MeetingReservation) Release() {
	s := r.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.meeting == r {
		s.meeting = nil
	}
}
