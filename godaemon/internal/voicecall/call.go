package voicecall

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type View struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	State     string `json:"state"`
	Muted     bool   `json:"muted"`
	Attention bool   `json:"attention"`
	Mode      string `json:"mode"`
}

type Notice struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Seconds int    `json:"seconds,omitempty"`
}

type Ended struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

func NewEnded(reason, detail string) Ended {
	return Ended{Type: "ended", Reason: reason, Detail: detail}
}

type Link struct {
	Events chan any
	Closed chan struct{}
	final  Ended
}

func (l *Link) Final() Ended { return l.final }

type ending struct{ reason, detail string }

type Call struct {
	ID       string
	BotID    string
	stopJobs uint32

	runID        string
	s            *Service
	cancel       context.CancelFunc
	mic          *ring
	speaker      *ring
	endc         chan ending
	toolsBlocked bool
	mode         string
	badModes     int
	modeAway     time.Time
	done         chan struct{}

	mu          sync.Mutex
	link        *Link
	lostAt      time.Time
	view        View
	phoneMuted  bool
	screenMuted bool
	over        bool
	rate        limiter
}

func (c *Call) attach() *Link {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over {
		return nil
	}
	l := &Link{Events: make(chan any, 32), Closed: make(chan struct{})}
	if old := c.link; old != nil {
		old.final = NewEnded(EndReplaced, "")
		close(old.Closed)
	}
	c.link, c.lostAt = l, time.Time{}
	c.mic.clear()
	c.speaker.clear()
	l.Events <- c.view
	if c.toolsBlocked {
		l.Events <- Notice{Type: "notice", Code: "tools_blocked"}
	}
	return l
}

func (c *Call) Detach(l *Link) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.link == l {
		c.link, c.lostAt = nil, time.Now()
		c.mic.clear()
	}
}

func (c *Call) End(reason, detail string) {
	select {
	case c.endc <- ending{reason, detail}:
	default:
	}
}

func (c *Call) EndFrom(l *Link, reason string) {
	c.mu.Lock()
	own := c.link == l
	c.mu.Unlock()
	if own {
		c.End(reason, "")
	}
}

func (c *Call) Mic(l *Link, frame []byte, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.link != l {
		return true
	}
	if len(frame) != FrameBytes {
		slog.Warn("voice call: bad audio", "call", c.ID, "bot", c.BotID, "cause", "wrong_frame_size", "bytes", len(frame), "expected", FrameBytes)
		return false
	}
	if !c.rate.allow(now) {
		slog.Warn("voice call: bad audio", "call", c.ID, "bot", c.BotID, "cause", "too_many_frames")
		return false
	}
	if !c.phoneMuted {
		c.mic.push(frame)
	}
	return true
}

func (c *Call) SpeakerReady() <-chan struct{} { return c.speaker.ready }

func (c *Call) Speaker() ([]byte, bool) { return c.speaker.pop() }

func (c *Call) Mute(ctx context.Context, l *Link, on bool) {
	c.mu.Lock()
	if c.link != l {
		c.mu.Unlock()
		return
	}
	c.phoneMuted = on
	release := !on && c.screenMuted
	if on {
		c.mic.clear()
	}
	c.changeLocked(func(v *View) {})
	c.mu.Unlock()
	if release {
		if err := c.unmuteScreen(ctx); err != nil {
			slog.Warn("voice call: could not unmute on the bot screen", "call", c.ID, "error", err)
		}
	}
}

func (c *Call) unmuteScreen(ctx context.Context) error {
	unlock, err := c.s.Bots.Lock(ctx, c.BotID)
	if err != nil {
		return err
	}
	defer unlock()
	screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
	if err != nil || !readCall(screen).muted {
		return err
	}
	return c.s.Bots.SendKeys(ctx, c.BotID, c.runID, "ctrl+x", "m")
}

func (c *Call) changeLocked(edit func(*View)) {
	next := c.view
	edit(&next)
	next.Muted = c.phoneMuted || c.screenMuted
	if next == c.view {
		return
	}
	c.view = next
	c.sendLocked(next)
}

