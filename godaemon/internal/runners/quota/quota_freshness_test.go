package quota

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type freshMuseStore struct{ writes int }

func (*freshMuseStore) Get(string) (qm.Quota, bool) { return qm.Quota{}, false }
func (s *freshMuseStore) SetFenced(string, string, qm.Quota, *qm.Fence) error {
	s.writes++
	return nil
}

func museFreshnessDeps(t *testing.T, clock *portstest.FakeClock, calls *int, failing *bool) MuseDeps {
	t.Helper()
	fence := ports.HostFence{HostID: "local", Generation: 1}
	exe := "/fixture/muse"
	return MuseDeps{
		Disabled: func(context.Context, string, string) bool { return false },
		Fence:    func(context.Context, string) (*ports.HostFence, error) { return &fence, nil },
		IsCurrent: func(_ context.Context, got ports.HostFence) bool {
			return got == fence
		},
		Tools: toolsMap{"local": {Tools: map[string]tools.ToolInfo{"muse": {Path: &exe, Installed: true}}}},
		Detect: func(context.Context, string) error {
			t.Error("cached tools must not be redetected")
			return nil
		},
		CLI: func(context.Context, string, *string, string) (string, error) {
			*calls++
			if *failing {
				return "", errors.New("probe boom")
			}
			return `{"allowance":{"asOfMs":1797005202232,"tier":"Fake Tier","weekly":{"resetsAtMs":1797206400000,"usedPercent":1},"window":{"resetsAtMs":1797022653000,"usedPercent":7}},"schemaVersion":1}`, nil
		},
		Identities: func(context.Context, string) []tools.Identity { return nil },
		Base:       func(_, kind string, id *string) string { return qm.QuotaBase(kind, id) },
		Store:      &freshMuseStore{},
		Backoff:    NewBackoff(clock.Now),
	}
}

func TestMuseFailureRetriesAfterOneMinuteThenGrowsAndSuccessResets(t *testing.T) {
	clock := portstest.NewFakeClock(0)
	calls := 0
	failing := true
	d := museFreshnessDeps(t, clock, &calls, &failing)
	ctx := t.Context()
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err == nil || calls != 1 {
		t.Fatalf("first failure: got=%v err=%v calls=%d", got, err, calls)
	}
	clock.Advance(59 * time.Second)
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err != nil || calls != 1 {
		t.Fatalf("still parked at 59s: got=%v err=%v calls=%d", got, err, calls)
	}
	clock.Advance(time.Second)
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err == nil || calls != 2 {
		t.Fatalf("retry at 1 minute: got=%v err=%v calls=%d", got, err, calls)
	}
	clock.Advance(time.Minute + 59*time.Second)
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err != nil || calls != 2 {
		t.Fatalf("second failure parks 2 minutes: got=%v err=%v calls=%d", got, err, calls)
	}
	clock.Advance(time.Second)
	failing = false
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got == nil || !*got || err != nil || calls != 3 {
		t.Fatalf("retry at 2 minutes succeeds: got=%v err=%v calls=%d", got, err, calls)
	}
	failing = true
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err == nil || calls != 4 {
		t.Fatalf("failure after success: got=%v err=%v calls=%d", got, err, calls)
	}
	clock.Advance(59 * time.Second)
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err != nil || calls != 4 {
		t.Fatalf("success reset the growth to 1 minute: got=%v err=%v calls=%d", got, err, calls)
	}
	clock.Advance(time.Second)
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err == nil || calls != 5 {
		t.Fatalf("retry 1 minute after success reset: got=%v err=%v calls=%d", got, err, calls)
	}
}

func TestMuseManualRefreshSuccessResetsTheFailureBackoff(t *testing.T) {
	clock := portstest.NewFakeClock(0)
	calls := 0
	failing := true
	d := museFreshnessDeps(t, clock, &calls, &failing)
	ctx := t.Context()
	for range 2 {
		if _, err := d.RefreshMuseIfDue(ctx, "local"); err == nil {
			t.Fatal("poll must fail")
		}
		clock.Advance(time.Minute)
	}
	if !d.Backoff.CoolingDown("local") || calls != 2 {
		t.Fatalf("second failure parks the host: calls=%d", calls)
	}
	failing = false
	if ok, err := d.RefreshMuse(ctx, "local"); !ok || err != nil || calls != 3 {
		t.Fatalf("manual refresh: ok=%v err=%v calls=%d", ok, err, calls)
	}
	if d.Backoff.CoolingDown("local") {
		t.Fatal("a successful manual refresh must end the failure wait")
	}
	failing = true
	if _, err := d.RefreshMuseIfDue(ctx, "local"); err == nil || calls != 4 {
		t.Fatalf("poll after manual success probes at once: err=%v calls=%d", err, calls)
	}
	clock.Advance(time.Minute)
	if d.Backoff.CoolingDown("local") {
		t.Fatal("the failure after a manual success waits 1 minute, not the grown delay")
	}
}

