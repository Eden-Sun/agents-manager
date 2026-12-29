package runaux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

func TestNextModelSlotKeepsAdvancingAcrossDaylightSavingMidnights(t *testing.T) {
	cases := []struct {
		zone  string
		start time.Time
	}{
		{"America/Santiago", time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)},
		{"America/Havana", time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)},
		{"Asia/Taipei", time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		loc := mustZone(t, c.zone)
		now := c.start
		for i := 0; i < 16; i++ {
			next := NextModelSlot(now, loc)
			if !next.After(now) {
				t.Fatalf("%s: slot %s does not advance past %s", c.zone, next, now)
			}
			if next.Sub(now) > 7*time.Hour {
				t.Fatalf("%s: gap %s from %s to %s", c.zone, next.Sub(now), now, next)
			}
			now = next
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
	mu        sync.Mutex
	results   map[string]slotResult
	prev      map[string]IDSet
	requested map[string]int
	gate      chan struct{}
	ignoreCtx bool
}

func (f *fakeSlotModels) set(key string, r slotResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[key] = r
}

func (f *fakeSlotModels) setGate(g chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate = g
}

func (f *fakeSlotModels) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requested[key]
}

func (f *fakeSlotModels) List(ctx context.Context, host, kind string, identity *string, _ bool) (map[string]any, error) {
	key := CacheKey(host, kind, identity)
	f.mu.Lock()
	f.requested[key]++
	r, ok := f.results[key]
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		if f.ignoreCtx {
			<-gate
		} else {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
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
	if !r.stale && r.source != "static" {
		f.mu.Lock()
		f.prev[key] = idSetOf(r.ids...)
		f.mu.Unlock()
	}
	return v, nil
}

func (f *fakeSlotModels) lastKnownIDs(_ context.Context, host, kind string, identity *string) (IDSet, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids, ok := f.prev[CacheKey(host, kind, identity)]
	return ids, ok
}

type slotIdents map[string][]NamedIdentity

func (s slotIdents) Identities(_ context.Context, host string) ([]NamedIdentity, error) {
	return s[host], nil
}

type slotPrefs struct {
	disabledKinds      map[string]bool
	disabledIdentities map[string]bool
}

func (p *slotPrefs) KindDisabled(_ context.Context, host, kind string) bool {
	return p.disabledKinds[host+"/"+kind]
}

func (p *slotPrefs) IdentityDisabled(_ context.Context, host, kind, identity string) bool {
	return p.disabledIdentities[host+"/"+kind+"/"+identity]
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
	models := &fakeSlotModels{results: map[string]slotResult{}, prev: map[string]IDSet{}, requested: map[string]int{}}
	push := &slotPush{enabled: true}
	clock := portstest.NewFakeClock(1_000_000)
	ledger := NewLedgerWithTimings(context.Background(), clock, fakeBg{}, 0, time.Minute)
	s := NewModelSlots(ModelSlotDeps{
		Ledger: ledger,
		Models: models,
		Hosts:  &fakeHosts{names: []string{"host-a", "host-b"}},
		Idents: slotIdents{
			"host-a": {{Name: "ident-a", Kind: "agy"}},
			"host-b": {{Name: "ident-b", Kind: "agy"}},
		},
		Prefs:   &slotPrefs{disabledKinds: map[string]bool{}, disabledIdentities: map[string]bool{}},
		Files:   localfs.New(),
		DataDir: dir,
		Push:    push,
	})
	s.Kinds = kinds
	s.Budget = 5 * time.Second
	return &slotRig{t: t, models: models, push: push, clock: clock, dir: dir, slots: s}
}

func (r *slotRig) slot() {
	r.clock.Advance(6 * time.Hour)
	r.slots.RunSlot(context.Background(), time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
}

func (r *slotRig) run() {
	r.slot()
	r.settle()
}

func (r *slotRig) settle() {
	r.t.Helper()
	l := r.slots.Ledger
	waitFor(r.t, "the ledger to record its finishes", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, sl := range l.slots {
			if sl.phase != phaseIdle {
				return false
			}
		}
		return true
	})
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

func (r *slotRig) memory() map[string]IDSet {
	r.t.Helper()
	known, err := loadAnnounced(context.Background(), localfs.New(), r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	return known
}

func strp(s string) *string { return &s }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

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
	again.models.prev = r.models.prev
	again.ok("host-a", nil, "agy", "a", "c", "f")
	again.run()
	again.expectNotices("agy 有新模型：f（host-a 預設）")
}

func TestAFailedOrDegradedFetchKeepsTheListAndAnnouncesNothing(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.ok("host-a", nil, "agy", "a")
	r.run()
	key := CacheKey("host-a", "agy", nil)
	r.models.set(key, slotResult{err: errors.New("exit 1")})
	r.run()
	r.models.set(key, slotResult{ids: []string{"z"}, source: "agy-cli", stale: true})
	r.run()
	r.models.set(key, slotResult{ids: []string{"y"}, source: "static"})
	r.run()
	r.expectNotices()
	if known := r.memory()["agy"]; len(known) != 1 || !hasID(known, "a") {
		t.Fatalf("known ids changed on failure: %v", known)
	}
}

func TestStaticAndStaleFetchesLeaveTheLedgerClean(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy", "claude"})
	agy := CacheKey("host-a", "agy", nil)
	claude := CacheKey("host-a", "claude", nil)
	r.models.set(agy, slotResult{ids: []string{"a"}, source: "agy-cli", stale: true})
	r.models.set(claude, slotResult{source: "static"})
	for i := 0; i < 6; i++ {
		r.run()
	}
	for _, k := range []string{agy, claude} {
		if st := r.slots.Ledger.Status(k); st.State != RefreshNone {
			t.Fatalf("%s: ledger state %s after static/stale slots", k, st.State.name())
		}
		if r.models.count(k) != 6 {
			t.Fatalf("%s: fetched %d times, want 6", k, r.models.count(k))
		}
	}
	r.expectNotices()
}

func TestCodexAndClaudeKeepTheirOwnNoticeAndAreNotRecorded(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"codex", "agy"})
	r.ok("host-a", nil, "codex", "x")
	r.run()
	r.ok("host-a", nil, "codex", "x", "y")
	r.run()
	r.expectNotices()
	if _, ok := r.memory()["codex"]; ok {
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

func TestDisabledKindsAndDisabledDefaultAccountsAreNotFetched(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy", "grok"})
	r.slots.Prefs = &slotPrefs{
		disabledKinds:      map[string]bool{"host-a/agy": true},
		disabledIdentities: map[string]bool{"host-b/agy/" + defaultAccount: true, "host-b/grok/" + defaultAccount: true},
	}
	for i := 0; i < 3; i++ {
		r.run()
	}
	if n := r.models.count(CacheKey("host-a", "agy", nil)) + r.models.count(CacheKey("host-a", "agy", strp("ident-a"))); n != 0 {
		t.Fatalf("disabled kind fetched %d times", n)
	}
	if n := r.models.count(CacheKey("host-b", "agy", nil)); n != 0 {
		t.Fatalf("disabled default agy fetched %d times", n)
	}
	if n := r.models.count(CacheKey("host-b", "grok", nil)); n != 0 {
		t.Fatalf("disabled default grok fetched %d times", n)
	}
	if st := r.slots.Ledger.Status(CacheKey("host-b", "grok", nil)); st.State != RefreshNone {
		t.Fatalf("disabled default grok left ledger state %s", st.State.name())
	}
	if n := r.models.count(CacheKey("host-b", "agy", strp("ident-b"))); n != 3 {
		t.Fatalf("enabled named identity fetched %d times, want 3", n)
	}
}

func TestAPartialFirstSlotDoesNotAnnounceOlderModels(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.ok("host-a", nil, "agy", "a", "b")
	r.run()
	r.expectNotices()

	r.ok("host-b", strp("ident-b"), "agy", "a", "b", "old")
	r.run()
	r.expectNotices()

	r.ok("host-b", strp("ident-b"), "agy", "a", "b", "old", "new")
	r.run()
	r.expectNotices("agy 有新模型：new（host-b ident-b）")
}

func TestTheBaselineIncludesEveryAccountsLastGoodCopy(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.models.prev[CacheKey("host-b", "agy", strp("ident-b"))] = idSetOf("old")
	r.ok("host-a", nil, "agy", "a")
	r.run()
	r.expectNotices()
	if known := r.memory()["agy"]; !hasID(known, "old") || !hasID(known, "a") {
		t.Fatalf("baseline missed a last-good copy: %v", known)
	}

	r.ok("host-b", strp("ident-b"), "agy", "old")
	r.run()
	r.expectNotices()
}

func TestAnUnreadableMemoryFileAnnouncesNothingAndIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, modelSlotsAnnouncedFile)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newSlotRig(t, dir, []string{"agy"})
	r.ok("host-a", nil, "agy", "a", "new")
	r.run()
	r.expectNotices()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "{not json" {
		t.Fatalf("unreadable memory was overwritten: %q", data)
	}
}

