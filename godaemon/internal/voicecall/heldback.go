package voicecall

const heldPause = 10

type heldSound struct {
	frames [][]byte
	quiet  int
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

func (c *Call) playHeldLocked(gone bool) bool {
	if gone {
		c.later = heldSound{}
	}
	if len(c.later.frames) == 0 {
		return false
	}
	c.speaker.push(c.later.frames[0])
	c.later.frames = c.later.frames[1:]
	return true
}
