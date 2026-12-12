package quotaapi

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type onceRig struct {
	mu      sync.Mutex
	quotas  map[string]qm.Quota
	calls   []any
	onces   []string
	call    func() (any, error)
	refresh func() error
	clock   time.Time
}

func newOnceRig() *onceRig {
	resetState.Lock()
	clear(resetState.keys)
	clear(resetState.credits)
	clear(resetState.pending)
	clear(resetState.once)
	resetState.Unlock()
	return &onceRig{quotas: map[string]qm.Quota{}, clock: time.Unix(1000, 0)}
}
func (r *onceRig) now() time.Time             { r.mu.Lock(); defer r.mu.Unlock(); return r.clock }
func (r *onceRig) set(key string, q qm.Quota) { r.mu.Lock(); defer r.mu.Unlock(); r.quotas[key] = q }
func (r *onceRig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = r.clock.Add(d)
}
func (r *onceRig) ids() []any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]any(nil), r.calls...)
}
func (r *onceRig) dep() *Redeem {
	return &Redeem{
		Base: func(_ string, id *string) string {
			if id == nil {
				return "codex"
			}
			return "codex:" + *id
		},
		Get: func(key string) (qm.Quota, bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			q, ok := r.quotas[key]
			return q, ok
		},
		Home: func(context.Context, string, string) (*string, error) { return nil, nil },
		Consume: func(_ context.Context, _ string, _ *string, _ string, p map[string]any) (any, error) {
			r.mu.Lock()
			r.calls = append(r.calls, p["creditId"])
			r.onces = append(r.onces, p["idempotencyKey"].(string))
			f := r.call
			r.mu.Unlock()
			if f != nil {
				return f()
			}
			return map[string]any{"outcome": "reset"}, nil
		},
		RefreshCodex: func(context.Context, string) (bool, error) {
			r.mu.Lock()
			f := r.refresh
			r.mu.Unlock()
			if f != nil {
				err := f()
				return err == nil, err
			}
			return true, nil
		},
		Held:    func(context.Context) []db.Bot { return nil },
		BotHost: func(context.Context, string) (string, error) { return "", nil },
		Prompt:  func(context.Context, string, string, string) error { return nil },
	}
}
func (r *onceRig) use(host string, identity, id *string) error {
	_, err := r.dep().redeem(context.Background(), host, identity, id, r.now)
	return err
}
func expectReason(t *testing.T, err error, reason string) {
	t.Helper()
	var e *ports.LcError
	if !errors.As(err, &e) || e.Body["reason"] != reason {
		t.Fatalf("error = %v, want %s", err, reason)
	}
}
func TestResetConcurrentKeysAndCreditIDs(t *testing.T) {
	for _, scenario := range []string{"same key", "different host", "different identity"} {
		t.Run(scenario, func(t *testing.T) {
			r := newOnceRig()
			r.set("codex", quotaWith(1, heldCredit("once", "available", nil)))
			if scenario == "same key" {
				r.set("codex", quotaWith(1))
			}
			r.set("far/codex", quotaWith(1, heldCredit("once", "available", nil)))
			r.set("codex:other", quotaWith(1, heldCredit("once", "available", nil)))
			entered, release := make(chan struct{}, 2), make(chan struct{})
			r.call = func() (any, error) { entered <- struct{}{}; <-release; return map[string]any{"outcome": "reset"}, nil }
			done := make(chan error, 1)
			go func() { done <- r.use("local", nil, nil) }()
			<-entered
			host := "far"
			var identity *string
			if scenario != "different host" {
				host = "local"
			}
			if scenario == "different identity" {
				identity = ptr("other")
			}
			second := make(chan error, 1)
			go func() { second <- r.use(host, identity, nil) }()
			select {
			case err := <-second:
				expectReason(t, err, "reset_credit_in_progress")
			case <-entered:
				close(release)
				<-done
				<-second
				t.Fatal("the second request reached RPC")
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if n := len(r.ids()); n != 1 {
				t.Fatalf("calls = %d", n)
			}
		})
	}
}

func TestResetSameKeyReservedBeforePicking(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(1, heldCredit("one", "available", nil)))
	d := r.dep()
	get := d.Get
	entered, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	d.Get = func(key string) (qm.Quota, bool) {
		if reads.Add(1) == 1 {
			close(entered)
			<-release
		}
		return get(key)
	}
	done := make(chan error, 1)
	go func() { _, err := d.redeem(context.Background(), "local", nil, nil, r.now); done <- err }()
	<-entered
	_, err := d.redeem(context.Background(), "local", nil, nil, r.now)
	close(release)
	firstErr := <-done
	expectReason(t, err, "reset_credit_in_progress")
	if firstErr != nil {
		t.Fatal(firstErr)
	}
}

