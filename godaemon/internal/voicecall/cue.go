package voicecall

import (
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const heardLevel = 60

type CueEnd int

const (
	CuePlayed CueEnd = iota
	CueInterrupted
	CueCancelled
)

type CueTracker interface {
	Cued(callID, sentence string, from, to time.Time, cut int)
}

type cue struct {
	frames [][]byte
	done   chan CueEnd
	line   *cueLine
	from   time.Time
	total  int
}

type cueLine struct {
	sentence string
	cut      int
	cutAt    time.Time
	passed   bool
	until    time.Time
}

func audible(f []byte) bool {
	for i := 0; i+1 < len(f); i += 2 {
		if x := int(int16(uint16(f[i]) | uint16(f[i+1])<<8)); x >= heardLevel || x <= -heardLevel {
			return true
		}
	}
	return false
}

func (c *Call) Cue(sentence string, frames [][]byte) (<-chan CueEnd, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over || c.redialling || c.deaf || len(c.intro) > 0 || c.cue != nil || len(frames) == 0 {
		return nil, false
	}
	now := time.Now()
	line := &cueLine{sentence: sentence, until: now.Add(time.Duration(len(frames))*frameTime + introline.Late)}
	c.cueLines = append(slices.DeleteFunc(c.cueLines, func(l *cueLine) bool { return !now.Before(l.until) }), line)
	c.cue = &cue{frames: slices.Clone(frames), done: make(chan CueEnd, 1), line: line, from: now, total: len(frames)}
	return c.cue.done, true
}

func (c *Call) endCueLocked(end CueEnd) {
	q := c.cue
	if q == nil {
		return
	}
	c.cue = nil
	played := q.total - len(q.frames)
	if played == 0 {
		c.cueLines = slices.DeleteFunc(c.cueLines, func(l *cueLine) bool { return l == q.line })
		q.done <- CueCancelled
		return
	}
	now := time.Now()
	if end != CuePlayed {
		q.line.cut = introline.Spoken(q.line.sentence, played, q.total)
		q.line.cutAt, q.line.until = now, now.Add(introline.Late)
	}
	q.done <- end
	if t, ok := c.s.Talk.(CueTracker); ok {
		sentence, from, cut := q.line.sentence, q.from, q.line.cut
		c.notes.add(func() { t.Cued(c.ID, sentence, from, now, cut) })
	}
}

func (c *Call) takeCueLocked(text string) bool {
	if c.meeting == nil {
		return false
	}
	now := time.Now()
	for i, l := range c.cueLines {
		if l.cut > 0 && !now.Before(l.cutAt.Add(introline.CutLate)) {
			continue
		}
		if now.Before(l.until) && introline.IsShare(l.sentence, text, l.cut) {
			c.cueLines = slices.Delete(c.cueLines, i, i+1)
			return true
		}
	}
	return false
}

func (c *Call) withoutCutCueLocked(text string) string {
	now := time.Now()
	for i, l := range c.cueLines {
		if l.cut == 0 || l.passed || !now.Before(l.until) {
			continue
		}
		if rest, ok := introline.AfterCutShare(l.sentence, text, l.cut); ok {
			c.cueLines = slices.Delete(c.cueLines, i, i+1)
			return rest
		}
		l.passed = true
	}
	return text
}

func (c *Call) cueFrame() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cue == nil {
		return nil, false
	}
	for {
		heard, ok := c.mic.pop()
		if !ok {
			break
		}
		if audible(heard) {
			c.endCueLocked(CueInterrupted)
			return heard, true
		}
	}
	f := c.cue.frames[0]
	c.cue.frames = c.cue.frames[1:]
	if len(c.cue.frames) == 0 {
		c.endCueLocked(CuePlayed)
	}
	return f, true
}