func (c *Call) sendLocked(event any) {
	if c.link == nil {
		return
	}
	select {
	case c.link.Events <- event:
	default:
		c.link.final = NewEnded(EndPhoneLost, "")
		close(c.link.Closed)
		c.link, c.lostAt = nil, time.Now()
		c.mic.clear()
	}
}

func (c *Call) run(ctx context.Context) {
	started, end := time.Now(), ending{EndAudioFailed, ""}
	defer func() {
		c.finish(end)
		slog.Info("voice call ended", "call", c.ID, "bot", c.BotID, "reason", end.reason, "seconds", int(time.Since(started).Seconds()))
	}()
	end = c.live(ctx)
}

func (c *Call) finish(end ending) {
	c.cancel()
	c.s.release(c)
	c.mu.Lock()
	c.over = true
	if l := c.link; l != nil {
		l.final = NewEnded(end.reason, end.detail)
		close(l.Closed)
		c.link = nil
	}
	c.mu.Unlock()
	close(c.done)
}

func (c *Call) live(ctx context.Context) ending {
	runID, no := c.s.Phone.Enter(ctx, c.BotID, c.stopJobs)
	if no != nil {
		return ending{no.Reason, no.Detail}
	}
	defer c.s.Phone.Exit(c.BotID)
	bot, err := c.s.Bots.Bot(ctx, c.BotID)
	c.mu.Lock()
	c.runID, c.toolsBlocked = runID, err == nil && bot.Tools == ToolsBlocked
	c.changeLocked(func(v *View) { v.State = StateConnecting })
	if c.toolsBlocked {
		c.sendLocked(Notice{Type: "notice", Code: "tools_blocked"})
	}
	c.mu.Unlock()
	dev, err := c.s.Audio.Open(ctx, Owner{BotID: c.BotID, RunID: c.runID})
	if err != nil {
		if errors.Is(err, ErrAudioMissing) {
			return ending{RefuseNoAudio, ""}
		}
		slog.Warn("voice call: audio did not start", "call", c.ID, "error", err)
		return ending{EndAudioFailed, ""}
	}
	defer dev.Close()
	spawn("voice call microphone", func() { c.pumpMic(ctx, dev) })
	spawn("voice call speaker", func() { c.pumpSpeaker(ctx, dev) })
	if end, ok := c.dial(ctx, dev); !ok {
		if end.reason != RefuseBusy {
			c.hangUp()
			c.untypeStart()
		}
		return end
	}
	end := c.watch(ctx, dev)
	if end.reason != EndBotStopped && end.reason != EndCallLost {
		c.hangUp()
	}
	return end
}

func (c *Call) pumpMic(ctx context.Context, dev Device) {
	silence := make([]byte, FrameBytes)
	t := time.NewTicker(frameTime)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-dev.Done():
			return
		case <-t.C:
		}
		frame, ok := c.mic.pop()
		if !ok {
			frame = silence
		}
		if err := dev.WriteMic(frame); err != nil {
			c.End(EndAudioFailed, "")
			return
		}
	}
}

func (c *Call) pumpSpeaker(ctx context.Context, dev Device) {
	for ctx.Err() == nil {
		frame := make([]byte, FrameBytes)
		if err := dev.ReadSpeaker(frame); err != nil {
			c.End(EndAudioFailed, "")
			return
		}
		c.speaker.push(frame)
	}
}