func TestACancelledSlotSavesAndAnnouncesNothing(t *testing.T) {
	dir := t.TempDir()
	r := newSlotRig(t, dir, []string{"agy"})
	gate := make(chan struct{})
	defer close(gate)
	r.models.setGate(gate)
	r.ok("host-a", nil, "agy", "a")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.slots.RunSlot(ctx, time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	}()
	waitFor(t, "the fetch to start", func() bool { return r.models.count(CacheKey("host-a", "agy", nil)) == 1 })
	cancel()
	<-done
	r.expectNotices()
	if _, err := os.Stat(filepath.Join(dir, modelSlotsAnnouncedFile)); !os.IsNotExist(err) {
		t.Fatalf("cancelled slot wrote the memory file: %v", err)
	}
}

func TestALateFetchAfterTheBudgetIsIgnored(t *testing.T) {
	dir := t.TempDir()
	r := newSlotRig(t, dir, []string{"agy"})
	r.slots.Budget = 30 * time.Millisecond
	gate := make(chan struct{})
	r.models.setGate(gate)
	r.ok("host-a", nil, "agy", "a", "late")
	r.slot()
	close(gate)
	key := CacheKey("host-a", "agy", nil)
	waitFor(t, "the late fetch to finish", func() bool { return r.slots.Ledger.Status(key).State == RefreshNone })
	r.expectNotices()
	if _, err := os.Stat(filepath.Join(dir, modelSlotsAnnouncedFile)); !os.IsNotExist(err) {
		t.Fatalf("budget-expired slot wrote the memory file: %v", err)
	}
}