func TestMuseRefreshAfterLoginClearsBackoffAndProbesImmediately(t *testing.T) {
	clock := portstest.NewFakeClock(0)
	calls := 0
	failing := true
	d := museFreshnessDeps(t, clock, &calls, &failing)
	ctx := t.Context()
	for range 2 {
		if _, err := d.RefreshMuseIfDue(ctx, "local"); err == nil {
			t.Fatal("poll must fail")
		}
		clock.Advance(time.Minute)
	}
	if !d.Backoff.CoolingDown("local") || calls != 2 {
		t.Fatalf("second failure parks the host: calls=%d", calls)
	}
	failing = false
	if ok, err := d.RefreshAfterLogin(ctx, "local"); !ok || err != nil || calls != 3 {
		t.Fatalf("refresh after login: ok=%v err=%v calls=%d", ok, err, calls)
	}
	if d.Backoff.CoolingDown("local") {
		t.Fatal("a post-login refresh must end the failure wait")
	}
	failing = true
	if _, err := d.RefreshMuseIfDue(ctx, "local"); err == nil || calls != 4 {
		t.Fatalf("poll after post-login success probes at once: err=%v calls=%d", err, calls)
	}
	clock.Advance(time.Minute)
	if d.Backoff.CoolingDown("local") {
		t.Fatal("the failure after a post-login success waits 1 minute, not the grown delay")
	}
}

func TestGrokManualRefreshSuccessResetsTheFailureBackoff(t *testing.T) {
	d, h, _, _ := grokFixture(t)
	now := time.Unix(1_700_000_000, 0)
	d.Backoff = NewBackoff(func() time.Time { return now })
	ctx := t.Context()
	h.screen = "Loading…"
	for range 2 {
		if _, err := d.RefreshGrokIfDue(ctx, "m4p"); err == nil {
			t.Fatal("poll must fail")
		}
		now = now.Add(time.Minute)
	}
	if !d.Backoff.CoolingDown("m4p/grok") {
		t.Fatal("second failure parks the host")
	}
	h.screen = grokUsageScreen
	if ok, err := d.RefreshGrok(ctx, "m4p"); !ok || err != nil {
		t.Fatalf("manual refresh: ok=%v err=%v", ok, err)
	}
	if d.Backoff.CoolingDown("m4p/grok") {
		t.Fatal("a successful manual refresh must end the failure wait")
	}
	if got := d.Backoff.ParkFailure("m4p/grok", GrokRetryAfterFailure); got != time.Minute {
		t.Fatalf("the failure after a manual success waits %v, want 1 minute", got)
	}
}

func TestAgyManualRefreshSuccessResetsTheFailureBackoff(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	now := time.Unix(1_700_000_000, 0)
	f.d.Backoff = NewFencedCooldowns(func() time.Time { return now })
	ctx := t.Context()
	fence := ports.HostFence{HostID: "m4p", Generation: 1}
	f.h.screen = quotaagy.PaneBegin + "\n"
	for range 2 {
		if _, err := f.d.RefreshIfDue(ctx, "m4p"); err == nil {
			t.Fatal("poll must fail")
		}
		now = now.Add(time.Minute)
	}
	if !f.d.Backoff.Active("m4p/agy", fence) {
		t.Fatal("second failure parks the host")
	}
	f.h.screen = agyScreen(agyUsageJSON, 0)
	if ok, err := f.d.RefreshAgy(ctx, "m4p"); !ok || err != nil {
		t.Fatalf("manual refresh: ok=%v err=%v", ok, err)
	}
	if f.d.Backoff.Active("m4p/agy", fence) {
		t.Fatal("a successful manual refresh must end the failure wait")
	}
	if got := f.d.Backoff.NoteFailure("m4p/agy", fence, AgyRetryAfterFailure); got != time.Minute {
		t.Fatalf("the failure after a manual success waits %v, want 1 minute", got)
	}
}

