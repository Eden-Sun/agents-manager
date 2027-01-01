package voicecall

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type View struct {
	Type       string `json:"type"`
	CallID     string `json:"call_id"`
	State      string `json:"state"`
	Muted      bool   `json:"muted"`
	Attention  bool   `json:"attention"`
	Greeting   string `json:"greeting,omitempty"`
	GreetingMS int64  `json:"greeting_ms,omitempty"`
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
	Stuck  bool   `json:"still_recording,omitempty"`
	Input  string `json:"input,omitempty"`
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

type ending struct {
	reason, detail string
	stuck          bool
	input          string
}

func refusedBy(err error) (ending, bool) {
	var no *Refusal
	if !errors.As(err, &no) {
		return ending{}, false
	}
	return ending{reason: no.Reason, detail: no.Detail}, true
}

type Call struct {
	ID    string
	BotID string

	runID        string
	s            *Service
	cancel       context.CancelFunc
	mic          *ring
	speaker      *ring
	endc         chan ending
	toolsBlocked bool
	typed        bool
	unseen       bool
	before       startEcho
	beforeEnded  string
	done         chan struct{}

	mu          sync.Mutex
	link        *Link
	lostAt      time.Time
	held        bool
	heldAt      time.Time
	awayAt      time.Time
	limitEnd    time.Time
	view        View
	phoneMuted  bool
	screenMuted bool
	over        bool
	rate        limiter
	limit       time.Duration
	redialling  bool
	switches    uint64
	deaf        bool
	asked       context.Context
	meeting     *MeetingCall
	replacing   bool
	endedAs     string
	intro       [][]byte
	introUntil  time.Time
	introDone   chan struct{}
	repeatUntil time.Time
	repeatFrom  time.Time
	cue         *cue
	cueLines    []*cueLine
	line        openingLine
	rule        languageRule
	notes       noteQueue
	hungUp      atomic.Bool
	played      bool
	timing      greetTiming
	result      string
	trace       trace
	talk        liveTalk
}

func (c *Call) attach() *Link {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attachLocked(time.Now())
}

func (c *Call) attachLocked(now time.Time) *Link {
	if c.over {
		return nil
	}
	l := &Link{Events: make(chan any, 32), Closed: make(chan struct{})}
	if old := c.link; old != nil {
		old.final = NewEnded(EndReplaced, "")
		close(old.Closed)
	}
	c.link, c.lostAt = l, time.Time{}
	c.clearMicLocked()
	c.speaker.clear()
	c.switches++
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
		c.link = nil
		c.clearMicLocked()
		c.detachedLocked(time.Now())
	}
}

