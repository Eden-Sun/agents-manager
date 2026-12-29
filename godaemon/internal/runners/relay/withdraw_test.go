package relay

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (f *reqFx) queuedTurn(conv, crid string) string {
	id := f.turn(conv, "", "queued", db.Now(), "")
	f.exec("UPDATE turns SET queue_class='relay',client_request_id=? WHERE id=?", crid, id)
	return id
}

func (f *reqFx) withdrawState(id string) (state, errText string) {
	f.t.Helper()
	joined := f.str("SELECT state||'|'||COALESCE(error,'') FROM relay_requests WHERE id=?", id)
	if joined == nil {
		f.t.Fatalf("request %s row missing", id)
	}
	st, e, _ := strings.Cut(*joined, "|")
	return st, e
}

func TestWithdrawPendingRequestWithoutTurnNeverReachesTheTarget(t *testing.T) {
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude")
	id := f.request(a, b, "", "pending")

	marker, err := f.deps.WithdrawRequest(f.ctx, id, a)
	if err != nil || marker != WithdrawnBySender {
		t.Fatalf("marker=%q err=%v", marker, err)
	}
	if st, e := f.withdrawState(id); st != "failed" || e != WithdrawnBySender {
		t.Fatalf("state=%s error=%q", st, e)
	}
	if got := f.str("SELECT notified_at FROM relay_requests WHERE id=?", id); got == nil || *got == "" {
		t.Fatal("notified_at must be set so no result notice fires")
	}
	before := len(f.prompter.calls)
	f.deps.Sweep(f.ctx)
	if len(f.prompter.calls) != before {
		t.Fatalf("sweep delivered a withdrawn request: calls %d -> %d", before, len(f.prompter.calls))
	}
	if got := f.str("SELECT COUNT(*) FROM turns WHERE conversation_id=? AND client_request_id LIKE 'relay-result:%'", f.conv(b)); got == nil || *got != "0" {
		t.Fatalf("target got a notice turn: %v", got)
	}
}

func TestWithdrawDeliveredRequestWithQueuedTurnRevokesIt(t *testing.T) {
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude")
	turn := f.queuedTurn(f.conv(b), "")
	id := f.request(a, b, turn, "delivered")
	f.exec("UPDATE turns SET client_request_id=? WHERE id=?", "relay-request:"+id, turn)

	marker, err := f.deps.WithdrawRequest(f.ctx, id, a)
	if err != nil || marker != WithdrawnBySender {
		t.Fatalf("marker=%q err=%v", marker, err)
	}
	if st, _ := f.withdrawState(id); st != "failed" {
		t.Fatalf("state=%s", st)
	}
	if got := f.str("SELECT status FROM turns WHERE id=?", turn); got == nil || *got == "queued" {
		t.Fatalf("turn status=%v want revoked out of queued", got)
	}
	if got := f.str("SELECT content FROM messages WHERE turn_id=? AND role='system'", turn); got == nil || *got != msgSenderWithdrawn {
		t.Fatalf("revoke note=%v", got)
	}
	before := len(f.prompter.calls)
	f.deps.Sweep(f.ctx)
	if len(f.prompter.calls) != before {
		t.Fatalf("sweep delivered or noticed after withdraw: calls %d -> %d", before, len(f.prompter.calls))
	}
}

func TestWithdrawByUserTakesAnyRequest(t *testing.T) {
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude")
	id := f.request(a, b, "", "pending")
	marker, err := f.deps.WithdrawRequest(f.ctx, id, "")
	if err != nil || marker != WithdrawnByUser {
		t.Fatalf("marker=%q err=%v", marker, err)
	}
	if st, e := f.withdrawState(id); st != "failed" || e != WithdrawnByUser {
		t.Fatalf("state=%s error=%q", st, e)
	}
}

func TestWithdrawRefusalsChangeNothing(t *testing.T) {
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude")
	c := f.bot("other", "claude")

	pending := f.request(a, b, "", "pending")
	if _, err := f.deps.WithdrawRequest(f.ctx, pending, c); !errors.Is(err, ErrWithdrawForbidden) {
		t.Fatalf("other bot: err=%v want forbidden", err)
	}
	if _, err := f.deps.WithdrawRequest(f.ctx, pending, b); !errors.Is(err, ErrWithdrawForbidden) {
		t.Fatalf("target bot: err=%v want forbidden", err)
	}
	if st, _ := f.withdrawState(pending); st != "pending" {
		t.Fatalf("state=%s want pending unchanged", st)
	}
	if _, err := f.deps.WithdrawRequest(f.ctx, "no-such-id", a); !errors.Is(err, ErrWithdrawNotFound) {
		t.Fatalf("unknown: err=%v want not found", err)
	}

	inflight := f.turn(f.conv(b), "", "in_flight", db.Now(), "")
	running := f.request(a, b, inflight, "delivered")
	cases := []struct {
		id     string
		reason string
	}{
		{running, "already_delivered"},
	}
	answered := f.request(a, b, f.turn(f.conv(b), "", "completed", db.Now(), db.Now()), "answered")
	cases = append(cases, struct {
		id     string
		reason string
	}{answered, "already_answered"})
	notified := f.request(a, b, "", "notified")
	cases = append(cases, struct {
		id     string
		reason string
	}{notified, "already_notified"})
	failed := f.request(a, b, "", "failed")
	f.exec("UPDATE relay_requests SET error='target gone' WHERE id=?", failed)
	cases = append(cases, struct {
		id     string
		reason string
	}{failed, "already_failed"})
	for _, tc := range cases {
		var refusal WithdrawRefusal
		if _, err := f.deps.WithdrawRequest(f.ctx, tc.id, a); !errors.As(err, &refusal) || refusal.Reason != tc.reason {
			t.Fatalf("%s: err=%v want refusal %s", tc.id, err, tc.reason)
		}
	}
	if st, _ := f.withdrawState(running); st != "delivered" {
		t.Fatalf("running request changed to %s", st)
	}
	if st, _ := f.withdrawState(answered); st != "answered" {
		t.Fatalf("answered request changed to %s", st)
	}
}

func TestWithdrawTwiceIsAlreadyWithdrawnAndConcurrentWithdrawsWinOnce(t *testing.T) {
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude")
	id := f.request(a, b, "", "pending")
	if _, err := f.deps.WithdrawRequest(f.ctx, id, a); err != nil {
		t.Fatal(err)
	}
	var refusal WithdrawRefusal
	if _, err := f.deps.WithdrawRequest(f.ctx, id, a); !errors.As(err, &refusal) || refusal.Reason != "already_withdrawn" {
		t.Fatalf("second withdraw: err=%v want already_withdrawn", err)
	}

	id2 := f.request(a, b, "", "pending")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = f.deps.WithdrawRequest(f.ctx, id2, a)
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent withdraws: %d wins, errs=%v", wins, errs)
	}
}