func TestResetSuccessfulRefreshSelectsTheNextCredit(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(2, heldCredit("one", "available", nil), heldCredit("two", "available", nil)))
	r.refresh = func() error { r.set("codex", quotaWith(1, heldCredit("two", "available", nil))); return nil }
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	ids := r.ids()
	if len(ids) != 2 || ids[0] != "one" || ids[1] != "two" {
		t.Fatalf("calls = %v", ids)
	}
}

func TestResetEmptyCreditIDStillReleasesAndRetries(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(2, heldCredit("", "available", nil), heldCredit("next", "available", nil)))
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	ids := r.ids()
	if len(ids) != 2 || ids[0] != "" || ids[1] != "" {
		t.Fatalf("calls = %v", ids)
	}
}
func TestResetDifferentCreditsProceedTogether(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(1, heldCredit("one", "available", nil)))
	r.set("far/codex", quotaWith(1, heldCredit("two", "available", nil)))
	entered, release := make(chan struct{}, 2), make(chan struct{})
	r.call = func() (any, error) { entered <- struct{}{}; <-release; return map[string]any{"outcome": "reset"}, nil }
	done := make(chan error, 2)
	go func() { done <- r.use("local", nil, nil) }()
	go func() { done <- r.use("far", nil, nil) }()
	<-entered
	<-entered
	close(release)
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if len(r.ids()) != 2 {
		t.Fatalf("calls %v", r.ids())
	}
}
func TestResetRetriesSameIDUntilItDisappears(t *testing.T) {
	for _, outcome := range []string{"refresh failure", "unknown response", "already redeemed"} {
		t.Run(outcome, func(t *testing.T) {
			r := newOnceRig()
			r.set("codex", quotaWith(2, heldCredit("old", "available", nil), heldCredit("next", "available", nil)))
			if outcome == "refresh failure" {
				r.refresh = func() error { return errors.New("offline") }
			}
			if outcome == "unknown response" {
				r.call = func() (any, error) { return nil, errors.New("connection lost") }
			}
			if outcome == "already redeemed" {
				r.call = func() (any, error) { return map[string]any{"outcome": "alreadyRedeemed"}, nil }
			}
			_ = r.use("local", nil, nil)
			r.set("codex", quotaWith(2, heldCredit("next", "available", nil), heldCredit("old", "available", nil)))
			_ = r.use("local", nil, nil)
			ids := r.ids()
			if len(ids) != 2 || ids[0] != "old" || ids[1] != "old" {
				t.Fatalf("calls = %v", ids)
			}
			r.set("codex", quotaWith(1, heldCredit("next", "available", nil)))
			_ = r.use("local", nil, nil)
			ids = r.ids()
			if len(ids) != 3 || ids[2] != "next" {
				t.Fatalf("calls after refresh = %v", ids)
			}
		})
	}
}
func TestResetCountOnlyRequiresChangeOrTenMinutes(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(2))
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
	if len(r.ids()) != 1 {
		t.Fatalf("calls %v", r.ids())
	}
	r.set("codex", quotaWith(1))
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
	r.advance(10 * time.Minute)
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.ids()) != 3 {
		t.Fatalf("calls %v", r.ids())
	}
}
func TestResetExplicitSelectionAndRefusals(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(2, heldCredit("one", "available", nil), heldCredit("two", "available", nil)))
	if err := r.use("local", nil, nil); err != nil {
		t.Fatal(err)
	}
	two := "two"
	if err := r.use("local", nil, &two); err != nil {
		t.Fatal(err)
	}
	missing := "missing"
	var notFound *ports.LcError
	if err := r.use("local", nil, &missing); !errors.As(err, &notFound) || notFound.Kind != ports.LcNotFound {
		t.Fatalf("missing credit error = %v", err)
	}
	ids := r.ids()
	if len(ids) != 2 || ids[1] != "two" {
		t.Fatalf("calls %v", ids)
	}
	r.set("codex", quotaWith(0))
	expectReason(t, r.use("local", nil, nil), "no_reset_credit")
}
func TestResetReleasesAfterFailureAndPanic(t *testing.T) {
	for _, mode := range []string{"failure", "timeout", "panic"} {
		t.Run(mode, func(t *testing.T) {
			r := newOnceRig()
			r.set("codex", quotaWith(1, heldCredit("one", "available", nil)))
			r.call = func() (any, error) {
				if mode == "panic" {
					panic("fake")
				}
				if mode == "timeout" {
					return nil, context.DeadlineExceeded
				}
				return nil, errors.New("fake rejection")
			}
			var firstErr error
			var panicked any
			func() { defer func() { panicked = recover() }(); firstErr = r.use("local", nil, nil) }()
			if mode == "panic" && panicked == nil || mode != "panic" && firstErr == nil {
				t.Fatal("first attempt did not fail")
			}
			r.call = nil
			if err := r.use("local", nil, nil); err != nil {
				t.Fatalf("reservation not released: %v", err)
			}
		})
	}
}

