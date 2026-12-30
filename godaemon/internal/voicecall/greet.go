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

	greetLead    = 50 * time.Millisecond
	greetLogWait = 8 * time.Second

	botSoundPeak = 200
)

type Cuer interface {
	Cued(callID string, from, to time.Time, userAt func() time.Time)
}

type micProver interface {
	WriteMicProven(frame []byte) (bool, error)
}

type greetTiming struct {
	listenedAt time.Time
	botHeard   bool
	botLogged  bool
	first      time.Time
	logDue     bool
	cueDropped bool
	logTimer   *time.Timer
}

func (c *Call) syncGreetingLocked() {
	if label := c.gate.label(); label != c.view.Greeting {
		c.changeLocked(func(v *View) { v.Greeting = label })
	}
}

func (c *Call) cancelGreetingLocked() {
	if c.gate.phase == greetEligible || c.gate.phase == greetPlaying {
		c.timing.cueDropped = true
	}
	c.gate.cancel()
	c.syncGreetingLocked()
}

func (c *Call) prepareGreeting() {
	if c.meeting != nil || c.s.Greeting == nil {
		return
	}
	frames := c.s.Greeting()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gate.load(frames)
	c.changeLocked(func(v *View) { v.GreetingMS = (time.Duration(len(frames)) * frameTime).Milliseconds() })
	c.syncGreetingLocked()
}

type cueWatch struct {
	talk heardTalk
	old  map[*heardLine]bool
}

func watchCue(screen string) *cueWatch {
	w := &cueWatch{old: map[*heardLine]bool{}}
	w.talk.next(readTalk(screen))
	for _, r := range w.talk.shown {
		w.old[r.line] = true
	}
	return w
}

func (w *cueWatch) heard(screen string, sent bool) bool {
	w.talk.next(readTalk(screen))
	if !sent {
		for _, r := range w.talk.shown {
			w.old[r.line] = true
		}
		return false
	}
	return slices.ContainsFunc(w.talk.shown, func(r talkRow) bool {
		return r.line != nil && !w.old[r.line] && r.Who == WhoUser && introline.IsCue(r.Text)
	})
}

func (c *Call) noteCue(screen string, sent bool) {
	c.mu.Lock()
	over, due := c.result == "" || c.timing.cueDropped, c.timing.logDue
	c.mu.Unlock()
	if over {
		c.cue = nil
	}
	if c.cue != nil && screen != "" && c.cue.heard(screen, sent) {
		c.trace.mark(stepCueCaption)
		c.cue = nil
	}
	if due {
		c.logConnect()
		c.cue = nil
	}
}

func (c *Call) greet(ctx context.Context, dev Device) (ending, bool) {
	if c.gate.frames == nil {
		return ending{}, false
	}
	if wait := greetLead - time.Since(c.timing.listenedAt); wait > 0 {
		if end, stop := c.pause(ctx, dev, wait); stop {
			return end, true
		}
	}
	screen, _, end, ok := c.look(ctx)
	if !ok {
		return end, true
	}
	call := readCall(screen)
	if screen != "" {
		c.cue = watchCue(screen)
	}
	if call.shown && call.state == StateSpeaking {
		c.trace.mark(stepSpeaking)
	}
	c.mu.Lock()
	clear := call.shown && call.state == StateListening && !call.muted &&
		!c.phoneMuted && !c.screenMuted && !c.held && c.awayAt.IsZero() && c.link != nil
	send := clear && c.gate.start()
	if !send {
		c.cancelGreetingLocked()
	}
	c.mu.Unlock()
	if !send {
		c.logConnect()
	}
	return ending{}, false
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
	now := time.Now()
	if proven && c.gate.proven == 0 {
		c.timing.first = now
		c.trace.mark(stepCueStart)
	}
	complete := c.gate.wrote(proven)
	if complete {
		c.trace.mark(stepCueEnd)
	}
	from, over := c.timing.first, c.gate.phase == greetFinished
	c.syncGreetingLocked()
	nothing := over && c.gate.proven == 0
	c.mu.Unlock()
	if t, ok := c.s.Talk.(Cuer); ok && complete {
		t.Cued(c.ID, from, now.Add(frameTime), c.userNearCue)
	}
	if nothing {
		c.logConnect()
	}
}

func (c *Call) userNearCue() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.gate.before.IsZero() && c.timing.first.Sub(c.gate.before) <= cueBefore {
		return c.gate.before
	}
	return c.gate.after
}

func (c *Call) userVoiceLocked(frame []byte, now time.Time) {
	c.gate.heard(frame, now)
	c.syncGreetingLocked()
}

func (c *Call) botSound(frame []byte) {
	if framePeak(frame) < botSoundPeak {
		return
	}
	c.mu.Lock()
	if !c.timing.botHeard {
		c.timing.botHeard = true
		c.cancelGreetingLocked()
	}
	first := !c.timing.botLogged && !c.timing.listenedAt.IsZero()
	if first {
		c.timing.botLogged = true
		c.trace.mark(stepBotSound)
	}
	started := c.gate.proven > 0
	c.mu.Unlock()
	if first && started {
		c.mu.Lock()
		c.timing.logDue = true
		c.mu.Unlock()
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
	var cue []any
	if n := len(c.gate.frames); n > 0 {
		cue = []any{"cue_frames", n, "cue_proven", c.gate.proven, "cue_overlap", c.gate.overlap}
	}
	c.mu.Unlock()
	if result != "" {
		slog.Info("voice call connect", slices.Concat([]any{"call", c.ID, "bot", c.BotID, "result", result}, c.trace.attrs(), cue)...)
	}
}
