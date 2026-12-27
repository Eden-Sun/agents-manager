package voicecall

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

const (
	NoticeRedial   = "redialling"
	NoticeRedialed = "redialled"

	silenceText = "Call ended after a long silence."
	goodbyeText = "Call ended."
	redialTries = 3

	endRedial = "redial"
)

func (c *Call) forGuest() bool {
	guests, ok := c.s.Bots.(interface{ IsMeetingGuest(string) bool })
	return ok && guests.IsMeetingGuest(c.BotID)
}

func (c *Call) lost(text string, lasted time.Duration) ending {
	if (strings.HasPrefix(text, silenceText) || strings.TrimSpace(text) == goodbyeText) && lasted >= c.s.Timing.Lasting && c.forGuest() {
		return ending{reason: endRedial, detail: text}
	}
	return ending{reason: EndCallLost, detail: text}
}

func (c *Call) setRedialling(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.redialling = on
	c.mic.clear()
	c.speaker.clear()
	code := NoticeRedialed
	if on {
		code = NoticeRedial
	}
	c.sendLocked(Notice{Type: "notice", Code: code})
}

func (c *Call) isRedialling() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.redialling
}

func (c *Call) redial(ctx context.Context, dev Device, why string) (ending, bool) {
	if stop, stopped := c.stopped(ctx, dev); stopped {
		return stop, false
	}
	c.setRedialling(true)
	wait := c.s.Timing.Redial
	if strings.TrimSpace(why) == goodbyeText {
		if stop, stopped := c.pause(ctx, dev, wait); stopped {
			return stop, false
		}
	}
	for try := 1; ; try++ {
		end := ending{reason: RefuseEnding}
		if c.s.settle(ctx) {
			c.typed, c.unseen = false, false
			var ok bool
			if end, ok = c.dial(ctx, dev); ok {
				c.setRedialling(false)
				slog.Info("voice call: dialled again", "call", c.ID, "bot", c.BotID, "ended", why, "try", try)
				return end, true
			}
			c.undial(end)
		}
		switch end.reason {
		case EndRefused, EndNoAnswer, EndScreenAsks, RefuseDraft, RefuseDialog, RefuseBusy, RefuseEnding:
		default:
			return end, false
		}
		slog.Warn("voice call: dialling again failed", "call", c.ID, "bot", c.BotID, "try", try, "reason", end.reason, "detail", end.detail)
		if try == redialTries {
			return ending{reason: EndCallLost, detail: end.detail}, false
		}
		if stop, stopped := c.pause(ctx, dev, wait); stopped {
			return stop, false
		}
		wait *= 2
	}
}

func (c *Call) undial(end ending) {
	switch {
	case end.reason == EndScreenAsks:
		c.s.doubt(Owner{BotID: c.BotID, RunID: c.runID})
	case c.typed:
		c.leave()
		c.untypeStart()
	}
}
