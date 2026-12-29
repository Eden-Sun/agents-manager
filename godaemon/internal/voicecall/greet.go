package voicecall

import (
	"context"
	"encoding/binary"
	"log/slog"
	"math"
	"slices"
	"time"
)

const (
	GreetPending = "pending"
	GreetSent    = "sent"
	GreetSkipped = "skipped"

	greetLead    = 200 * time.Millisecond
	greetLogWait = 8 * time.Second

	userVoicePeak   = 1200
	userVoiceWithin = 100 * time.Millisecond
	botSoundPeak    = 200

	cueGain = 3
	cueFull = 4
)

type Cuer interface {
	Cued(callID string, from, to time.Time)
}

type greeting struct {
	frames     [][]byte
	playing    [][]byte
	off        bool
	spoke      bool
	botHeard   bool
	reported   bool
	loud       [2]time.Time
	listenedAt time.Time
	delivered  int
	first      time.Time
	last       time.Time
	logTimer   *time.Timer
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
	if wait := greetLead - time.Since(c.greeting.listenedAt); wait > 0 {
		if end, stop := c.pause(ctx, dev, wait); stop {
			return end, true
		}
	}
	screen, _, end, ok := c.look(ctx)
	if !ok {
		return end, true
	}
	call := readCall(screen)
	c.mu.Lock()
	send := !c.greeting.off && !c.greeting.spoke && !c.greeting.botHeard &&
		call.shown && call.state == StateListening && !call.muted &&
		!c.phoneMuted && !c.screenMuted && !c.held && c.awayAt.IsZero() && c.link != nil
	if send {
		c.greeting.playing = slices.Clone(c.greeting.frames)
	} else {
		c.cancelGreetingLocked()
	}
	c.mu.Unlock()
	if !send {
		c.logConnect()
	}
	return ending{}, false
}

func (c *Call) cancelGreetingLocked() {
	if c.greeting.frames == nil {
		return
	}
	c.greeting.off = true
	c.greeting.playing = nil
	if c.view.Greeting == GreetPending {
		c.changeLocked(func(v *View) { v.Greeting = GreetSkipped })
	}
}

func mixCue(user, cue []byte) []byte {
	out := slices.Clone(user)
	for i := 0; i+1 < len(out) && i+1 < len(cue); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(user[i:]))) + int(int16(binary.LittleEndian.Uint16(cue[i:])))*cueGain/cueFull
		binary.LittleEndian.PutUint16(out[i:], uint16(int16(min(max(v, math.MinInt16), math.MaxInt16))))
	}
	return out
}

func (c *Call) addCue(frame []byte) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.greeting.playing) == 0 {
		return frame, false
	}
	cue := c.greeting.playing[0]
	c.greeting.playing = c.greeting.playing[1:]
	return mixCue(frame, cue), true
}

func (c *Call) cueWritten() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.greeting.delivered++
	if c.greeting.delivered == 1 {
		c.greeting.first = now
		c.trace.mark(stepCueStart)
	}
	c.greeting.last = now
	if c.greeting.delivered == len(c.greeting.frames) {
		c.trace.mark(stepCueEnd)
	}
	if 2*c.greeting.delivered >= len(c.greeting.frames) && c.view.Greeting == GreetPending {
		c.changeLocked(func(v *View) { v.Greeting = GreetSent })
	}
}

func (c *Call) reportCue() {
	c.mu.Lock()
	done := len(c.greeting.playing) == 0 && c.greeting.delivered > 0 && !c.greeting.reported &&
		(!c.greeting.spoke || c.greeting.delivered == len(c.greeting.frames))
	from, to := c.greeting.first, c.greeting.last.Add(frameTime)
	if done {
		c.greeting.reported = true
	}
	c.mu.Unlock()
	if t, ok := c.s.Talk.(Cuer); ok && done {
		t.Cued(c.ID, from, to)
	}
}

func (c *Call) userVoiceLocked(frame []byte, now time.Time) {
	if c.greeting.frames == nil || c.greeting.spoke || !peakAtLeast(frame, userVoicePeak) {
		return
	}
	third := !c.greeting.loud[0].IsZero() && now.Sub(c.greeting.loud[0]) <= userVoiceWithin
	c.greeting.loud[0], c.greeting.loud[1] = c.greeting.loud[1], now
	if third && c.greeting.delivered < len(c.greeting.frames) {
		c.greeting.spoke = true
		c.cancelGreetingLocked()
	}
}

func (c *Call) botSound(frame []byte) {
	if !peakAtLeast(frame, botSoundPeak) {
		return
	}
	c.mu.Lock()
	first := !c.greeting.listenedAt.IsZero() && !c.greeting.botHeard
	if first {
		c.greeting.botHeard = true
		c.trace.mark(stepBotSound)
		if c.greeting.playing != nil {
			c.cancelGreetingLocked()
		}
	}
	started := c.greeting.delivered > 0
	c.mu.Unlock()
	if first && started {
		c.logConnect()
	}
}

func (c *Call) logConnect() {
	c.mu.Lock()
	result := c.result
	c.result = ""
	if c.greeting.logTimer != nil {
		c.greeting.logTimer.Stop()
		c.greeting.logTimer = nil
	}
	c.mu.Unlock()
	if result != "" {
		slog.Info("voice call connect", append([]any{"call", c.ID, "bot", c.BotID, "result", result}, c.trace.attrs()...)...)
	}
}
