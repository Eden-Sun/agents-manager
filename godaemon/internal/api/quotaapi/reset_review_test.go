package quotaapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestResetRedeemingCreditBlocksAutomaticNext(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(2, heldCredit("a", "available", nil), heldCredit("b", "available", nil)))
	r.call = func() (any, error) { return nil, context.DeadlineExceeded }
	_ = r.use("local", nil, nil)
	r.set("codex", quotaWith(1, heldCredit("a", "redeeming", nil), heldCredit("b", "available", nil)))
	expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
	if got := r.ids(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("calls %v", got)
	}
}

func TestResetExplicitDifferentCreditDoesNotForgetPrior(t *testing.T) {
	for _, outcome := range []string{"error", "nothingToReset", "noCredit"} {
		t.Run(outcome, func(t *testing.T) {
			r := newOnceRig()
			r.set("codex", quotaWith(2, heldCredit("a", "available", nil), heldCredit("b", "available", nil)))
			r.call = func() (any, error) { return nil, context.DeadlineExceeded }
			_ = r.use("local", nil, nil)
			r.set("codex", quotaWith(1, heldCredit("b", "available", nil)))
			r.call = func() (any, error) {
				if outcome == "error" {
					return nil, errors.New("offline")
				}
				return map[string]any{"outcome": outcome}, nil
			}
			b := "b"
			_ = r.use("local", nil, &b)
			r.set("codex", quotaWith(2, heldCredit("b", "available", nil), heldCredit("a", "available", nil)))
			_ = r.use("local", nil, nil)
			if got := r.ids(); len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "a" {
				t.Fatalf("calls %v", got)
			}
			if r.onces[0] != r.onces[2] || r.onces[0] == r.onces[1] {
				t.Fatalf("keys %v", r.onces)
			}
		})
	}
}

func TestResetListToCountAndExplicitSelection(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(1, heldCredit("a", "available", nil)))
	r.call = func() (any, error) { return nil, context.DeadlineExceeded }
	_ = r.use("local", nil, nil)
	r.set("codex", quotaWith(1))
	expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
	a := "a"
	var e *ports.LcError
	if err := r.use("local", nil, &a); !errors.As(err, &e) || e.Kind != ports.LcNotFound {
		t.Fatalf("explicit credit: %v", err)
	}
	if len(r.ids()) != 1 {
		t.Fatalf("calls %v", r.ids())
	}
	r.advance(10 * time.Minute)
	_ = r.use("local", nil, nil)
	if got := r.ids(); len(got) != 2 || got[1] != "a" || r.onces[0] != r.onces[1] {
		t.Fatalf("calls %v", got)
	}
}

func TestResetCountToListAndCountIncrease(t *testing.T) {
	for _, list := range []bool{false, true} {
		t.Run(map[bool]string{true: "list", false: "count"}[list], func(t *testing.T) {
			r := newOnceRig()
			r.set("codex", quotaWith(2))
			r.call = func() (any, error) { return nil, context.DeadlineExceeded }
			_ = r.use("local", nil, nil)
			if list {
				r.set("codex", quotaWith(3, heldCredit("a", "available", nil), heldCredit("b", "available", nil), heldCredit("c", "available", nil)))
			} else {
				r.set("codex", quotaWith(3))
			}
			expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
			if len(r.ids()) != 1 {
				t.Fatalf("calls %v", r.ids())
			}
			r.advance(10 * time.Minute)
			_ = r.use("local", nil, nil)
			if len(r.ids()) != 2 || r.ids()[1] != nil || r.onces[0] != r.onces[1] {
				t.Fatalf("calls %v keys %v", r.ids(), r.onces)
			}
		})
	}
}

func TestResetLateOldSnapshotAcrossQuotaKeysReusesIdempotencyKey(t *testing.T) {
	r := newOnceRig()
	q := quotaWith(1, heldCredit("a", "available", nil))
	q.Account = ptr("same-account")
	r.set("codex", q)
	late := quotaWith(2, heldCredit("b", "available", nil), heldCredit("a", "available", nil))
	late.Account = q.Account
	r.set("far/codex", late)
	r.call = func() (any, error) { return nil, context.DeadlineExceeded }
	entered, release := make(chan struct{}), make(chan struct{})
	d := r.dep()
	get := d.Get
	d.Get = func(key string) (qm.Quota, bool) {
		v, ok := get(key)
		if key == "far/codex" {
			close(entered)
			<-release
		}
		return v, ok
	}
	done := make(chan error, 1)
	go func() { _, err := d.redeem(context.Background(), "far", nil, nil, r.now); done <- err }()
	<-entered
	_ = r.use("local", nil, nil)
	close(release)
	<-done
	if got := r.ids(); len(got) != 2 || got[0] != "a" || got[1] != "a" {
		t.Fatalf("calls %v", got)
	}
	if r.onces[0] != r.onces[1] {
		t.Fatalf("keys %v", r.onces)
	}
}