func (c *Call) End(reason, detail string) {
	c.hungUp.Store(true)
	select {
	case c.endc <- ending{reason: reason, detail: detail}:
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
	if (c.held || !c.awayAt.IsZero()) && !c.confirmReturnLocked(now) {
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
	if !c.phoneMuted && !c.redialling && !c.deaf {
		c.mic.push(frame)
	}
	return true
}

func (c *Call) SpeakerReady() <-chan struct{} { return c.speaker.ready }

func (c *Call) Speaker() ([]byte, bool) { return c.speaker.pop() }

func (c *Call) SpeakerTagged() (frame []byte, line, ok bool) { return c.speaker.popTagged() }

func (c *Call) Mute(ctx context.Context, l *Link, on bool) {
	c.mu.Lock()
	if c.link != l {
		c.mu.Unlock()
		return
	}
	c.phoneMuted = on
	release := !on && c.screenMuted
	if on {
		c.clearMicLocked()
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
		c.link = nil
		c.clearMicLocked()
		c.detachedLocked(time.Now())
	}
}

func (c *Call) run(ctx context.Context) {
	started, end := time.Now(), ending{reason: EndAudioFailed}
	defer func() {
		c.finish(end)
		slog.Info("voice call ended", "call", c.ID, "bot", c.BotID, "reason", end.reason, "seconds", int(time.Since(started).Seconds()))
	}()
	end = c.live(ctx)
}

func (c *Call) finish(end ending) {
	c.cancel()
	c.mu.Lock()
	c.stopLineLocked()
	c.cutRuleLocked()
	c.mu.Unlock()
	c.logConnect()
	c.s.release(c)
	c.s.settleLater()
	c.mu.Lock()
	c.over = true
	c.endedAs = end.reason
	c.endCueLocked(CueCancelled)
	if l := c.link; l != nil {
		l.final = NewEnded(end.reason, end.detail)
		l.final.Stuck, l.final.Input = end.stuck, end.input
		close(l.Closed)
		c.link = nil
	}
	c.mu.Unlock()
	c.notes.flush()
	if c.s.Talk != nil {
		c.s.Talk.Ended(c.ID, time.Now())
	}
	close(c.done)
}

func (c *Call) live(ctx context.Context) (end ending) {
	bot, err := c.s.Bots.Bot(ctx, c.BotID)
	switch {
	case err != nil:
		return ending{reason: EndRefused, detail: err.Error()}
	case !bot.Supported:
		return ending{reason: RefuseNotSupported}
	case !bot.Running:
		return ending{reason: RefuseNotRunning}
	}
	proc, err := c.s.Bots.Process(ctx, c.BotID, bot.RunID)
	if no, ok := refusedBy(err); ok {
		return no
	}
	switch {
	case errors.Is(err, ErrOtherRun):
		return ending{reason: RefuseNotRunning}
	case err != nil:
		return ending{reason: EndRefused, detail: err.Error()}
	case !proc.Audio:
		return ending{reason: RefuseRestart}
	}
	if !c.s.settle(ctx) {
		return ending{reason: RefuseEnding}
	}
	c.trace.mark(stepChecks)
	c.mu.Lock()
	c.runID, c.toolsBlocked = bot.RunID, bot.Tools == ToolsBlocked || proc.Tools == ToolsBlocked
	if c.toolsBlocked {
		c.sendLocked(Notice{Type: "notice", Code: "tools_blocked"})
	}
	c.mu.Unlock()
	dev, early, err := c.open(ctx, proc.PID)
	if early != nil {
		return *early
	}
	if err != nil {
		if no, ok := refusedBy(err); ok {
			return no
		}
		if errors.Is(err, ErrAudioMissing) {
			return ending{reason: RefuseNoAudio}
		}
		slog.Warn("voice call: audio did not start", "call", c.ID, "error", err)
		return ending{reason: EndAudioFailed}
	}
	defer func() {
		dev.Close()
		if f, ok := dev.(faulty); ok {
			end.stuck, end.input = f.Stuck(), f.Input()
		}
	}()
	c.trace.mark(stepAudio)
	spawn("voice call microphone", func() { c.pumpMic(ctx, dev) })
	spawn("voice call speaker", func() { c.pumpSpeaker(ctx, dev) })
	if c.meeting != nil {
		heard := &heardTalk{}
		if screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID); err == nil {
			heard.next(readTalk(screen))
		}
		spawn("voice call screen", func() { c.followScreen(ctx, heard) })
	}
	c.prepareGreeting()
	c.prepareLanguage()
	var ok bool
	end, ok = c.dial(ctx, dev)
	c.connected(end, ok)
	if !ok {
		c.undial(end)
		return end
	}
	if c.s.Talk != nil {
		c.s.Talk.Started(ctx, c.BotID, c.runID, c.ID, time.Now())
	}
	if c.meeting != nil {
		var stop bool
		if end, stop = c.introduce(ctx, dev); stop {
			c.undial(end)
			return end
		}
		c.setRedialling(false, NoticeReady)
	} else {
		c.greet(ctx)
	}
	for end = c.watch(ctx, dev); end.reason == endRedial; end = c.watch(ctx, dev) {
		if end, ok = c.redial(ctx, dev, end.detail); !ok {
			return end
		}
	}
	if end.reason != EndBotStopped && end.reason != EndCallLost {
		c.leave()
	}
	return end
}

func (c *Call) open(ctx context.Context, pid int) (Device, *ending, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type opened struct {
		dev Device
		err error
	}
	got := make(chan opened, 1)
	spawn("voice call audio start", func() {
		out := opened{err: errors.New("the audio did not start")}
		defer func() { got <- out }()
		out.dev, out.err = c.s.Audio.Open(ctx, Owner{BotID: c.BotID, RunID: c.runID}, pid)
	})
	var early *ending
	t := time.NewTicker(c.s.Timing.Poll)
	defer t.Stop()
	for {
		select {
		case o := <-got:
			if early != nil && o.err == nil {
				o.dev.Close()
			}
			return o.dev, early, o.err
		case end := <-c.endc:
			if early == nil {
				early = &end
			}
			cancel()
		case <-t.C:
			if end, over := c.gone(time.Now()); over && early == nil {
				early = &end
				cancel()
			}
		}
	}
}

func (c *Call) switched() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.switches
}

