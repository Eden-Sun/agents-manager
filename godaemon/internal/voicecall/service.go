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
	EndHoldExpired = "hold_expired"

	RefuseBusy            = "call_busy"
	RefuseAttached        = "call_attached"
	RefuseNotRunning      = "bot_not_running"
	RefuseDialog          = "bot_dialog"
	RefuseDraft           = "bot_draft"
	RefuseNotSupported    = "bot_not_supported"
	RefuseNoAudio         = "audio_missing"
	RefuseGone            = "call_gone"
	RefuseRestart         = "bot_needs_restart"
	RefuseEnding          = "call_ending"
	RefuseConfirm         = "confirmation_required"
	NoticeHoldUnsupported = "hold_unsupported"
)

var (
	ErrOtherRun = errors.New("voicecall: the bot is on another run")
	errNotOurs  = errors.New("voicecall: another call has begun")
	ErrHungUp   = errors.New("voicecall: hung up before the call was started")
)

const settledAfter = 2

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
	Connect    time.Duration
	Line       time.Duration
	Hidden     time.Duration
	Echo       time.Duration
	Ready      time.Duration
	Settle     time.Duration
	Talk       time.Duration
	Start      time.Duration
	Rejoin     time.Duration
	Hold       time.Duration
	Reconnect  time.Duration
	Limit      time.Duration
	Warn       time.Duration
	HangUp     time.Duration
	Redial     time.Duration
	Lasting    time.Duration
	Retry      time.Duration
	RetryFor   time.Duration
	LostChecks int
}

func DefaultTiming() Timing {
	return Timing{
		Poll: 400 * time.Millisecond, Dial: 100 * time.Millisecond, Connect: 50 * time.Millisecond, Line: 3 * time.Second, Hidden: 1200 * time.Millisecond,
		Echo: 2 * time.Second, Ready: 3 * time.Second, Settle: 50 * time.Millisecond, Talk: 150 * time.Millisecond, Start: 20 * time.Second,
		Rejoin: 10 * time.Second, Hold: 10 * time.Minute, Reconnect: time.Minute, Limit: 30 * time.Minute, Warn: time.Minute, HangUp: 3 * time.Second, LostChecks: 3,
		Redial: 2 * time.Second, Lasting: time.Minute, Retry: 5 * time.Second, RetryFor: 2 * time.Minute,
	}
}

type Service struct {
	Bots     Bots
	Audio    Audio
	Talk     Talk
	Greeting func() [][]byte
	Hint     func() [][]byte
	NewID    func() string
	Timing   Timing

	records    *ALSA
	host       string
	local      bool
	recovering chan struct{}
	mu         sync.Mutex
	current    *Call
	meeting    *MeetingReservation
	unsure     *doubted
	stopped    bool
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
	return s.start(ctx, botID, nil, nil)
}

func (s *Service) start(ctx context.Context, botID string, slot *MeetingReservation, meeting *MeetingCall) (*Call, *Link, *Refusal) {
	if s.recovering != nil {
		select {
		case <-s.recovering:
		case <-ctx.Done():
			return nil, nil, &Refusal{Reason: RefuseEnding}
		case <-time.After(s.Timing.Start):
			return nil, nil, &Refusal{Reason: RefuseEnding}
		}
	}
	if !s.Audio.Ready(botID) {
		return nil, nil, &Refusal{Reason: RefuseNoAudio}
	}
	callCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c := &Call{
		ID: s.NewID(), BotID: botID, s: s, cancel: cancel,
		mic: newRing(), speaker: newRing(), endc: make(chan ending, 1), done: make(chan struct{}),
		view: View{Type: "state", State: StateConnecting},
	}
	if meeting == nil {
		c.limit = s.Timing.Limit
	} else {
		c.meeting, c.redialling, c.deaf, c.asked = meeting, true, true, ctx
	}
	c.trace.start = time.Now()
	c.view.CallID = c.ID
	for {
		s.mu.Lock()
		prev := s.current
		if s.stopped || s.meeting != slot || slot != nil && slot.admitted || prev != nil && (meeting != nil || slot != nil) {
			s.mu.Unlock()
			cancel()
			return nil, nil, &Refusal{Reason: RefuseBusy}
		}
		if prev == nil {
			s.current = c
			if slot != nil {
				slot.admitted = true
			}
			s.mu.Unlock()
			break
		}
		s.mu.Unlock()
		if no := s.awaitReplaced(ctx, prev); no != nil {
			cancel()
			return nil, nil, no
		}
	}
	link := c.attach()
	if meeting != nil {
		context.AfterFunc(ctx, func() { c.End(EndHangup, "") })
	}
	spawn("voice call", func() { c.run(callCtx) })
	return c, link, nil
}

