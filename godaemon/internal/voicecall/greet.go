package voicecall

import (
	"context"
	"encoding/binary"
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const (
	GreetPending = "pending"
	GreetSent    = "sent"
	GreetSkipped = "skipped"

	greetLogWait = 8 * time.Second

	botSoundPeak = 200

	NoticeLineStart = "line_start"
	NoticeLineEnd   = "line_end"
)

type Liner interface {
	Lined(callID, text string, at time.Time)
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
	c.syncGreetingLocked()
}

func (c *Call) prepareGreeting() {
	if c.meeting != nil || c.s.Greeting == nil {
		return
	}
	frames := c.s.Greeting()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.line.frames = frames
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
	can := len(c.line.frames) > 0 && !c.line.over && link != nil && !c.held && c.awayAt.IsZero() && !c.timing.botHeard && time.Since(c.timing.listenedAt) < c.s.Timing.Line
	start := can && c.view.State == StateListening
	wait := can && !start
	if start {
		c.line.started = true
	} else if !wait {
		c.stopLineLocked()
	}
	if !wait {
		c.startRuleLocked()
	}
	ruled := c.rule.muting
	c.mu.Unlock()
	switch {
	case start:
		spawn("voice call opening line", func() { c.playLine(ctx, link) })
	case !wait && !ruled:
		c.logConnect()
	}
}

func (c *Call) greetLater(ctx context.Context) {
	c.mu.Lock()
	waiting := c.meeting == nil && !c.line.started && !c.line.over
	if !waiting {
		c.startRuleLocked()
	}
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
		if c.line.over {
			c.mu.Unlock()
			return
		}
		if c.link != link || c.held || c.hungUp.Load() || ctx.Err() != nil {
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

func (c *Call) botSound(frame []byte, since uint64) {
	c.mu.Lock()
	if c.held || since != c.switches {
		c.mu.Unlock()
		return
	}
	if c.redialling {
		clear(frame)
	}
	if c.muteAckLocked(frame) {
		if !c.linePlayingLocked() {
			c.speaker.push(make([]byte, FrameBytes))
		}
		c.mu.Unlock()
		return
	}
	frame = c.lateFrameLocked(frame)
	if framePeak(frame) < botSoundPeak {
		if !c.linePlayingLocked() {
			c.speaker.push(frame)
		}
		c.mu.Unlock()
		return
	}
	if !c.timing.botHeard {
		c.timing.botHeard = true
		c.stopLineLocked()
	}
	first := !c.timing.botLogged && !c.timing.listenedAt.IsZero()
	if first {
		c.timing.botLogged = true
		c.trace.mark(stepBotSound)
		c.timing.logDue = true
	}
	c.speaker.push(frame)
	c.mu.Unlock()
}

func (c *Call) linePlayingLocked() bool { return c.line.next > 0 && !c.line.over }

func (c *Call) logLate() {
	c.mu.Lock()
	due := c.timing.logDue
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
	c.mu.Unlock()
	if result != "" {
		slog.Info("voice call connect", slices.Concat([]any{"call", c.ID, "bot", c.BotID, "result", result}, c.trace.attrs())...)
	}
}

func framePeak(frame []byte) (peak int) {
	for i := 0; i+1 < len(frame); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(frame[i:])))
		peak = max(peak, v, -v)
	}
	return peak
}