func (c *Call) dial(ctx context.Context, dev Device) (ending, bool) {
	for ready := time.Now().Add(c.s.Timing.Ready); ; {
		if end, stop := c.pause(ctx, dev); stop {
			return end, false
		}
		state, err := c.s.Bots.Composer(ctx, c.BotID, c.runID)
		if errors.Is(err, ErrOtherRun) || (err == nil && (state == "draft" || state == "dialog")) || time.Now().After(ready) {
			break
		}
		if err == nil && state == "empty" {
			if screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID); err == nil && readMode(screen) != "" {
				break
			}
		}
	}
	if end, ok := c.typeStart(ctx); !ok {
		return end, false
	}
	deadline := time.Now().Add(c.s.Timing.Start)
	for time.Now().Before(deadline) {
		if end, stop := c.pause(ctx, dev); stop {
			return end, false
		}
		screen, end, ok := c.look(ctx)
		if !ok {
			return end, false
		}
		if c.modeLeft(screen) {
			return ending{RefuseMode, ""}, false
		}
		if call := readCall(screen); call.shown {
			c.show(call)
			if call.state != StateConnecting {
				return ending{}, true
			}
			continue
		}
		if text := endedText(screen); text != "" {
			return ending{EndRefused, text}, false
		}
		if answer := startAnswer(screen); answer != "" && answer != startedText {
			return ending{EndRefused, answer}, false
		}
	}
	return ending{EndRefused, ""}, false
}

func (c *Call) typeStart(ctx context.Context) (ending, bool) {
	refused := ending{EndRefused, ""}
	unlock, err := c.s.Bots.Lock(ctx, c.BotID)
	if err != nil {
		return refused, false
	}
	defer unlock()
	state, err := c.s.Bots.Composer(ctx, c.BotID, c.runID)
	if errors.Is(err, ErrOtherRun) {
		return ending{EndBotStopped, ""}, false
	}
	if err != nil {
		return refused, false
	}
	switch state {
	case "empty":
	case "draft":
		return ending{RefuseDraft, ""}, false
	case "dialog":
		return ending{RefuseDialog, ""}, false
	default:
		return refused, false
	}
	if bot, err := c.s.Bots.Bot(ctx, c.BotID); err != nil || bot.RunID != c.runID {
		return ending{EndBotStopped, ""}, false
	} else if bot.Blocked {
		return ending{RefuseDialog, ""}, false
	}
	if screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID); err != nil {
		return refused, false
	} else if readCall(screen).shown {
		return ending{RefuseBusy, ""}, false
	} else if readMode(screen) != ModeManual {
		return ending{RefuseMode, ""}, false
	}
	c.mode = ModeManual
	sent := false
	defer func() {
		if !sent {
			c.clearStart(c.s.Timing.Echo)
		}
	}()
	if err := c.s.Bots.SendText(ctx, c.BotID, c.runID, startCommand); err != nil {
		return refused, false
	}
	deadline := time.Now().Add(c.s.Timing.Echo)
	for {
		sleep(ctx, c.s.Timing.Settle)
		screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
		if err != nil || ctx.Err() != nil {
			return refused, false
		}
		if composerHoldsStart(screen) {
			break
		}
		if time.Now().After(deadline) {
			return refused, false
		}
	}
	if err := c.s.Bots.SendKeys(ctx, c.BotID, c.runID, "Enter"); err != nil {
		return refused, false
	}
	sent = true
	return ending{}, true
}

func (c *Call) clearStart(wait time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), wait+c.s.Timing.HangUp)
	defer cancel()
	for deadline := time.Now().Add(wait); ctx.Err() == nil; sleep(ctx, c.s.Timing.Settle) {
		screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
		if errors.Is(err, ErrOtherRun) {
			return
		}
		if err == nil && composerHoldsStart(screen) {
			if err := c.s.Bots.SendKeys(ctx, c.BotID, c.runID, "ctrl+u"); err != nil {
				slog.Warn("voice call: the typed command could not be cleared", "call", c.ID, "error", err)
			}
			return
		}
		if !time.Now().Before(deadline) {
			return
		}
	}
}

func (c *Call) untypeStart() {
	ctx, cancel := context.WithTimeout(context.Background(), c.s.Timing.HangUp)
	defer cancel()
	unlock, err := c.s.Bots.Lock(ctx, c.BotID)
	if err != nil {
		return
	}
	defer unlock()
	c.clearStart(0)
}

func (c *Call) look(ctx context.Context) (string, ending, bool) {
	bot, err := c.s.Bots.Bot(ctx, c.BotID)
	if err != nil {
		return "", ending{}, true
	}
	if bot.RunID != c.runID || !bot.Running {
		return "", ending{EndBotStopped, ""}, false
	}
	c.mu.Lock()
	c.changeLocked(func(v *View) { v.Attention = bot.Blocked })
	c.mu.Unlock()
	screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
	if err != nil {
		return "", ending{}, true
	}
	return screen, ending{}, true
}