func (s *Service) Resume(botID, callID string, confirm bool) (*Call, *Link, *Refusal) {
	s.mu.Lock()
	c := s.current
	s.mu.Unlock()
	if c == nil || callID == "" || c.ID != callID || c.BotID != botID {
		return nil, nil, &Refusal{Reason: RefuseGone}
	}
	if c.meeting != nil {
		return nil, nil, &Refusal{Reason: RefuseBusy}
	}
	link, no := c.reattach(time.Now(), confirm)
	if no != nil {
		if no.Reason == EndHoldExpired {
			c.End(EndHoldExpired, "")
		}
		return nil, nil, no
	}
	return c, link, nil
}

func (s *Service) HangUpCall(botID, callID string) bool {
	s.mu.Lock()
	c := s.current
	s.mu.Unlock()
	if c == nil || callID == "" || c.ID != callID || c.BotID != botID || c.meeting != nil {
		return false
	}
	c.End(EndHangup, "")
	return true
}

func (s *Service) HoldStatus(botID, callID string) (HoldState, bool) {
	s.mu.Lock()
	c := s.current
	s.mu.Unlock()
	if c == nil || callID == "" || c.ID != callID || c.BotID != botID || c.meeting != nil {
		return HoldState{}, false
	}
	return c.holdState(time.Now()), true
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

type doubted struct {
	Owner
	Host        string `json:"host,omitempty"`
	retrying    bool
	Until       time.Time `json:"until"`
	SeenWithout bool      `json:"seen_without,omitempty"`
}

func (s *Service) doubt(o Owner) {
	s.mu.Lock()
	if s.unsure == nil || s.unsure.Owner != o {
		s.unsure = &doubted{Owner: o, Host: s.host, Until: time.Now().Add(s.Timing.RetryFor)}
		s.savePending()
	}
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
	allowed := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.stopped && s.unsure == o && !o.SeenWithout
	}
	if !s.hangUpLeftover(ctx, o.Owner, allowed) {
		return false
	}
	s.mu.Lock()
	if s.unsure == o {
		s.clearPending()
		s.unsure = nil
	}
	s.mu.Unlock()
	return true
}

func (s *Service) settleLater() { s.retryHangUp(0) }

func (s *Service) retryHangUp(fastRetries int) {
	s.mu.Lock()
	o := s.unsure
	if s.stopped || o == nil || o.retrying || s.Timing.Retry <= 0 {
		s.mu.Unlock()
		return
	}
	o.retrying = true
	s.mu.Unlock()
	waiting := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.stopped && s.current == nil && s.unsure == o && !o.SeenWithout
	}
	stays := func(inTime bool) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		o.retrying = inTime && !s.stopped && s.current == nil && s.unsure == o
		if !inTime && !s.stopped && s.unsure == o {
			s.clearPending()
			slog.Warn("voice call: not seen to end within the time; the next call checks again", "bot", o.BotID)
		}
		return o.retrying
	}
	settled := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.unsure == o {
			s.clearPending()
			s.unsure = nil
		}
	}
	spawn("voice call settle", func() {
		without := 0
		for {
			delay := s.Timing.Retry
			if fastRetries > 0 {
				delay = min(delay, 2*time.Second)
				fastRetries--
			}
			time.Sleep(min(delay, time.Until(o.Until)))
			if !stays(time.Now().Before(o.Until)) {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), min(s.Timing.HangUp, time.Until(o.Until)))
			bot, err := s.Bots.Bot(ctx, o.BotID)
			gone, shown := err == nil && (bot.RunID != o.RunID || !bot.Running), false
			if err == nil && !gone {
				shown, err = s.pressHangUp(ctx, o.BotID, o.RunID, waiting)
			}
			cancel()
			if without++; err != nil || shown {
				without = 0
			}
			if without > 0 && !o.SeenWithout {
				s.mu.Lock()
				o.SeenWithout = true
				if !s.stopped && s.unsure == o {
					s.savePending()
				}
				s.mu.Unlock()
			}
			if gone || without == settledAfter {
				settled()
				slog.Info("voice call: a call that was not seen to end is closed now", "bot", o.BotID, "bot_gone", gone)
				return
			}
		}
	})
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
	return s.hangUpLeftover(ctx, o, nil)
}

func (s *Service) hangUpLeftover(ctx context.Context, o Owner, allowed func() bool) bool {
	bot, err := s.Bots.Bot(ctx, o.BotID)
	if err != nil {
		return false
	}
	if bot.RunID != o.RunID || !bot.Running {
		return true
	}
	shown, err := s.pressHangUp(ctx, o.BotID, o.RunID, allowed)
	return err == nil && !shown
}

func (s *Service) pressHangUp(ctx context.Context, botID, runID string, allowed func() bool) (shown bool, err error) {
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
	if allowed != nil && !allowed() {
		return true, errNotOurs
	}
	return true, s.Bots.SendKeys(ctx, botID, runID, "ctrl+x", "h")
}
