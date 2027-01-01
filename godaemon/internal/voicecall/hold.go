package voicecall

import "time"

type Hold struct {
	Type     string `json:"type"`
	CallID   string `json:"call_id"`
	Held     bool   `json:"held"`
	HeldAt   string `json:"held_at,omitempty"`
	Deadline string `json:"deadline,omitempty"`
}

type HoldState struct {
	CallID               string `json:"call_id"`
	BotID                string `json:"bot_id"`
	Held                 bool   `json:"held"`
	HeldSeconds          int    `json:"held_seconds"`
	RemainingSeconds     int    `json:"remaining_seconds"`
	ConfirmationRequired bool   `json:"confirmation_required"`
	Muted                bool   `json:"muted"`
}

const holdTimeFormat = "2006-01-02T15:04:05.000Z"

func holdStamp(t time.Time) string { return t.UTC().Format(holdTimeFormat) }

func (c *Call) holdEndLocked() (time.Time, string) {
	return c.holdEndFrom(c.heldAt)
}

func (c *Call) holdEndFrom(start time.Time) (time.Time, string) {
	end, reason := start.Add(c.s.Timing.Hold), EndHoldExpired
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

func (c *Call) confirmNeededLocked(now time.Time) bool {
	return c.held && now.Sub(c.heldAt) >= c.s.Timing.Reconnect
}

func (c *Call) holdEventLocked() Hold {
	h := Hold{Type: "hold", CallID: c.ID, Held: c.held}
	if c.held {
		end, _ := c.holdEndLocked()
		h.HeldAt, h.Deadline = holdStamp(c.heldAt), holdStamp(end)
	}
	return h
}

func (c *Call) holdState(now time.Time) HoldState {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := HoldState{CallID: c.ID, BotID: c.BotID, Muted: c.phoneMuted || c.screenMuted}
	if !c.held {
		return st
	}
	end, _ := c.holdEndLocked()
	st.Held = true
	st.HeldSeconds = max(int(now.Sub(c.heldAt)/time.Second), 0)
	st.RemainingSeconds = max(int(end.Sub(now)/time.Second), 0)
	st.ConfirmationRequired = c.confirmNeededLocked(now)
	return st
}

func (c *Call) startHoldLocked(now time.Time) {
	c.stopLineLocked()
	if c.held {
		return
	}
	c.held, c.heldAt = true, now
	c.rule.muting, c.rule.ack = false, nil
	c.clearMicLocked()
	c.speaker.clear()
	c.switches++
}

func (c *Call) releaseHoldLocked() {
	if !c.held {
		return
	}
	c.held, c.heldAt = false, time.Time{}
	c.switches++
	c.sendLocked(Hold{Type: "hold", CallID: c.ID, Held: false})
}

func (c *Call) detachedLocked(now time.Time) {
	if c.meeting != nil {
		c.lostAt = now
		return
	}
	c.startHoldLocked(c.awayStartLocked(now))
}

func (c *Call) awayStartLocked(now time.Time) time.Time {
	if c.awayAt.IsZero() {
		return now
	}
	start := c.awayAt
	c.awayAt = time.Time{}
	return start
}

func (c *Call) reopenLocked() {
	if !c.held {
		return
	}
	c.awayAt, c.held, c.heldAt = c.heldAt, false, time.Time{}
	c.switches++
	c.sendLocked(Hold{Type: "hold", CallID: c.ID, Held: false})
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
	c.link = nil
	c.clearMicLocked()
	c.startHoldLocked(c.awayStartLocked(time.Now()))
	select {
	case l.Events <- c.holdEventLocked():
	default:
	}
}

func (c *Call) Alive(l *Link) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.link == l {
		c.confirmReturnLocked(time.Now())
	}
}

func (c *Call) confirmReturnLocked(now time.Time) bool {
	if !c.held {
		c.awayAt = time.Time{}
		return true
	}
	if end, over := c.overdueLocked(now); over {
		c.End(end.reason, "")
		return false
	}
	c.releaseHoldLocked()
	return true
}

func (c *Call) reattach(now time.Time, confirm bool) (*Link, *Refusal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over || c.replacing {
		return nil, &Refusal{Reason: RefuseGone}
	}
	if c.link != nil {
		return nil, &Refusal{Reason: RefuseAttached}
	}
	if end, over := c.overdueLocked(now); over {
		return nil, &Refusal{Reason: end.reason}
	}
	if c.confirmNeededLocked(now) && !confirm {
		return nil, &Refusal{Reason: RefuseConfirm}
	}
	c.stopLineLocked()
	l := c.attachLocked(now)
	if l == nil {
		return nil, &Refusal{Reason: RefuseGone}
	}
	c.reopenLocked()
	return l, nil
}
