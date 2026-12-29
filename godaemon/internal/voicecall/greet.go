package voicecall

import (
	"context"
	"encoding/binary"
	"log/slog"
	"slices"
	"time"
)

const (
	GreetPending = "pending"
	GreetSent    = "sent"
	GreetSkipped = "skipped"

	greetLead        = 200 * time.Millisecond
	greetVoiceBefore = 500 * time.Millisecond
	greetLogWait     = 8 * time.Second

	userVoicePeak = 1200
	botSoundPeak  = 200
)

type Cuer interface {
	Cued(callID string, from, to time.Time)
}

type greeting struct {
	frames   [][]byte
	playing  [][]byte
	voiceAt  time.Time
	botHeard bool
	listened bool
}

func peakAtLeast(frame []byte, level int) bool {
	for i := 0; i+1 < len(frame); i += 2 {
		if v := int(int16(binary.LittleEndian.Uint16(frame[i:]))); v >= level || -v >= level {
			return true
		}
	}
	return false
}

func (c *Call) prepareGreeting() {
	if c.meeting != nil || c.s.Greeting == nil {
		return
	}
	frames := c.s.Greeting()
	if len(frames) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.greeting.frames = frames
	c.changeLocked(func(v *View) { v.Greeting = GreetPending })
}

func (c *Call) greet(ctx context.Context, dev Device) (ending, bool) {
	if c.greeting.frames == nil {
		return ending{}, false
	}
	listened := time.Now()
	if end, stop := c.pause(ctx, dev, greetLead); stop {
		return end, true
	}
	screen, _, end, ok := c.look(ctx)
	if !ok {
		return end, true
	}
	call := readCall(screen)
	c.mu.Lock()
	send := call.shown && call.state == StateListening && !call.muted &&
		!c.phoneMuted && !c.screenMuted && !c.held && c.awayAt.IsZero() && c.link != nil &&
		!c.greeting.botHeard && c.greeting.voiceAt.Before(listened.Add(-greetVoiceBefore))
	var from, to time.Time
	if send {
		from = time.Now()
		to = from.Add(time.Duration(len(c.greeting.frames)) * frameTime)
		c.greeting.playing = slices.Clone(c.greeting.frames)
		c.trace.mark(stepCueStart)
	}
	c.changeLocked(func(v *View) {
		v.Greeting = GreetSkipped
		if send {
			v.Greeting = GreetSent
		}
	})
	c.mu.Unlock()
	if !send {
		c.logConnect()
		return ending{}, false
	}
	if t, ok := c.s.Talk.(Cuer); ok {
		t.Cued(c.ID, from, to)
	}
	return ending{}, false
}

func (c *Call) cueFrame() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.greeting.playing) == 0 {
		return nil, false
	}
	f := c.greeting.playing[0]
	c.greeting.playing = c.greeting.playing[1:]
	c.mic.pop()
	if len(c.greeting.playing) == 0 {
		c.trace.mark(stepCueEnd)
	}
	return f, true
}

func (c *Call) userVoiceLocked(frame []byte, now time.Time) {
	if peakAtLeast(frame, userVoicePeak) {
		c.greeting.voiceAt = now
		c.greeting.playing = nil
	}
}

func (c *Call) botSound(frame []byte) {
	if !peakAtLeast(frame, botSoundPeak) {
		return
	}
	c.mu.Lock()
	first := c.greeting.listened && !c.greeting.botHeard
	if first {
		c.greeting.botHeard = true
		c.trace.mark(stepBotSound)
	}
	started := c.view.Greeting == GreetSent
	c.mu.Unlock()
	if first && started {
		c.logConnect()
	}
}

func (c *Call) logConnect() {
	c.mu.Lock()
	result := c.result
	c.result = ""
	c.mu.Unlock()
	if result != "" {
		slog.Info("voice call connect", append([]any{"call", c.ID, "bot", c.BotID, "result", result}, c.trace.attrs()...)...)
	}
}