func (c *Call) gone(now time.Time) (ending, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if end, over := c.overdueLocked(now); over {
		return end, true
	}
	if c.meeting != nil && !c.lostAt.IsZero() && now.Sub(c.lostAt) >= c.s.Timing.Rejoin {
		return ending{reason: EndPhoneLost}, true
	}
	return ending{}, false
}

func (c *Call) connected(end ending, ok bool) {
	result, later := end.reason, false
	if ok {
		result, later = "connected", c.line.frames != nil || c.rule.frames != nil
		c.trace.mark(stepListening)
	}
	c.mu.Lock()
	c.result = result
	if ok {
		c.timing.listenedAt = time.Now()
	}
	if later {
		c.timing.logTimer = time.AfterFunc(greetLogWait+time.Duration(len(c.line.frames))*frameTime, c.logConnect)
	}
	c.mu.Unlock()
	if !later {
		c.logConnect()
	}
}

func (c *Call) leave() {
	if !c.hangUp() {
		c.s.doubt(Owner{BotID: c.BotID, RunID: c.runID})
	}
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
		frame, ok := c.ruleFrame()
		if !ok {
			frame, ok = c.introFrame()
		}
		if !ok {
			frame, ok = c.cueFrame()
		}
		if !ok {
			if frame, ok = c.mic.pop(); ok {
				c.hearUser(frame)
			}
		}
		if !ok {
			frame = silence
		}
		if err := dev.WriteMic(frame); err != nil {
			c.End(deviceEnd(dev), "")
			return
		}
	}
}

func (c *Call) pumpSpeaker(ctx context.Context, dev Device) {
	for ctx.Err() == nil {
		frame, since := make([]byte, FrameBytes), c.switched()
		if err := dev.ReadSpeaker(frame); err != nil {
			c.End(deviceEnd(dev), "")
			return
		}
		c.botSound(frame, since)
	}
}

func (c *Call) dial(ctx context.Context, dev Device) (ending, bool) {
	for ready := time.Now().Add(c.s.Timing.Ready); ; {
		state, err := c.s.Bots.Composer(ctx, c.BotID, c.runID)
		if errors.Is(err, ErrOtherRun) || (err == nil && (state == "empty" || state == "draft" || state == "dialog")) || time.Now().After(ready) {
			break
		}
		if end, stop := c.pause(ctx, dev, c.s.Timing.Dial); stop {
			return end, false
		}
	}
	c.trace.mark(stepComposer)
	if end, ok := c.typeStart(ctx, dev); !ok {
		return end, false
	}
	c.trace.mark(stepTyped)
	seen, answer, hidden := "", "", time.Time{}
	deadline := time.Now().Add(c.s.Timing.Start)
	every := c.s.Timing.Dial
	if c.meeting == nil && c.s.Timing.Connect > 0 {
		every = c.s.Timing.Connect
	}
	var state string
	var unread error
	var next time.Time
	for time.Now().Before(deadline) {
		if end, stop := c.pause(ctx, dev, every); stop {
			c.unseen = seen == ""
			return end, false
		}
		screen, blocked, end, ok := c.look(ctx)
		if !ok {
			return end, false
		}
		if !c.trace.marked(stepOpened) {
			if used, err := dev.InUse(ctx); err == nil && used {
				c.trace.mark(stepOpened)
			}
		}
		if call := readCall(screen); call.shown {
			c.trace.mark(stepFooter)
			c.show(call)
			if call.state != StateConnecting {
				return ending{}, true
			}
			seen = call.text
			continue
		}
		if text := endedText(screen); text != "" && text != c.beforeEnded {
			return ending{reason: EndRefused, detail: text}, false
		}
		echo := startAnswer(screen)
		if answer = echo.answer; answer == startedText {
			answer = ""
		}
		if answer != "" && echo != c.before {
			return ending{reason: EndRefused, detail: answer}, false
		}
		fresh := !time.Now().Before(next)
		if fresh {
			next = time.Now().Add(c.s.Timing.Dial)
			state, unread = c.s.Bots.Composer(ctx, c.BotID, c.runID)
			if unread != nil || state != "unready" {
				hidden = time.Time{}
			} else if hidden.IsZero() {
				hidden = time.Now()
			}
		}
		if blocked || (unread == nil && state == "dialog") || (fresh && !hidden.IsZero() && time.Since(hidden) >= c.s.Timing.Hidden) {
			return ending{reason: EndScreenAsks}, false
		}
	}
	if seen == "" {
		seen = answer
	}
	return ending{reason: EndNoAnswer, detail: seen}, false
}