func TestResetMultipleUnknownCreditsRemainPendingIndependently(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(3, heldCredit("a", "available", nil), heldCredit("b", "available", nil), heldCredit("c", "available", nil)))
	r.call = func() (any, error) { return nil, context.DeadlineExceeded }
	_ = r.use("local", nil, nil)
	b := "b"
	_ = r.use("local", nil, &b)
	_ = r.use("local", nil, nil)
	r.set("codex", quotaWith(2, heldCredit("c", "available", nil), heldCredit("b", "available", nil)))
	_ = r.use("local", nil, nil)
	if got := r.ids(); len(got) != 4 || got[0] != "a" || got[1] != "b" || got[2] != "a" || got[3] != "b" {
		t.Fatalf("calls %v", got)
	}
	if r.onces[0] != r.onces[2] || r.onces[1] != r.onces[3] {
		t.Fatalf("keys %v", r.onces)
	}
}

func TestResetLateOldSnapshotCannotPassAnInflightCredit(t *testing.T) {
	r := newOnceRig()
	q := quotaWith(1, heldCredit("a", "available", nil))
	q.Account = ptr("same-account")
	r.set("codex", q)
	r.set("far/codex", q)
	reading, releaseRead, entered, releaseRPC := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	r.call = func() (any, error) { close(entered); <-releaseRPC; return nil, context.DeadlineExceeded }
	d := r.dep()
	get := d.Get
	d.Get = func(key string) (qm.Quota, bool) { v, ok := get(key); close(reading); <-releaseRead; return v, ok }
	second := make(chan error, 1)
	go func() { _, err := d.redeem(context.Background(), "far", nil, nil, r.now); second <- err }()
	<-reading
	first := make(chan error, 1)
	go func() { first <- r.use("local", nil, nil) }()
	<-entered
	close(releaseRead)
	err := <-second
	close(releaseRPC)
	<-first
	expectReason(t, err, "reset_credit_in_progress")
	if got := r.ids(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("calls %v", got)
	}
}

func TestResetOtherKeyCannotChooseNextWhileFirstPreparesRPC(t *testing.T) {
	r := newOnceRig()
	first := quotaWith(2, heldCredit("a", "available", nil), heldCredit("b", "available", nil))
	first.Account = ptr("same-account")
	other := quotaWith(2, heldCredit("b", "available", nil), heldCredit("a", "available", nil))
	other.Account = first.Account
	r.set("codex:first", first)
	r.set("far/codex", other)
	entered, release := make(chan struct{}), make(chan struct{})
	d := r.dep()
	d.Home = func(context.Context, string, string) (*string, error) { close(entered); <-release; return nil, nil }
	done := make(chan error, 1)
	id := "first"
	go func() { _, err := d.redeem(context.Background(), "local", &id, nil, r.now); done <- err }()
	<-entered
	err := r.use("far", nil, nil)
	close(release)
	<-done
	expectReason(t, err, "reset_credit_in_progress")
	if got := r.ids(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("calls %v", got)
	}
}

func TestResetRedeemingPriorCannotBeReplacedByAnotherPendingCredit(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(2, heldCredit("a", "available", nil), heldCredit("b", "available", nil)))
	r.call = func() (any, error) { return nil, context.DeadlineExceeded }
	_ = r.use("local", nil, nil)
	b := "b"
	_ = r.use("local", nil, &b)
	r.set("codex", quotaWith(1, heldCredit("b", "available", nil), heldCredit("a", "redeeming", nil)))
	expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
	if got := r.ids(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("calls %v", got)
	}
}

func TestResetDefinitiveRefusalClearsOnlyItsOwnCredit(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(3, heldCredit("a", "available", nil), heldCredit("c", "available", nil), heldCredit("b", "available", nil)))
	r.call = func() (any, error) { return nil, context.DeadlineExceeded }
	_ = r.use("local", nil, nil)
	c := "c"
	_ = r.use("local", nil, &c)
	r.call = func() (any, error) { return map[string]any{"outcome": "noCredit"}, nil }
	b := "b"
	_ = r.use("local", nil, &b)
	r.set("codex", quotaWith(3, heldCredit("c", "available", nil), heldCredit("a", "available", nil), heldCredit("b", "available", nil)))
	_ = r.use("local", nil, nil)
	if got := r.ids(); len(got) != 4 || got[0] != "a" || got[1] != "c" || got[2] != "b" || got[3] != "a" {
		t.Fatalf("calls %v", got)
	}
}

func TestResetOlderSnapshotCannotClearPending(t *testing.T) {
	for _, list := range []bool{false, true} {
		t.Run(map[bool]string{true: "list", false: "count"}[list], func(t *testing.T) {
			r := newOnceRig()
			first := quotaWith(2)
			if list {
				first = quotaWith(2, heldCredit("a", "available", nil), heldCredit("b", "available", nil))
			}
			first.UpdatedAt = "2026-12-12T00:00:02Z"
			r.set("codex", first)
			r.call = func() (any, error) { return nil, context.DeadlineExceeded }
			_ = r.use("local", nil, nil)
			older := quotaWith(1)
			if list {
				older = quotaWith(1, heldCredit("b", "available", nil))
			}
			older.UpdatedAt = "2026-12-12T00:00:01Z"
			r.set("codex", older)
			expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
			older.UpdatedAt = ""
			r.set("codex", older)
			expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
			older.UpdatedAt = first.UpdatedAt
			r.set("codex", older)
			expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
			if len(r.ids()) != 1 {
				t.Fatalf("calls %v", r.ids())
			}
		})
	}
}
