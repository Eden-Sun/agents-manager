package queue

import (
	"context"
	"testing"
	"time"
)

func unreadableHold(e *env) {
	e.exec("UPDATE turns SET quota_hold='not json' WHERE id='q'")
}

func TestAPromptWithAnUnreadableQuotaHoldIsWithdrawnAtTheLimitNeverSentAndNeverHeldForever(t *testing.T) {
	e := newEnv(t)
	unreadableHold(e)
	e.flush()
	if !blocked(e) {
		t.Fatal("an unreadable hold must hold the prompt at first")
	}
	if left := e.expectTimer(); left > RecheckMax {
		t.Fatalf("the hold is rechecked within %v, got %v", RecheckMax, left)
	}
	e.clock.Advance(UnreadableHoldMax - time.Minute)
	e.flush()
	if !blocked(e) {
		t.Fatal("the prompt left the queue before the limit")
	}
	e.clock.Advance(time.Minute)
	e.flush()
	if got := e.turn("q").Status; got != "failed" {
		t.Fatalf("at the limit the prompt is withdrawn, got %q", got)
	}
	if e.f.typedCount() != 0 {
		t.Fatal("a prompt whose quota state was never verified was sent")
	}
	if got := e.scalar("SELECT content FROM messages WHERE turn_id='q' AND role='system'"); got != unreadableHoldWhy {
		t.Fatalf("the withdrawal must say why: %q", got)
	}
}

func TestAnUnreadableQuotaHoldIsReleasedOnceItsIdentityCompletesATurn(t *testing.T) {
	e := newEnv(t)
	unreadableHold(e)
	e.s.BackfillOnce(context.Background(), "local")
	e.flush()
	if !blocked(e) {
		t.Fatal("an unreadable hold must hold the prompt at first")
	}
	e.f.cleared = true
	e.forgetTimer()
	e.flush()
	if e.f.typedCount() != 1 || e.turn("q").QuotaHold != nil {
		t.Fatalf("a completed turn on the identity proves it has quota: typed=%d hold=%v", e.f.typedCount(), e.turn("q").QuotaHold)
	}
}

func TestARealLimitTakesOverFromAnUnreadableHoldAndIsNotWithdrawn(t *testing.T) {
	e := newEnv(t)
	unreadableHold(e)
	e.flush()
	e.f.hits[""] = limit(later(e, 2*time.Hour), "five_hour")
	e.clock.Advance(UnreadableHoldMax + time.Minute)
	e.flush()
	if !blocked(e) {
		t.Fatalf("a prompt held by a real limit was not kept: %q", e.state("q"))
	}
	if hold := e.turn("q").QuotaHold; hold == nil || *hold == "not json" {
		t.Fatal("the real limit must replace the unreadable hold")
	}
	delete(e.f.hits, "")
	e.forgetTimer()
	e.flush()
	if e.f.typedCount() != 1 {
		t.Fatal("the prompt is sent once the real limit is gone")
	}
}
