package quota

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type rawMuseStore struct {
	data map[string]qm.Quota
}

func (s *rawMuseStore) Get(key string) (qm.Quota, bool) {
	q, ok := s.data[key]
	return q, ok
}

func (s *rawMuseStore) SetFenced(host, base string, q qm.Quota, _ *qm.Fence) error {
	key := qm.QuotaKey(host, base)
	stamp := q.UpdatedAt
	for _, w := range []*qm.Window{q.FiveHour, q.SevenDay} {
		if w != nil && w.ObservedAt == nil {
			v := stamp
			w.ObservedAt = &v
		}
	}
	s.data[key] = q.Clone()
	return nil
}

func museStrp(s string) *string { return &s }

type museAllowHosts struct{}

func (museAllowHosts) IsCurrent(*qm.Fence) bool { return true }
func (museAllowHosts) Known(string) bool        { return true }

func TestMuseServerSentNoUsageClearsObservedAtWithoutMutatingStore(t *testing.T) {
	t.Parallel()
	oldAt := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	now := oldAt.Add(30 * time.Minute)
	fiveReset := qm.FormatTime(now.Add(2 * time.Hour))
	sevenReset := qm.FormatTime(now.Add(48 * time.Hour))
	hitAt := qm.FormatTime(oldAt)
	hitUntil := qm.FormatTime(now.Add(2 * time.Hour))
	oldStamp := qm.FormatTime(oldAt)

	origFive := &qm.Window{UsedPct: 96, ResetsAt: &fiveReset, ObservedAt: museStrp(oldStamp)}
	origSeven := &qm.Window{UsedPct: 75, ResetsAt: &sevenReset, ObservedAt: museStrp(oldStamp)}
	store := &rawMuseStore{
		data: map[string]qm.Quota{
			"muse": {
				FiveHour:  origFive,
				SevenDay:  origSeven,
				LimitHit:  &qm.LimitHit{At: hitAt, Until: &hitUntil, Bucket: museStrp("five_hour")},
				UpdatedAt: oldStamp,
				Source:    "muse-usage",
			},
		},
	}

	d := MuseDeps{
		Store:   store,
		Backoff: NewBackoff(func() time.Time { return now }),
	}
	got, err := d.parseUsageText(`{"allowance":null,"reason":"server_sent_no_usage"}`, "local", muse.Kind)
	if err != nil {
		t.Fatalf("parseUsageText failed: %v", err)
	}
	if origFive.ObservedAt == nil || *origFive.ObservedAt != oldStamp {
		t.Fatalf("shared store FiveHour.ObservedAt was mutated: %v", origFive.ObservedAt)
	}
	if origSeven.ObservedAt == nil || *origSeven.ObservedAt != oldStamp {
		t.Fatalf("shared store SevenDay.ObservedAt was mutated: %v", origSeven.ObservedAt)
	}
	if got.FiveHour == nil || got.FiveHour.ObservedAt != nil {
		t.Fatalf("kept FiveHour.ObservedAt must be cleared: %+v", got.FiveHour)
	}
	if got.SevenDay == nil || got.SevenDay.ObservedAt != nil {
		t.Fatalf("kept SevenDay.ObservedAt must be cleared: %+v", got.SevenDay)
	}
	if got.FiveHour.UsedPct != 96 || !got.FiveHour.Critical() || !got.FiveHour.Low() {
		t.Fatalf("FiveHour flags must stay intact: %+v", got.FiveHour)
	}
	if got.SevenDay.UsedPct != 75 || !got.SevenDay.Low() || got.SevenDay.Critical() {
		t.Fatalf("SevenDay flags must stay intact: %+v", got.SevenDay)
	}
	if got.LimitHit == nil || got.LimitHit.At != hitAt || got.LimitHit.Until == nil || *got.LimitHit.Until != hitUntil {
		t.Fatalf("LimitHit must be preserved: %+v", got.LimitHit)
	}
	wantStamp := qm.FormatTime(now)
	if got.UpdatedAt != wantStamp {
		t.Fatalf("UpdatedAt = %q, want %q", got.UpdatedAt, wantStamp)
	}
}