func TestSlotsQueueTwoTargetsAtATime(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	gate := make(chan struct{})
	r.models.setGate(gate)
	first := CacheKey("host-a", "agy", nil)
	second := CacheKey("host-a", "agy", strp("ident-a"))
	third := CacheKey("host-b", "agy", nil)
	fourth := CacheKey("host-b", "agy", strp("ident-b"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.run()
	}()
	waitFor(t, "two fetches in flight", func() bool { return r.models.count(first) == 1 && r.models.count(second) == 1 })
	time.Sleep(50 * time.Millisecond)
	if r.models.count(third) != 0 || r.models.count(fourth) != 0 {
		t.Fatal("slot queued more than two targets at once")
	}
	close(gate)
	<-done
	r.expectNotices()
}

func hasID(s IDSet, id string) bool {
	_, ok := s[id]
	return ok
}

func TestAHungFetchFreesItsSlotAtTheLedgerTimeout(t *testing.T) {
	r := newSlotRig(t, t.TempDir(), []string{"agy"})
	r.slots.Ledger.fetchTimeout = 50 * time.Millisecond
	gate := make(chan struct{})
	r.models.setGate(gate)
	r.models.mu.Lock()
	r.models.ignoreCtx = true
	r.models.mu.Unlock()
	start := time.Now()
	r.slot()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("hung fetches held the slot for %s", elapsed)
	}
	close(gate)
	for _, k := range []string{
		CacheKey("host-a", "agy", nil),
		CacheKey("host-a", "agy", strp("ident-a")),
		CacheKey("host-b", "agy", nil),
		CacheKey("host-b", "agy", strp("ident-b")),
	} {
		if r.models.count(k) != 1 {
			t.Fatalf("%s fetched %d times, want 1", k, r.models.count(k))
		}
	}
	r.settle()
	r.expectNotices()
}
