package voicecall

import "time"

const (
	heldPause = 10
	heldBurst = 6
)

type heldSound struct {
	frames [][]byte
	quiet  int
	paid   time.Time
}

func (h *heldSound) add(frame []byte, audible bool) {
	if audible {
		h.quiet = 0
	} else if h.quiet++; h.quiet > heldPause {
		return
	}
	h.frames = append(h.frames, frame)
}

func (c *Call) holdBackLocked(frame []byte, audible bool) bool {
	afterHint := c.gate.phase == greetFinished && c.gate.proven > 0
	if len(c.later.frames) == 0 && !(audible && afterHint && c.linePlayingLocked()) {
		return false
	}
	c.later.add(frame, audible)
	return true
}

func (c *Call) playHeldLocked(gone bool, now time.Time) bool {
	h := &c.later
	if gone {
		*h = heldSound{}
	}
	if len(h.frames) == 0 {
		return false
	}
	if h.paid.IsZero() {
		h.paid = now.Add(-frameTime)
	}
	if now.Sub(h.paid) > heldBurst*frameTime {
		h.paid = now.Add(-heldBurst * frameTime)
	}
	due := min(int(now.Sub(h.paid)/frameTime), len(h.frames))
	room := heldBurst - c.speaker.waiting()
	if room < due {
		h.paid, due = now, max(0, room)
	} else {
		h.paid = h.paid.Add(time.Duration(due) * frameTime)
	}
	for _, frame := range h.frames[:due] {
		c.speaker.push(frame)
	}
	h.frames = h.frames[due:]
	return true
}