func TestClaudeFailureDelayGrowsToFiveMinutesAndLoggedOutStaysThirty(t *testing.T) {
	t0 := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	now := t0
	s := NewClaudeProbeState(func() time.Time { return now })
	key := "test/claude:a"
	s.Park(key, false)
	if !s.CoolingDownAt(key, true, true, t0.Add(59*time.Second)) || s.CoolingDownAt(key, true, true, t0.Add(time.Minute)) {
		t.Fatal("first failure must retry after 1 minute")
	}
	now = t0.Add(time.Minute)
	s.Park(key, false)
	if !s.CoolingDownAt(key, true, true, now.Add(119*time.Second)) || s.CoolingDownAt(key, true, true, now.Add(2*time.Minute)) {
		t.Fatal("second failure must retry after 2 minutes")
	}
	now = now.Add(2 * time.Minute)
	s.Park(key, false)
	if !s.CoolingDownAt(key, true, true, now.Add(239*time.Second)) || s.CoolingDownAt(key, true, true, now.Add(4*time.Minute)) {
		t.Fatal("third failure must retry after 4 minutes")
	}
	now = now.Add(4 * time.Minute)
	s.Park(key, false)
	if !s.CoolingDownAt(key, true, true, now.Add(299*time.Second)) || s.CoolingDownAt(key, true, true, now.Add(5*time.Minute)) {
		t.Fatal("fourth failure must be capped at 5 minutes")
	}
	s.Unpark(key)
	s.Park(key, false)
	if !s.CoolingDownAt(key, true, true, now.Add(59*time.Second)) || s.CoolingDownAt(key, true, true, now.Add(time.Minute)) {
		t.Fatal("success must reset the growth to 1 minute")
	}
	out := "test/claude:out"
	s.Park(out, true)
	if !s.CoolingDownAt(out, false, false, now.Add(29*time.Minute)) || s.CoolingDownAt(out, false, false, now.Add(30*time.Minute)) {
		t.Fatal("logged out must still park 30 minutes")
	}
	if s.UsageFreshAt(key, now.Add(time.Minute)) {
		t.Fatal("a failure must not count as a usage probe")
	}
}

func TestAgyFencedFailureDelayGrowsToFifteenMinutesAndClearResets(t *testing.T) {
	t0 := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	now := t0
	c := NewFencedCooldowns(func() time.Time { return now })
	fence := ports.HostFence{HostID: "m4p", Generation: 1}
	key := "m4p/agy"
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for _, w := range want {
		if got := c.NoteFailure(key, fence, AgyRetryAfterFailure); got != w {
			t.Fatalf("delay = %v, want %v", got, w)
		}
		if !c.Active(key, fence) {
			t.Fatal("must be cooling down right after a failure")
		}
		now = now.Add(w)
		if c.Active(key, fence) {
			t.Fatalf("must retry after %v", w)
		}
	}
	c.NoteFailure(key, fence, AgyRetryAfterFailure)
	c.Clear(key, fence)
	if got := c.NoteFailure(key, fence, AgyRetryAfterFailure); got != time.Minute {
		t.Fatalf("clear must reset to 1 minute, got %v", got)
	}
	if other := c.NoteFailure("m4p#agy:ag1", fence, AgyRetryAfterFailure); other != time.Minute {
		t.Fatalf("identity key starts at 1 minute, got %v", other)
	}
}

func TestBackoffFailureDelayGrowsAndClearResets(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	b := NewBackoff(func() time.Time { return now })
	key := "m4p/grok"
	for _, w := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		if got := b.ParkFailure(key, GrokRetryAfterFailure); got != w {
			t.Fatalf("delay = %v, want %v", got, w)
		}
		now = now.Add(w - time.Second)
		if !b.CoolingDown(key) {
			t.Fatalf("must still cool down before %v", w)
		}
		now = now.Add(time.Second)
		if b.CoolingDown(key) {
			t.Fatalf("must retry after %v", w)
		}
	}
	b.Clear(key)
	if got := b.ParkFailure(key, GrokRetryAfterFailure); got != time.Minute {
		t.Fatalf("clear must reset to 1 minute, got %v", got)
	}
	b.ForgetHost("m4p")
	if got := b.ParkFailure(key, GrokRetryAfterFailure); got != time.Minute {
		t.Fatalf("forget host must reset to 1 minute, got %v", got)
	}
}

