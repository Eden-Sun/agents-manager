package quota

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type museQuotaWrite struct {
	key   string
	used  float64
	fence qm.Fence
}

type museProbeStore struct{ writes []museQuotaWrite }

func (*museProbeStore) Get(string) (qm.Quota, bool) { return qm.Quota{}, false }

func (s *museProbeStore) SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error {
	if fence == nil || q.FiveHour == nil || q.SevenDay == nil || q.SevenDay.UsedPct != 1 ||
		q.Source != "muse-usage" || q.Plan == nil || *q.Plan != "Fake Tier" {
		return fmt.Errorf("invalid quota write: %+v fence=%+v", q, fence)
	}
	s.writes = append(s.writes, museQuotaWrite{qm.QuotaKey(host, base), q.FiveHour.UsedPct, *fence})
	return nil
}

func TestMuseProbeKeepsItsAccountsSeparateAndHonorsPollBackoff(t *testing.T) {
	clock := portstest.NewFakeClock(0)
	snapshots := toolsMap{"local": {}}
	store := &museProbeStore{}
	fence := ports.HostFence{HostID: "local", Generation: 3}
	exe, home := "/fixture/muse", "/fixture/secondary"
	var calls []string
	var logins []string
	emits := 0
	var disabled, loggedOut bool
	d := MuseDeps{
		Disabled: func(_ context.Context, host, kind string) bool {
			if host != "local" || kind != "muse" {
				t.Fatalf("disabled check: %s %s", host, kind)
			}
			return disabled
		},
		Fence:     func(context.Context, string) (*ports.HostFence, error) { return &fence, nil },
		IsCurrent: func(_ context.Context, got ports.HostFence) bool { return got == fence },
		Tools:     snapshots,
		Detect:    func(context.Context, string) error { t.Fatal("cached tools must not be redetected"); return nil },
		CLI: func(_ context.Context, host string, config *string, args string) (string, error) {
			if host != "local" || args != "usage --json" {
				t.Fatalf("unexpected CLI call: %s %s", host, args)
			}
			calls = append(calls, "default")
			used := 7
			if config != nil {
				calls[len(calls)-1] = *config
				used = 42
			}
			if loggedOut {
				return "muse usage: not logged in: run muse login first", nil
			}
			return fmt.Sprintf(`{"allowance":{"asOfMs":1797005202232,"tier":"Fake Tier","weekly":{"resetsAtMs":1797206400000,"usedPercent":1},"window":{"resetsAtMs":1797022653000,"usedPercent":%d}},"schemaVersion":1}`, used), nil
		},
		Identities: func(context.Context, string) []tools.Identity {
			return []tools.Identity{{Name: "secondary", Kind: "muse"}, {Name: "shared", Kind: "muse"}}
		},
		IdentityHome: func(_ context.Context, host string, id *string, kind, env string) (*string, error) {
			if host != "local" || kind != "muse" || env != "XDG_CONFIG_HOME" {
				t.Fatalf("identity lookup: %s %s %s", host, kind, env)
			}
			if *id == "secondary" {
				return &home, nil
			}
			return nil, nil
		},
		Base: func(_, kind string, id *string) string { return qm.QuotaBase(kind, id) },
		SetLoggedIn: func(_ context.Context, host string, fence ports.HostFence, loggedIn bool) bool {
			logins = append(logins, fmt.Sprintf("default:%v", loggedIn))
			return true
		},
		RecordIdentityLogin: func(_ context.Context, host, name string, _ ports.HostFence, loggedIn bool) bool {
			logins = append(logins, fmt.Sprintf("%s:%v", name, loggedIn))
			return true
		},
		EmitHostChanged: func(context.Context, ports.HostFence) { emits++ },
		Store:           store, Backoff: NewBackoff(clock.Now),
	}
	ctx := t.Context()
	if ok, err := d.RefreshMuse(ctx, "local"); ok || err != nil {
		t.Fatalf("missing tool: %v %v", ok, err)
	}
	snapshots["local"] = tools.HostTools{Tools: map[string]tools.ToolInfo{"muse": {Path: &exe, Installed: true}}}
	disabled = true
	if ok, err := d.RefreshMuse(ctx, "local"); ok || err != nil || len(calls) != 0 || len(store.writes) != 0 {
		t.Fatalf("skipped probes ran CLI or wrote: %v %v %v %v", ok, err, calls, store.writes)
	}
	disabled = false
	writePair := []museQuotaWrite{{"muse:secondary", 42, qm.Fence{Host: "local", Generation: 3}}, {"muse", 7, qm.Fence{Host: "local", Generation: 3}}}
	checkWrites := func(pairs int) {
		t.Helper()
		var want []museQuotaWrite
		for range pairs {
			want = append(want, writePair...)
		}
		if !reflect.DeepEqual(store.writes, want) {
			t.Fatalf("writes = %+v, want %+v", store.writes, want)
		}
	}
	if ok, err := d.RefreshMuse(ctx, "local"); !ok || err != nil {
		t.Fatalf("first probe: %v %v", ok, err)
	}
	checkWrites(1)
	if want := []string{"secondary:true", "default:true"}; !reflect.DeepEqual(logins, want) {
		t.Fatalf("logins after first probe = %v, want %v", logins, want)
	}
	loggedOut = true
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Fatalf("logged-out poll = %v %v", got, err)
	}
	checkWrites(1)
	if want := []string{"secondary:true", "default:true", "secondary:false", "default:false"}; !reflect.DeepEqual(logins, want) {
		t.Fatalf("logins after logged-out poll = %v, want %v", logins, want)
	}
	if emits != 2 {
		t.Fatalf("host-changed emits = %d, want 2 (one per poll with a login change)", emits)
	}
	loggedOut = false
	clock.Advance(59 * time.Second)
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got != nil || err != nil || len(calls) != 4 {
		t.Fatalf("parked poll = %v %v, calls %v", got, err, calls)
	}
	if ok, err := d.RefreshMuse(ctx, "local"); !ok || err != nil {
		t.Fatalf("manual during backoff: %v %v", ok, err)
	}
	checkWrites(2)
	clock.Advance(time.Second)
	if got, err := d.RefreshMuseIfDue(ctx, "local"); got == nil || !*got || err != nil {
		t.Fatalf("poll at 1 minute: %v %v", got, err)
	}
	checkWrites(3)
	wantCalls := []string{home, "default", home, "default", home, "default", home, "default"}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("CLI calls = %v, want %v", calls, wantCalls)
	}
}
