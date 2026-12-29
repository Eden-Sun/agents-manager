package runaux

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestNextModelSlotIsTheNextBoundaryInTheUserZone(t *testing.T) {
	taipei := mustZone(t, "Asia/Taipei")
	kolkata := mustZone(t, "Asia/Kolkata")
	cases := []struct {
		name string
		now  time.Time
		loc  *time.Location
		want time.Time
	}{
		{"exactly on a slot waits for the next one", time.Date(2026, 12, 29, 0, 0, 0, 0, taipei), taipei, time.Date(2026, 12, 29, 6, 0, 0, 0, taipei)},
		{"just before a slot", time.Date(2026, 12, 29, 5, 59, 59, 0, taipei), taipei, time.Date(2026, 12, 29, 6, 0, 0, 0, taipei)},
		{"after a slot does not catch up", time.Date(2026, 12, 29, 7, 0, 0, 0, taipei), taipei, time.Date(2026, 12, 29, 12, 0, 0, 0, taipei)},
		{"evening rolls to the next midnight", time.Date(2026, 12, 29, 18, 30, 0, 0, taipei), taipei, time.Date(2026, 12, 30, 0, 0, 0, 0, taipei)},
		{"UTC instant is converted to the zone's slot", time.Date(2026, 12, 29, 23, 30, 0, 0, time.UTC), taipei, time.Date(2026, 12, 30, 12, 0, 0, 0, taipei)},
		{"half-hour offset zone", time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC), kolkata, time.Date(2026, 12, 29, 18, 0, 0, 0, kolkata)},
		{"UTC zone", time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC), time.UTC, time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		got := NextModelSlot(c.now, c.loc)
		if !got.Equal(c.want) {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

type slotResult struct {
	ids    []string
	source string
	stale  bool
	err    error
}

type fakeSlotModels struct {
	mu      sync.Mutex
	results map[string]slotResult
	calls   int
}

func (f *fakeSlotModels) set(key string, r slotResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[key] = r
}

func (f *fakeSlotModels) List(_ context.Context, host, kind string, identity *string, _ bool) (map[string]any, error) {
	f.mu.Lock()
	f.calls++
	r, ok := f.results[CacheKey(host, kind, identity)]
	f.mu.Unlock()
	if !ok {
		r = slotResult{err: errors.New("unset")}
	}
	if r.err != nil {
		return nil, r.err
	}
	models := []any{}
	for _, id := range r.ids {
		models = append(models, map[string]any{"id": id})
	}
	v := map[string]any{"models": models, "source": r.source}
	if r.stale {
		v["stale"] = true
	}
	return v, nil
}

func (f *fakeSlotModels) lastKnownIDs(context.Context, string, string, *string) (IDSet, bool) {
	return nil, false
}

type slotIdents map[string][]NamedIdentity

func (s slotIdents) Identities(_ context.Context, host string) ([]NamedIdentity, error) {
	return s[host], nil
}

type slotPush struct {
	mu      sync.Mutex
	enabled bool
	sent    []map[string]any
}

func (p *slotPush) SettingEnabled(context.Context, string) bool { return p.enabled }

func (p *slotPush) SendPlain(_ context.Context, payload map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, payload)
}

func (p *slotPush) bodies() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, s := range p.sent {
		out = append(out, s["body"].(string))
	}
	return out
}

type slotRig struct {
	t      *testing.T
	models *fakeSlotModels
	push   *slotPush
	clock  *portstest.FakeClock
	dir    string
	slots  *ModelSlots
}

func newSlotRig(t *testing.T, dir string, kinds []string) *slotRig {
	t.Helper()
	models := &fakeSlotModels{results: map[string]slotResult{}}
	push := &slotPush{enabled: true}
	clock := portstest.NewFakeClock(1_000_000)
	ledger := NewLedgerWithTimings(context.Background(), clock, fakeBg{}, 0, time.Minute)
	s := NewModelSlots(ModelSlotDeps{
		Ledger:  ledger,
		Models:  models,
		Hosts:   &fakeHosts{names: []string{"host-a", "host-b"}},
		Idents:  slotIdents{"host-a": {{Name: "ident-a", Kind: "agy"}}, "host-b": {{Name: "ident-b", Kind: "agy"}}},
		Prefs:   &fakePrefs{disabledKinds: map[string]bool{}},
		Files:   localfs.New(),
		DataDir: dir,
		Push:    push,
	})
	s.Kinds = kinds
	return &slotRig{t: t, models: models, push: push, clock: clock, dir: dir, slots: s}
}

