package voicecall

import (
	"math/bits"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const (
	ruleLead     = int(introLead / frameTime)
	ackWithin    = 10 * time.Second
	ackPause     = 60
	ackPauseCut  = 10
	ackMost      = 300
	keptPause    = 10
	ruleShown    = 20 * time.Second
	replyShown   = 3 * time.Second
	squeezeAfter = 150
	squeezeAll   = 500
	squeezeFrom  = 4
	earMemory    = 100
	earWindow    = 0b11111
	earLoud      = 3
	quietestTalk = 300
	loudestNoise = 1500
)

type LanguageTracker interface {
	Ruled(callID string, from, to time.Time)
	Unheard(callID string, from, to time.Time)
}

type ear struct {
	peaks []int
	loud  uint
}

func (e *ear) noise() int {
	if len(e.peaks) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(e.peaks))
	return sorted[len(sorted)/5]
}

func (e *ear) speech(f []byte) bool {
	peak := framePeak(f)
	e.peaks = append(e.peaks, peak)
	e.peaks = e.peaks[max(0, len(e.peaks)-earMemory):]
	e.loud <<= 1
	if peak >= min(loudestNoise, max(quietestTalk, 3*e.noise())) {
		e.loud |= 1
	}
	return bits.OnesCount(e.loud&earWindow) >= earLoud
}

func (e *ear) quiet(f []byte) bool {
	return framePeak(f) < min(loudestNoise, max(quietestTalk, e.noise()*3/2))
}

type languageRule struct {
	frames  [][]byte
	next    int
	started bool
	from    time.Time

	held   [][]byte
	talkAt int
	pause  int
	sent   int
	ear    ear
	spoke  bool

	muting   bool
	until    time.Time
	ack      [][]byte
	ackFrom  time.Time
	ackQuiet int
	late     [][]byte
	lateOn   uint64
	screen   heardTalk

	dropped  time.Time
	hidden   map[*heardLine]bool
	glued    uint64
	answered bool
}

func (r *languageRule) onScreen(at time.Time) bool {
	return !r.from.IsZero() && at.Before(r.from.Add(ruleShown))
}

func (r *languageRule) hides(line *heardLine, who, text string, at time.Time) bool {
	if who == WhoUser {
		if !introline.StartsLanguage(text) || !r.hidden[line] && !r.onScreen(at) {
			return false
		}
	} else {
		if r.muting && (len(r.ack) > 0 || !r.spoke) {
			return true
		}
		if !r.hidden[line] && (r.dropped.IsZero() || r.answered || at.After(r.dropped.Add(replyShown))) {
			return false
		}
	}
	if r.hidden == nil {
		r.hidden = map[*heardLine]bool{}
	}
	r.hidden[line] = true
	return true
}

func (r *languageRule) captioned(said *Caption, at time.Time) {
	if said.Who != WhoUser || !r.onScreen(at) && r.glued != said.Seq {
		return
	}
	r.answered = true
	if rest, ok := introline.AfterLanguage(said.Text); ok {
		said.Text, r.glued = rest, said.Seq
	}
}

func (r *languageRule) playing() bool { return r.started && r.next < len(r.frames) }

func (c *Call) prepareLanguage() {
	if c.meeting != nil || c.s.Language == nil {
		return
	}
	sentence := c.s.Language()
	if len(sentence) == 0 {
		return
	}
	frames := make([][]byte, ruleLead, ruleLead+len(sentence))
	for i := range frames {
		frames[i] = make([]byte, FrameBytes)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rule.frames = append(frames, sentence...)
}

func (c *Call) startRuleLocked() {
	r := &c.rule
	if r.started || len(r.frames) == 0 || c.meeting != nil {
		return
	}
	r.started = true
	if c.timing.botHeard {
		r.next = len(r.frames)
		return
	}
	r.muting = true
}

func (c *Call) clearMicLocked() {
	c.mic.clear()
	r := &c.rule
	r.held, r.talkAt = nil, 0
	if r.playing() {
		r.spoke, r.ear.loud = false, 0
	}
}

func (c *Call) ruleFrame() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &c.rule
	if !r.playing() && len(r.held) == 0 {
		return nil, false
	}
	for {
		f, ok := c.mic.pop()
		if !ok {
			break
		}
		r.held = append(r.held, f)
		if !r.spoke && r.ear.speech(f) {
			r.spoke, r.talkAt = true, len(r.held)
		}
	}
	if r.playing() {
		if r.next == ruleLead {
			r.from = time.Now()
			c.trace.mark(stepRuleStart)
		}
		f := r.frames[r.next]
		r.next++
		if !r.playing() {
			c.ruleOverLocked()
		}
		return f, true
	}
	if r.sent++; r.sent > squeezeAfter && r.sent%(squeezeFrom-1) == 0 && len(r.held) > 1 {
		r.dropQuietest()
	}
	for {
		f := r.held[0]
		r.held = r.held[1:]
		if !r.ear.quiet(f) {
			r.pause = 0
			return f, true
		}
		if r.pause++; r.pause <= keptPause || len(r.held) == 0 {
			return f, true
		}
	}
}