func TestMuseServerSentNoUsageStampsViaStoreAndEmptiesExpiredWeek(t *testing.T) {
	t.Parallel()
	oldAt := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	now := oldAt.Add(30 * time.Minute)
	fiveReset := qm.FormatTime(now.Add(2 * time.Hour))
	pastWeekReset := qm.FormatTime(now.Add(-5 * time.Minute))
	oldStamp := qm.FormatTime(oldAt)

	store := qm.NewStore(t.TempDir(), nil, museAllowHosts{}, restartCache{}, nil)
	seed := qm.Quota{
		FiveHour:  &qm.Window{UsedPct: 80, ResetsAt: &fiveReset, ObservedAt: museStrp(oldStamp)},
		SevenDay:  &qm.Window{UsedPct: 97, ResetsAt: &pastWeekReset, ObservedAt: museStrp(oldStamp)},
		LimitHit:  &qm.LimitHit{At: oldStamp, Until: museStrp(qm.FormatTime(now.Add(2 * time.Hour))), Bucket: museStrp("five_hour")},
		UpdatedAt: oldStamp,
		Source:    "muse-usage",
	}
	if err := store.SetFenced("local", muse.Kind, seed, nil); err != nil {
		t.Fatalf("seed SetFenced failed: %v", err)
	}

	fence := ports.HostFence{HostID: "local", Generation: 1}
	exe := "/fixture/muse"
	d := MuseDeps{
		Disabled:   func(context.Context, string, string) bool { return false },
		Fence:      func(context.Context, string) (*ports.HostFence, error) { return &fence, nil },
		IsCurrent:  func(_ context.Context, got ports.HostFence) bool { return got == fence },
		Tools:      toolsMap{"local": {Tools: map[string]tools.ToolInfo{"muse": {Path: &exe, Installed: true}}}},
		Identities: func(context.Context, string) []tools.Identity { return nil },
		Base:       func(_, kind string, id *string) string { return qm.QuotaBase(kind, id) },
		CLI: func(context.Context, string, *string, string) (string, error) {
			return `{"allowance":null,"reason":"server_sent_no_usage"}`, nil
		},
		Store:   store,
		Backoff: NewBackoff(func() time.Time { return now }),
	}

	ok, err := d.RefreshMuse(context.Background(), "local")
	if !ok || err != nil {
		t.Fatalf("RefreshMuse failed: ok=%v err=%v", ok, err)
	}

	wantStamp := qm.FormatTime(now)
	got, exists := store.Get("muse")
	if !exists {
		t.Fatal("stored muse quota missing")
	}
	if got.UpdatedAt != wantStamp {
		t.Fatalf("UpdatedAt = %q, want %q", got.UpdatedAt, wantStamp)
	}
	if got.FiveHour == nil || got.FiveHour.ObservedAt == nil || *got.FiveHour.ObservedAt != wantStamp {
		t.Fatalf("FiveHour.ObservedAt = %+v, want %q", got.FiveHour, wantStamp)
	}
	if got.FiveHour.UsedPct != 80 || !got.FiveHour.Low() {
		t.Fatalf("FiveHour value/flags changed: %+v", got.FiveHour)
	}
	if got.SevenDay == nil || got.SevenDay.UsedPct != 0 || got.SevenDay.ResetsAt != nil || got.SevenDay.Low() || got.SevenDay.Critical() {
		t.Fatalf("expired SevenDay must be emptied: %+v", got.SevenDay)
	}
	if got.SevenDay.ObservedAt == nil || *got.SevenDay.ObservedAt != wantStamp {
		t.Fatalf("emptied SevenDay.ObservedAt = %+v, want %q", got.SevenDay, wantStamp)
	}
	if got.LimitHit == nil {
		t.Fatal("active LimitHit must be preserved")
	}
}

func TestMuseRealFailuresKeepOldObservedAt(t *testing.T) {
	t.Parallel()
	oldAt := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	now := oldAt.Add(30 * time.Minute)
	fiveReset := qm.FormatTime(now.Add(2 * time.Hour))
	oldStamp := qm.FormatTime(oldAt)

	for _, tc := range []struct {
		name string
		out  string
		err  error
	}{
		{name: "cli_error", err: errors.New("probe boom")},
		{name: "not_logged_in", out: "muse usage: not logged in: run `muse login` first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := qm.NewStore(t.TempDir(), nil, museAllowHosts{}, restartCache{}, nil)
			seed := qm.Quota{
				FiveHour:  &qm.Window{UsedPct: 40, ResetsAt: &fiveReset, ObservedAt: museStrp(oldStamp)},
				UpdatedAt: oldStamp,
				Source:    "muse-usage",
			}
			if err := store.SetFenced("local", muse.Kind, seed, nil); err != nil {
				t.Fatalf("seed SetFenced failed: %v", err)
			}
			fence := ports.HostFence{HostID: "local", Generation: 1}
			exe := "/fixture/muse"
			d := MuseDeps{
				Disabled:   func(context.Context, string, string) bool { return false },
				Fence:      func(context.Context, string) (*ports.HostFence, error) { return &fence, nil },
				IsCurrent:  func(_ context.Context, got ports.HostFence) bool { return got == fence },
				Tools:      toolsMap{"local": {Tools: map[string]tools.ToolInfo{"muse": {Path: &exe, Installed: true}}}},
				Identities: func(context.Context, string) []tools.Identity { return nil },
				Base:       func(_, kind string, id *string) string { return qm.QuotaBase(kind, id) },
				CLI: func(context.Context, string, *string, string) (string, error) {
					return tc.out, tc.err
				},
				Store:   store,
				Backoff: NewBackoff(func() time.Time { return now }),
			}
			if ok, err := d.RefreshMuse(context.Background(), "local"); ok || err == nil {
				t.Fatalf("expected failure: ok=%v err=%v", ok, err)
			}
			got, _ := store.Get("muse")
			if got.UpdatedAt != oldStamp {
				t.Fatalf("UpdatedAt changed on failure: got %q, want %q", got.UpdatedAt, oldStamp)
			}
			if got.FiveHour == nil || got.FiveHour.ObservedAt == nil || *got.FiveHour.ObservedAt != oldStamp {
				t.Fatalf("ObservedAt changed on failure: %+v", got.FiveHour)
			}
		})
	}
}