func TestCodexTokenExpiredExposesOnlyLoginExpiredReason(t *testing.T) {
	f := newCodexFixture(t)
	used := 20.0
	f.store.set["m4p/codex"] = qm.Quota{FiveHour: &qm.Window{UsedPct: used}, Source: "codex-app-server", UpdatedAt: "2026-09-15T09:00:00Z"}
	f.rpcErr = errors.New("codex app-server rpc failed: 401 Unauthorized token_expired refresh_token=secret-value-123")
	if ok, err := f.d.RefreshCodex(context.Background(), "m4p"); ok || err == nil {
		t.Fatalf("expired login refresh = %v %v", ok, err)
	}
	q, ok := f.store.Get("m4p/codex")
	if !ok || q.ErrorReason == nil || *q.ErrorReason != "login_expired" {
		t.Fatalf("stored reason = %+v ok=%v", q.ErrorReason, ok)
	}
	if q.FiveHour == nil || q.FiveHour.UsedPct != used {
		t.Fatalf("previous reading must be kept: %+v", q.FiveHour)
	}
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret-value-123") || strings.Contains(string(raw), "401") {
		t.Fatalf("raw error must never be exposed: %s", raw)
	}
	f.rpcErr = nil
	if ok, err := f.d.RefreshCodex(context.Background(), "m4p"); !ok || err != nil {
		t.Fatalf("refresh after login = %v %v", ok, err)
	}
	q, _ = f.store.Get("m4p/codex")
	if q.ErrorReason != nil {
		t.Fatalf("a fresh reading must clear the reason, got %q", *q.ErrorReason)
	}
}

func TestCodexTokenExpiredWithoutAPriorReadingStillExposesReason(t *testing.T) {
	f := newCodexFixture(t)
	f.rpcErr = errors.New("401 token_expired")
	if ok, err := f.d.RefreshCodex(context.Background(), "m4p"); ok || err == nil {
		t.Fatalf("expired login refresh = %v %v", ok, err)
	}
	q, ok := f.store.Get("m4p/codex")
	if !ok || q.ErrorReason == nil || *q.ErrorReason != "login_expired" {
		t.Fatalf("stored reason = %+v ok=%v", q.ErrorReason, ok)
	}
	value, err := qm.QuotaValue(q, false)
	if err != nil {
		t.Fatal(err)
	}
	if value["error_reason"] != "login_expired" {
		t.Fatalf("api value = %v", value["error_reason"])
	}
}

func TestCodexStatuslineDoesNotClearLoginExpired(t *testing.T) {
	f := newCodexFixture(t)
	realStore := qm.NewStore(t.TempDir(), nil, museAllowHosts{}, restartCache{}, nil)
	f.d.Store = realStore
	fence := &qm.Fence{Host: "m4p", Generation: 1}
	seed := qm.Quota{FiveHour: &qm.Window{UsedPct: 20}, Source: "codex-app-server", UpdatedAt: "2026-09-15T09:00:00Z"}
	if err := realStore.SetFenced("m4p", "codex", seed, fence); err != nil {
		t.Fatal(err)
	}
	f.rpcErr = errors.New("401 token_expired")
	if ok, err := f.d.RefreshCodex(context.Background(), "m4p"); ok || err == nil {
		t.Fatalf("expired login refresh = %v %v", ok, err)
	}
	f.runs = []CodexPaneRun{{RunID: "r1", PaneID: "%1"}}
	f.screens["%1"] = codexScreen(70)
	if wrote := f.d.RefreshFromPanes(context.Background(), "m4p"); wrote != 1 {
		t.Fatalf("RefreshFromPanes wrote = %d, want 1", wrote)
	}
	q, ok := realStore.Get("m4p/codex")
	if !ok || q.ErrorReason == nil || *q.ErrorReason != qm.ErrorReasonLoginExpired {
		t.Fatalf("statusline reading cleared login_expired: ok=%v reason=%v", ok, q.ErrorReason)
	}
	f.rpcErr = nil
	if ok, err := f.d.RefreshCodex(context.Background(), "m4p"); !ok || err != nil {
		t.Fatalf("refresh after login = %v %v", ok, err)
	}
	q, ok = realStore.Get("m4p/codex")
	if !ok || q.ErrorReason != nil {
		t.Fatalf("real RPC reading must clear login_expired: ok=%v reason=%v", ok, q.ErrorReason)
	}
}
