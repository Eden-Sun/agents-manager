package voicecall

import (
	"time"
)

type Hold struct {
	Type     string `json:"type"`
	CallID   string `json:"call_id"`
	Held     bool   `json:"held"`
	HeldAt   string `json:"held_at,omitempty"`
	Deadline string `json:"deadline,omitempty"`
}

const holdTimeFormat = "2006-01-02T15:04:05.000Z"

func holdStamp(t time.Time) string { return t.UTC().Format(holdTimeFormat) }

func (c *Call) holdEndLocked() (time.Time, string) {
	end, reason := c.heldAt.Add(c.s.Timing.Hold), EndHoldExpired
	if !c.limitEnd.IsZero() && !c.limitEnd.After(end) {
		end, reason = c.limitEnd, EndTimeout
	}
	return end, reason
}

func (c *Call) overdueLocked(now time.Time) (ending, bool) {
	if !c.held {
		return ending{}, false
	}
	end, reason := c.holdEndLocked()
	if now.Before(end) {
		return ending{}, false
	}
	return ending{reason: reason}, true
}

func (c *Call) holdViewLocked() Hold {
	h := Hold{Type: "hold", CallID: c.ID, Held: c.held}
	if c.held {
		end, _ := c.holdEndLocked()
		h.HeldAt, h.Deadline = holdStamp(c.heldAt), holdStamp(end)
	}
	return h
}

func (c *Call) holdView() Hold {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.holdViewLocked()
}

func (c *Call) startHoldLocked(now time.Time) {
	if c.held {
		return
	}
	c.held, c.heldAt = true, now
	c.mic.clear()
	c.speaker.clear()
}

func (c *Call) detachedLocked(now time.Time) {
	if c.meeting != nil {
		c.lostAt = now
		return
	}
	c.startHoldLocked(now)
}

func (c *Call) Hold(l *Link) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.link != l {
		return
	}
	if c.meeting != nil {
		c.sendLocked(Notice{Type: "notice", Code: NoticeHoldUnsupported})
		return
	}
	if c.held {
		return
	}
	select {
	case l.Events <- c.holdViewLocked():
	default:
	}
	c.link = nil
	c.startHoldLocked(time.Now())
}

func (c *Call) reattach(now time.Time) (*Link, *Refusal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over {
		return nil, &Refusal{Reason: RefuseGone}
	}
	if end, over := c.overdueLocked(now); over {
		return nil, &Refusal{Reason: end.reason}
	}
	l := c.attachLocked(now)
	if l == nil {
		return nil, &Refusal{Reason: RefuseGone}
	}
	return l, nil
}
