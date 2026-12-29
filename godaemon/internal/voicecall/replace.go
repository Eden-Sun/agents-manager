package voicecall

import (
	"context"
	"time"
)

func (c *Call) markReplaced() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over {
		return true
	}
	if !c.replacing && (c.link != nil || c.meeting != nil || !c.held) {
		return false
	}
	c.replacing = true
	c.End(EndReplaced, "")
	return true
}

func (c *Call) endReason() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endedAs
}

func (s *Service) awaitReplaced(ctx context.Context, prev *Call) *Refusal {
	if !prev.markReplaced() {
		return &Refusal{Reason: RefuseBusy}
	}
	wait := time.NewTimer(2 * s.Timing.HangUp)
	defer wait.Stop()
	select {
	case <-prev.done:
		return nil
	case <-ctx.Done():
	case <-wait.C:
	}
	return &Refusal{Reason: RefuseEnding}
}

func (p *Pool) busyFor(botID string, target *Service) bool {
	for _, svc := range p.snapshot() {
		svc.mu.Lock()
		busy := (svc.current != nil && svc.current.BotID == botID && svc != target) || (svc.meeting != nil && svc.meeting.botID == botID)
		svc.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}