func (c *Call) showMode() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.changeLocked(func(v *View) { v.Mode = c.mode })
}

func (c *Call) modeLeft(screen string) bool {
	defer c.showMode()
	mode := readMode(screen)
	if mode == "" && c.s.Asks != nil && c.s.Asks(screen) {
		mode = c.mode
	}
	switch mode {
	case ModeManual, ModeAuto:
		c.mode, c.badModes, c.modeAway = mode, 0, time.Time{}
		return false
	case ModeEdits, ModePlan:
		c.mode = mode
	case "":
	default:
		c.mode = mode
		if c.badModes++; c.badModes >= modeChecks {
			return true
		}
	}
	if c.modeAway.IsZero() {
		c.modeAway = time.Now()
	}
	return time.Since(c.modeAway) >= c.s.Timing.Mode
}

func (c *Call) show(call screenCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if call.shown {
		c.screenMuted = call.muted
	} else {
		call.state = StateUnknown
	}
	c.changeLocked(func(v *View) { v.State = call.state })
}

func (c *Call) pause(ctx context.Context, dev Device) (ending, bool) {
	t := time.NewTimer(c.s.Timing.Poll)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ending{EndDaemon, ""}, true
	case <-dev.Done():
		return ending{EndAudioFailed, ""}, true
	case end := <-c.endc:
		return end, true
	case <-t.C:
	}
	c.mu.Lock()
	lost := !c.lostAt.IsZero() && time.Since(c.lostAt) >= c.s.Timing.Rejoin
	c.mu.Unlock()
	if lost {
		return ending{EndPhoneLost, ""}, true
	}
	return ending{}, false
}

func (c *Call) watch(ctx context.Context, dev Device) ending {
	deadline := time.Now().Add(c.s.Timing.Limit)
	warned, missing := false, 0
	for {
		if end, stop := c.pause(ctx, dev); stop {
			return end
		}
		left := time.Until(deadline)
		if left <= 0 {
			return ending{EndTimeout, ""}
		}
		if !warned && left <= c.s.Timing.Warn {
			warned = true
			c.mu.Lock()
			c.sendLocked(Notice{Type: "notice", Code: "ending_soon", Seconds: int(left.Round(time.Second).Seconds())})
			c.mu.Unlock()
		}
		screen, end, ok := c.look(ctx)
		if !ok {
			return end
		}
		if c.modeLeft(screen) {
			return ending{RefuseMode, ""}
		}
		call := readCall(screen)
		if call.shown {
			missing = 0
			c.show(call)
			continue
		}
		if missing++; missing < c.s.Timing.LostChecks {
			continue
		}
		c.show(call)
		if used, err := dev.InUse(ctx); err == nil && !used {
			return ending{EndCallLost, endedText(screen)}
		}
	}
}

func (c *Call) hangUp() {
	ctx, cancel := context.WithTimeout(context.Background(), c.s.Timing.HangUp)
	defer cancel()
	pressed := false
	for ctx.Err() == nil {
		shown, err := c.s.pressHangUpOnce(ctx, c.BotID, c.runID, pressed)
		if err != nil || !shown {
			return
		}
		pressed = true
		sleep(ctx, c.s.Timing.Poll)
	}
	slog.Warn("voice call: the call still shows after hanging up; stopping its audio", "call", c.ID, "bot", c.BotID)
}

func (s *Service) pressHangUpOnce(ctx context.Context, botID, runID string, pressed bool) (bool, error) {
	if !pressed {
		return s.pressHangUp(ctx, botID, runID)
	}
	screen, err := s.Bots.Screen(ctx, botID, runID)
	if err != nil {
		return false, err
	}
	return readCall(screen).shown, nil
}

func spawn(task string, run func()) {
	go func() {
		defer gosafe.Recover(task)
		run()
	}()
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
