package voicecall

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const (
	GreetPending = "pending"
	GreetSent    = "sent"
	GreetSkipped = "skipped"

	greetLogWait = 11 * time.Second

	botSoundPeak = 200

	NoticeLineStart = "line_start"
	NoticeLineEnd   = "line_end"
)

type Liner interface {
	Lined(callID, text string, at time.Time)
}

type Cuer interface {
	Cued(callID string, from, to time.Time, userAt func() time.Time)
}

type micProver interface {
	WriteMicProven(frame []byte) (bool, error)
}

type openingLine struct {
	frames  [][]byte
	next    int
	over    bool
	started bool
}

func (o *openingLine) label() string {
	switch {
	case len(o.frames) == 0:
		return ""
	case 2*o.next >= len(o.frames):
		return GreetSent
	case o.over:
		return GreetSkipped
	}
	return GreetPending
}

type greetTiming struct {
	listenedAt time.Time
	botHeard   bool
	botLogged  bool
	first      time.Time
	logDue     bool
	logTimer   *time.Timer
}

func (c *Call) syncGreetingLocked() {
	if label := c.line.label(); label != c.view.Greeting {
		c.changeLocked(func(v *View) { v.Greeting = label })
	}
}

func (c *Call) stopLineLocked() {
	c.line.over = true
	c.gate.cancel()
	c.drop.end(dropStopped, time.Now())
	c.later = heldSound{}
	c.syncGreetingLocked()
}

func (c *Call) prepareGreeting() {
	if c.meeting != nil || c.s.Greeting == nil {
		c.mu.Lock()
		c.gate.cancel()
		c.mu.Unlock()
		return
	}
	frames := c.s.Greeting()
	var hint [][]byte
	if c.s.Hint != nil {
		hint = c.s.Hint()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.line.frames = frames
	c.gate.load(hint)
	c.changeLocked(func(v *View) { v.GreetingMS = (time.Duration(len(frames)) * frameTime).Milliseconds() })
	c.syncGreetingLocked()
}

func (c *Call) greet(ctx context.Context) {
	c.mu.Lock()
	if c.line.started {
		c.mu.Unlock()
		return
	}
	link := c.link
	can := len(c.line.frames) > 0 && !c.line.over && link != nil && !c.held && c.awayAt.IsZero() && !c.timing.botHeard
	start := can && c.view.State == StateListening
	wait := can && !start && time.Since(c.timing.listenedAt) < c.s.Timing.Line
	if start {
		c.line.started = true
		c.gate.start(time.Now())
	} else if !wait {
		c.stopLineLocked()
	}
	c.mu.Unlock()
	switch {
	case start:
		spawn("voice call opening line", func() { c.playLine(ctx, link) })
	case !wait:
		c.logConnect()
	}
}

func (c *Call) greetLater(ctx context.Context) {
	c.mu.Lock()
	waiting := c.meeting == nil && !c.line.started && !c.line.over
	c.mu.Unlock()
	if waiting {
		c.greet(ctx)
	}
}

func (c *Call) playLine(ctx context.Context, link *Link) {
	t := time.NewTicker(frameTime)
	defer t.Stop()
	var from time.Time
	recorded := false
	for {
		c.mu.Lock()
		gone := c.link != link || c.held || c.hungUp.Load() || ctx.Err() != nil
		if c.line.over {
			more := c.playHeldLocked(gone, time.Now())
			c.mu.Unlock()
			if !more {
				return
			}
			select {
			case <-ctx.Done():
			case <-t.C:
			}
			continue
		}
		if gone {
			c.stopLineLocked()
			c.mu.Unlock()
			return
		}
		if c.line.next == 0 {
			from = time.Now()
			c.trace.mark(stepLineStart)
		}
		c.speaker.pushLine(c.line.frames[c.line.next])
		c.line.next++
		if c.line.next == len(c.line.frames) {
			c.line.over = true
			c.trace.mark(stepLineEnd)
		}
		c.syncGreetingLocked()
		if l, ok := c.s.Talk.(Liner); ok && c.line.label() == GreetSent && !recorded {
			recorded = true
			c.notes.add(func() { l.Lined(c.ID, introline.Opening, from) })
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

func (c *Call) writeMic(dev Device, frame []byte) error {
	c.mu.Lock()
	mixed, cued := c.gate.mix(frame, time.Now())
	c.mu.Unlock()
	if !cued {
		return dev.WriteMic(mixed)
	}
	proven := false
	var err error
	if p, ok := dev.(micProver); ok {
		proven, err = p.WriteMicProven(mixed)
	} else {
		err = dev.WriteMic(mixed)
	}
	if err != nil {
		return err
	}
	c.cueWritten(proven)
	return nil
}

func (c *Call) cueWritten(proven bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if proven && c.gate.proven == 0 {
		c.timing.first = now
	}
	complete := c.gate.wrote(proven)
	from := c.timing.first
	if complete && !c.gate.spokenBefore(from) {
		c.drop.arm(now, c.gate.room.clear)
	}
	if t, ok := c.s.Talk.(Cuer); ok && complete {
		c.notes.add(func() { t.Cued(c.ID, from, now.Add(frameTime), c.userNearCue) })
	}
}

func (c *Call) userNearCue() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gate.spokenBefore(c.timing.first) {
		return c.gate.before
	}
	return c.gate.after
}

func (c *Call) userVoiceLocked(frame []byte, now time.Time) {
	if c.gate.heard(frame, now) {
		c.drop.end(dropUser, now)
	}
}

func (c *Call) botSound(frame []byte) {
	audible := framePeak(frame) >= botSoundPeak
	c.mu.Lock()
	if c.drop.take(audible, time.Now()) {
		if !c.linePlayingLocked() {
			clear(frame)
			c.speaker.push(frame)
		}
		c.mu.Unlock()
		return
	}
	held := c.holdBackLocked(frame, audible)
	if !audible {
		if !held && !c.linePlayingLocked() {
			c.speaker.push(frame)
		}
		c.mu.Unlock()
		return
	}
	if !c.timing.botHeard {
		c.timing.botHeard = true
		if !held {
			c.stopLineLocked()
		}
	}
	first := !c.timing.botLogged && !c.timing.listenedAt.IsZero()
	if first {
		c.timing.botLogged = true
		c.trace.mark(stepBotSound)
		c.timing.logDue = c.line.next > 0
	}
	if !held {
		c.speaker.push(frame)
	}
	c.mu.Unlock()
}

func (c *Call) linePlayingLocked() bool { return c.line.next > 0 && !c.line.over }

func (c *Call) logLate() {
	c.mu.Lock()
	due := c.timing.logDue && !c.linePlayingLocked()
	c.mu.Unlock()
	if due {
		c.logConnect()
	}
}

func (c *Call) logConnect() {
	c.mu.Lock()
	result := c.result
	c.result = ""
	if c.timing.logTimer != nil {
		c.timing.logTimer.Stop()
		c.timing.logTimer = nil
	}
	var hint []any
	if n := len(c.gate.frames); n > 0 {
		ms, why := c.drop.report(time.Now())
		hint = []any{"hint_frames", n, "hint_proven", c.gate.proven, "reply_dropped_ms", ms, "reply_drop_end", why}
	}
	c.mu.Unlock()
	if result != "" {
		slog.Info("voice call connect", slices.Concat([]any{"call", c.ID, "bot", c.BotID, "result", result}, c.trace.attrs(), hint)...)
	}
}