func (c *Call) typeStart(ctx context.Context, dev Device) (ending, bool) {
	refused := ending{reason: EndRefused}
	unlock, err := c.s.Bots.Lock(ctx, c.BotID)
	if err != nil {
		return refused, false
	}
	defer unlock()
	c.trace.mark(stepLock)
	state, err := c.s.Bots.Composer(ctx, c.BotID, c.runID)
	if errors.Is(err, ErrOtherRun) {
		return ending{reason: EndBotStopped}, false
	}
	if err != nil {
		return refused, false
	}
	switch state {
	case "empty":
	case "draft":
		return ending{reason: RefuseDraft}, false
	case "dialog":
		return ending{reason: RefuseDialog}, false
	default:
		return refused, false
	}
	if bot, err := c.s.Bots.Bot(ctx, c.BotID); err != nil || bot.RunID != c.runID {
		return ending{reason: EndBotStopped}, false
	} else if bot.Blocked {
		return ending{reason: RefuseDialog}, false
	}
	screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
	if err != nil {
		return refused, false
	}
	if readCall(screen).shown {
		return ending{reason: RefuseBusy}, false
	}
	if end, stop := c.stopped(ctx, dev); stop {
		return end, false
	}
	c.before, c.beforeEnded, c.typed = startAnswer(screen), endedText(screen), true
	if c.meeting == nil {
		c.talk.skip(screen, time.Now())
	}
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
		screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
		if err != nil || ctx.Err() != nil {
			return refused, false
		}
		if end, stop := c.stopped(ctx, dev); stop {
			return end, false
		}
		if composerHoldsStart(screen) {
			break
		}
		if time.Now().After(deadline) {
			return refused, false
		}
		sleep(ctx, c.s.Timing.Settle)
	}
	var late ending
	hungUp := false
	look := func() bool {
		if !hungUp {
			late, hungUp = c.stopped(ctx, dev)
		}
		return hungUp
	}
	if err := c.s.Bots.SendKeys(context.WithValue(ctx, lastLook{}, look), c.BotID, c.runID, "Enter"); errors.Is(err, ErrHungUp) {
		return late, false
	} else if err != nil {
		c.unseen = true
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

func (c *Call) look(ctx context.Context) (string, bool, ending, bool) {
	bot, err := c.s.Bots.Bot(ctx, c.BotID)
	if err != nil {
		return "", false, ending{}, true
	}
	if bot.RunID != c.runID || !bot.Running {
		return "", false, ending{reason: EndBotStopped}, false
	}
	c.mu.Lock()
	c.changeLocked(func(v *View) { v.Attention = bot.Blocked })
	c.mu.Unlock()
	screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
	if err != nil {
		return "", false, ending{}, true
	}
	return screen, bot.Blocked, ending{}, true
}

func (c *Call) show(call screenCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if call.shown {
		c.screenMuted = call.muted
		if c.rule.muting && !c.rule.spoke {
			call.state = StateListening
		}
		if call.state == StateSpeaking {
			c.trace.mark(stepSpeaking)
		}
	} else {
		call.state = StateUnknown
	}
	c.changeLocked(func(v *View) { v.State = call.state })
}

func (c *Call) pause(ctx context.Context, dev Device, wait time.Duration) (ending, bool) {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ending{reason: EndDaemon}, true
	case <-dev.Done():
		return ending{reason: deviceEnd(dev)}, true
	case end := <-c.endc:
		return end, true
	case <-t.C:
	}
	if end, over := c.gone(time.Now()); over {
		return end, true
	}
	return ending{}, false
}