func (r *languageRule) dropQuietest() {
	at := 0
	for i, f := range r.held[:min(squeezeFrom, len(r.held))] {
		if framePeak(f) < framePeak(r.held[at]) {
			at = i
		}
	}
	if r.sent > squeezeAll || framePeak(r.held[at]) < loudestNoise {
		r.held = slices.Delete(r.held, at, at+1)
	}
}

func (c *Call) ruleOverLocked() {
	r := &c.rule
	c.trace.mark(stepRuleEnd)
	before := len(r.held)
	if r.spoke {
		before = r.talkAt - bits.Len(uint(earWindow))
	}
	r.held = r.held[max(0, before-keptPause):]
	r.until = time.Now().Add(ackWithin)
	c.noteRuleLocked()
}

func (c *Call) noteRuleLocked() {
	t, ok := c.s.Talk.(LanguageTracker)
	if !ok || c.rule.from.IsZero() {
		return
	}
	from, now := c.rule.from, time.Now()
	c.notes.add(func() { t.Ruled(c.ID, from, now) })
}

func (c *Call) cutRuleLocked() {
	if c.rule.playing() {
		c.rule.next = len(c.rule.frames)
		c.noteRuleLocked()
	}
}

func (c *Call) hearUser(f []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := &c.rule; r.muting && !r.spoke {
		r.spoke = r.ear.speech(f)
	}
}

func (c *Call) readUser(screen string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &c.rule
	if !r.muting || screen == "" {
		return
	}
	for _, said := range r.screen.next(readTalk(screen)) {
		if said.Who != WhoUser || introline.IsLanguage(said.Text) || r.spoke {
			continue
		}
		r.spoke = true
		if len(r.ack) > 0 {
			c.releaseAckLocked()
			return
		}
	}
}

func (c *Call) releaseAckLocked() {
	r := &c.rule
	r.late, r.lateOn = r.ack, c.switches
	r.muting, r.ack = false, nil
}

func (c *Call) muteAckLocked(frame []byte) bool {
	r := &c.rule
	if !r.muting {
		return false
	}
	now, loud := time.Now(), framePeak(frame) >= botSoundPeak
	if len(r.ack) == 0 {
		if r.spoke || !r.until.IsZero() && now.After(r.until) {
			r.muting = false
			return false
		}
		if !loud {
			return false
		}
		r.ackFrom = now
		c.trace.mark(stepRuleAck)
	}
	r.ack = append(r.ack, frame)
	if r.ackQuiet++; loud {
		r.ackQuiet = 0
	}
	most := ackPause
	if r.spoke {
		most = ackPauseCut
	}
	switch {
	case r.ackQuiet >= most:
		r.muting, r.ack, r.dropped = false, nil, now
		if t, ok := c.s.Talk.(LanguageTracker); ok {
			from := r.ackFrom
			c.notes.add(func() { t.Unheard(c.ID, from, now) })
		}
	case len(r.ack) >= ackMost:
		c.releaseAckLocked()
	}
	return true
}

func (c *Call) lateFrameLocked(frame []byte) []byte {
	r := &c.rule
	if r.lateOn != c.switches {
		r.late = nil
	}
	if len(r.late) == 0 {
		return frame
	}
	if framePeak(frame) >= botSoundPeak {
		r.late = append(r.late, frame)
	}
	frame, r.late = r.late[0], r.late[1:]
	return frame
}