func (r *slotRig) run() {
	r.clock.Advance(6 * time.Hour)
	r.slots.RunSlot(context.Background(), time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
}

func (r *slotRig) ok(host string, identity *string, kind string, ids ...string) {
	r.models.set(CacheKey(host, kind, identity), slotResult{ids: ids, source: "agy-cli"})
}

func (r *slotRig) expectNotices(want ...string) {
	r.t.Helper()
	got := r.push.bodies()
	if len(got) != len(want) {
		r.t.Fatalf("notices %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			r.t.Fatalf("notice %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func strp(s string) *string { return &s }

func TestTheFirstSlotIsABaselineAndAnnouncesNothing(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.ok("host-a", nil, "agy", "a", "b")
	r.ok("host-b", nil, "agy", "a")
	r.run()
	r.expectNotices()
}

func TestANewIdIsAnnouncedOnceWithItsSites(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.ok("host-a", nil, "agy", "a", "b")
	r.run()
	r.ok("host-a", nil, "agy", "a", "b", "c")
	r.ok("host-b", strp("ident-b"), "agy", "a", "b", "c")
	r.run()
	r.expectNotices("agy 有新模型：c（host-a 預設、host-b ident-b）")
}

func TestTheSameIdOnTwoHostsIsOneNotice(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.ok("host-a", nil, "agy", "a")
	r.run()
	r.ok("host-a", nil, "agy", "a", "d")
	r.ok("host-b", nil, "agy", "a", "d")
	r.run()
	r.expectNotices("agy 有新模型：d（host-a 預設、host-b 預設）")
}

func TestRemovedAndFlappingIdsAreNotAnnouncedAgain(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.ok("host-a", nil, "agy", "a")
	r.run()
	r.ok("host-a", nil, "agy", "a", "c")
	r.run()
	r.ok("host-a", nil, "agy")
	r.run()
	r.ok("host-a", nil, "agy", "a", "c")
	r.run()
	r.expectNotices("agy 有新模型：c（host-a 預設）")
}

func TestTheAnnouncedMemorySurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	r := newSlotRig(t, dir, []string{"agy"})
	r.ok("host-a", nil, "agy", "a")
	r.run()
	r.ok("host-a", nil, "agy", "a", "c")
	r.run()
	r.expectNotices("agy 有新模型：c（host-a 預設）")

	again := newSlotRig(t, dir, []string{"agy"})
	again.models.results = r.models.results
	again.ok("host-a", nil, "agy", "a", "c", "f")
	again.run()
	again.expectNotices("agy 有新模型：f（host-a 預設）")
}

func TestAFailedOrDegradedFetchKeepsTheListAndAnnouncesNothing(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.ok("host-a", nil, "agy", "a")
	r.run()
	calls := func() int { r.models.mu.Lock(); defer r.models.mu.Unlock(); return r.models.calls }
	before := calls()
	r.models.set(CacheKey("host-a", "agy", nil), slotResult{err: errors.New("exit 1")})
	r.run()
	r.models.set(CacheKey("host-a", "agy", nil), slotResult{ids: []string{"z"}, source: "agy-cli", stale: true})
	r.run()
	r.models.set(CacheKey("host-a", "agy", nil), slotResult{ids: []string{"y"}, source: "static"})
	r.run()
	if calls()-before < 3 {
		t.Fatalf("the failing target was not retried in each slot: %d calls", calls()-before)
	}
	r.expectNotices()
	if known := loadAnnounced(context.Background(), localfs.New(), r.dir)["agy"]; len(known) != 1 || !hasID(known, "a") {
		t.Fatalf("known ids changed on failure: %v", known)
	}
}

func TestCodexAndClaudeKeepTheirOwnNoticeAndAreNotRecorded(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"codex", "agy"})
	r.ok("host-a", nil, "codex", "x")
	r.run()
	r.ok("host-a", nil, "codex", "x", "y")
	r.run()
	r.expectNotices()
	if _, ok := loadAnnounced(context.Background(), localfs.New(), r.dir)["codex"]; ok {
		t.Fatal("codex must not be recorded by the slot runner")
	}
}

func TestANewIdIsRememberedEvenWhenTheSwitchIsOff(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.push.enabled = false
	r.ok("host-a", nil, "agy", "a")
	r.run()
	r.ok("host-a", nil, "agy", "a", "b")
	r.run()
	r.expectNotices()
	r.push.enabled = true
	r.ok("host-a", nil, "agy", "a", "b", "c")
	r.run()
	r.expectNotices("agy 有新模型：c（host-a 預設）")
}

func TestDisabledKindsAndUnknownIdentitiesAreNotFetched(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.slots.Prefs = &fakePrefs{disabledKinds: map[string]bool{"host-a/agy": true}}
	r.ok("host-a", nil, "agy", "a")
	r.ok("host-b", nil, "agy", "a")
	r.run()
	r.ok("host-b", nil, "agy", "a", "n")
	r.run()
	r.expectNotices("agy 有新模型：n（host-b 預設）")
}

func hasID(s IDSet, id string) bool {
	_, ok := s[id]
	return ok
}