func (c *Call) stopped(ctx context.Context, dev Device) (ending, bool) {
	if c.asked != nil && c.asked.Err() != nil {
		return ending{reason: EndHangup}, true
	}
	select {
	case <-ctx.Done():
		return ending{reason: EndDaemon}, true
	case <-dev.Done():
		return ending{reason: deviceEnd(dev)}, true
	case end := <-c.endc:
		return end, true
	default:
		return ending{}, false
	}
}

func (c *Call) watch(ctx context.Context, dev Device) ending {
	started := time.Now()
	deadline := started.Add(c.limit)
	if c.limit > 0 {
		c.mu.Lock()
		c.limitEnd = deadline
		c.mu.Unlock()
	}
	warned, missing := false, 0
	for {
		if end, stop := c.pause(ctx, dev, c.s.Timing.Poll); stop {
			return end
		}
		left := time.Until(deadline)
		if c.limit > 0 && left <= 0 {
			return ending{reason: EndTimeout}
		}
		if c.limit > 0 && !warned && left <= c.s.Timing.Warn {
			warned = true
			c.mu.Lock()
			c.sendLocked(Notice{Type: "notice", Code: "ending_soon", Seconds: int(left.Round(time.Second).Seconds())})
			c.mu.Unlock()
		}
		at := time.Now()
		screen, _, end, ok := c.look(ctx)
		if !ok {
			return end
		}
		c.caption(screen, at)
		call := readCall(screen)
		if call.shown {
			missing = 0
			c.show(call)
		}
		c.readUser(screen)
		c.logLate()
		c.greetLater(ctx)
		if call.shown {
			continue
		}
		if missing++; missing < c.s.Timing.LostChecks {
			continue
		}
		c.show(call)
		if used, err := dev.InUse(ctx); err == nil && !used {
			return c.lost(endedText(screen), time.Since(started))
		}
	}
}

func (c *Call) hangUp() (gone bool) {
	ctx, cancel := context.WithTimeout(context.Background(), c.s.Timing.HangUp)
	defer cancel()
	if c.unseen {
		c.awaitCall(ctx)
	}
	pressed := false
	for ctx.Err() == nil {
		shown, err := c.s.pressHangUpOnce(ctx, c.BotID, c.runID, pressed)
		if err != nil {
			break
		}
		if !shown {
			return true
		}
		pressed = true
		sleep(ctx, c.s.Timing.Poll)
	}
	slog.Warn("voice call: the call could not be seen to end on the bot's screen; its audio stops and the next call checks again", "call", c.ID, "bot", c.BotID)
	return false
}

func (c *Call) awaitCall(ctx context.Context) {
	for ; ctx.Err() == nil; sleep(ctx, c.s.Timing.Dial) {
		screen, err := c.s.Bots.Screen(ctx, c.BotID, c.runID)
		if errors.Is(err, ErrOtherRun) {
			return
		}
		if err != nil {
			continue
		}
		ended, echo := endedText(screen), startAnswer(screen)
		refused := echo.answer != "" && echo.answer != startedText && echo != c.before
		if readCall(screen).shown || refused || (ended != "" && ended != c.beforeEnded) {
			return
		}
	}
}

func (s *Service) pressHangUpOnce(ctx context.Context, botID, runID string, pressed bool) (bool, error) {
	if !pressed {
		return s.pressHangUp(ctx, botID, runID, nil)
	}
	screen, err := s.Bots.Screen(ctx, botID, runID)
	if errors.Is(err, ErrOtherRun) {
		return false, nil
	}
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