func TestResetCancellationKeepsReservationThroughRefresh(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(1, heldCredit("one", "available", nil)))
	entered, release := make(chan struct{}), make(chan struct{})
	refreshEntered, refreshRelease := make(chan struct{}), make(chan struct{})
	r.call = func() (any, error) { close(entered); <-release; return map[string]any{"outcome": "reset"}, nil }
	r.refresh = func() error { close(refreshEntered); <-refreshRelease; return nil }
	rt := &Runtime{Known: func(context.Context, string) bool { return true }, Redeem: r.dep(), Now: r.now}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/quota/reset-credit/use", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	done := make(chan error, 1)
	go func() { _, err := useResetCredit(rt, req); done <- err }()
	<-entered
	cancel()
	expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
	close(release)
	<-refreshEntered
	expectReason(t, r.use("local", nil, nil), "reset_credit_in_progress")
	close(refreshRelease)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(r.ids()) != 1 {
		t.Fatalf("calls = %v", r.ids())
	}
}

func TestResetReleasesAfterRefreshBeforeResumingBots(t *testing.T) {
	r := newOnceRig()
	r.set("codex", quotaWith(2, heldCredit("one", "available", nil), heldCredit("two", "available", nil)))
	d := r.dep()
	var calls atomic.Int32
	d.Consume = func(context.Context, string, *string, string, map[string]any) (any, error) {
		if calls.Add(1) == 1 {
			return map[string]any{"outcome": "reset"}, nil
		}
		return map[string]any{"outcome": "nothingToReset"}, nil
	}
	d.RefreshCodex = func(context.Context, string) (bool, error) {
		r.set("codex", quotaWith(1, heldCredit("two", "available", nil)))
		return true, nil
	}
	entered, release := make(chan struct{}), make(chan struct{})
	d.Held = func(context.Context) []db.Bot { close(entered); <-release; return nil }
	done := make(chan error, 1)
	go func() { _, err := d.redeem(context.Background(), "local", nil, nil, r.now); done <- err }()
	<-entered
	_, err := d.redeem(context.Background(), "local", nil, nil, r.now)
	close(release)
	firstErr := <-done
	if err != nil || firstErr != nil || calls.Load() != 2 {
		t.Fatalf("errors = %v, %v; calls = %d", err, firstErr, calls.Load())
	}
}

func TestResetCountOnlyClearsForExplicitRefusal(t *testing.T) {
	for _, outcome := range []string{"nothingToReset", "noCredit"} {
		t.Run(outcome, func(t *testing.T) {
			r := newOnceRig()
			r.set("codex", quotaWith(1))
			r.call = func() (any, error) { return map[string]any{"outcome": outcome}, nil }
			if err := r.use("local", nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := r.use("local", nil, nil); err != nil {
				t.Fatal(err)
			}
			if len(r.ids()) != 2 {
				t.Fatalf("calls = %v", r.ids())
			}
		})
	}
}
