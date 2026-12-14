package quota

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const restartMuseUsage = `{"allowance":{"asOfMs":1797005202232,"tier":"Fake Tier","weekly":{"resetsAtMs":1797206400000,"usedPercent":1},"window":{"resetsAtMs":1797022653000,"usedPercent":7}},"schemaVersion":1}`

type restartHosts struct{ stale int }

func (h *restartHosts) IsCurrent(*qm.Fence) bool {
	if h.stale > 0 {
		h.stale--
		return false
	}
	return true
}

type restartCache struct{}

func (restartCache) LoadAll(context.Context) ([]qm.CacheRow, error)     { return nil, nil }
func (restartCache) Save(context.Context, string, string, string) error { return nil }
func (restartCache) Delete(context.Context, string) error               { return nil }

type restartRules struct{}

func (restartRules) SetClaudeQuotaRules([]string, map[string]string) bool { return false }
func (restartRules) SweepNoFiveHour() []string                            { return nil }

type restartSleep struct{ calls []time.Duration }

func recordSupersededSleep(t *testing.T) *restartSleep {
	s := &restartSleep{}
	prev := supersededSleep
	supersededSleep = s.sleep
	t.Cleanup(func() { supersededSleep = prev })
	return s
}

func (s *restartSleep) sleep(_ context.Context, d time.Duration) error {
	s.calls = append(s.calls, d)
	return nil
}

func (s *restartSleep) retries() int {
	n := 0
	for _, d := range s.calls {
		if d == SupersededRetryAfter {
			n++
		}
	}
	return n
}

type staleThenOK struct {
	stale int
	err   error
	set   map[string]qm.Quota
}

func (s *staleThenOK) SetFenced(host, base string, q qm.Quota, _ *qm.Fence) error {
	if s.stale > 0 {
		s.stale--
		return qm.StaleFenceError{Host: host}
	}
	if s.err != nil {
		return s.err
	}
	s.set[qm.QuotaKey(host, base)] = q
	return nil
}

func (s *staleThenOK) SetErrorReason(host, base, reason string, _ *qm.Fence) bool {
	q, _ := s.set[qm.QuotaKey(host, base)]
	r := reason
	q.ErrorReason = &r
	s.set[qm.QuotaKey(host, base)] = q
	return true
}

func (s *staleThenOK) Get(key string) (qm.Quota, bool) {
	q, ok := s.set[key]
	return q, ok
}

func (s *staleThenOK) KeysWithSource(string) map[string]struct{} { return nil }

type fakeAgyProbes struct {
	err   error
	calls int
}

func (p *fakeAgyProbes) IdentityProbe(context.Context, string, ports.HostFence, string, string, qm.IdentityCfg) ([]KeyedQuota, error) {
	p.calls++
	return nil, p.err
}

func TestClaudeRestartRaceIsRetriedNotParked(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\n" + remoteUsage + "\n" + qm.ClaudeUsageDone + "0\n"
	store := qm.NewStore(t.TempDir(), nil, &restartHosts{stale: 1}, restartCache{}, nil)
	sleep := recordSupersededSleep(t)
	f.d.Store = store
	f.d.Rules = restartRules{}
	f.d.QuotaCfg = func(context.Context) config.QuotaCfg { return config.QuotaCfg{} }
	f.d.PollOnce(context.Background(), []string{"m4p"})
	if _, ok := store.Get("m4p/claude:cc1"); !ok {
		t.Fatal("the retry after a host reconnect should publish the reading")
	}
	if len(sleep.calls) != 1 || f.d.State.CoolingDown("m4p/claude:cc1", false, false) {
		t.Fatal("a reconnect must not park the account", sleep.calls)
	}
}

func TestClaudeRealProbeFailureStillParks(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\n" + remoteUsage + "\n" + qm.ClaudeUsageDone + "0\n"
	f.d.Store = &staleThenOK{stale: 0, err: errors.New("disk full"), set: map[string]qm.Quota{}}
	f.d.Rules = restartRules{}
	f.d.QuotaCfg = func(context.Context) config.QuotaCfg { return config.QuotaCfg{} }
	sleep := recordSupersededSleep(t)
	f.d.PollOnce(context.Background(), []string{"m4p"})
	if !f.d.State.CoolingDown("m4p/claude:cc1", false, false) || len(sleep.calls) != 0 {
		t.Fatal("a real failure parks and is not retried", sleep.calls)
	}
}

func TestMuseRestartRaceIsRetriedNotParked(t *testing.T) {
	clock := portstest.NewFakeClock(0)
	exe := "/fixture/muse"
	fence := ports.HostFence{HostID: "local", Generation: 3}
	store := &staleThenOK{stale: 1, set: map[string]qm.Quota{}}
	sleep := recordSupersededSleep(t)
	d := MuseDeps{
		Disabled:  func(context.Context, string, string) bool { return false },
		Fence:     func(context.Context, string) (*ports.HostFence, error) { return &fence, nil },
		IsCurrent: func(_ context.Context, got ports.HostFence) bool { return got == fence },
		Tools:     toolsMap{"local": {Tools: map[string]tools.ToolInfo{"muse": {Path: &exe, Installed: true}}}},
		Detect:    func(context.Context, string) error { return nil },
		CLI:       func(context.Context, string, *string, string) (string, error) { return restartMuseUsage, nil },
		Identities: func(context.Context, string) []tools.Identity {
			return nil
		},
		IdentityHome: func(context.Context, string, *string, string, string) (*string, error) { return nil, nil },
		Base:         func(_, kind string, id *string) string { return qm.QuotaBase(kind, id) },
		Store:        store,
		Backoff:      NewBackoff(clock.Now),
	}
	got, err := d.RefreshMuseIfDue(context.Background(), "local")
	if err != nil || got == nil || !*got {
		t.Fatal("the retry should finish the muse probe", got, err)
	}
	if d.Backoff.CoolingDown("local") || len(sleep.calls) != 1 {
		t.Fatal("a reconnect must not park muse", sleep.calls)
	}
}

func TestMuseRealProbeFailureStillParks(t *testing.T) {
	clock := portstest.NewFakeClock(0)
	exe := "/fixture/muse"
	fence := ports.HostFence{HostID: "local", Generation: 3}
	sleep := recordSupersededSleep(t)
	d := MuseDeps{
		Disabled:  func(context.Context, string, string) bool { return false },
		Fence:     func(context.Context, string) (*ports.HostFence, error) { return &fence, nil },
		IsCurrent: func(_ context.Context, got ports.HostFence) bool { return got == fence },
		Tools:     toolsMap{"local": {Tools: map[string]tools.ToolInfo{"muse": {Path: &exe, Installed: true}}}},
		Detect:    func(context.Context, string) error { return nil },
		CLI:       func(context.Context, string, *string, string) (string, error) { return restartMuseUsage, nil },
		Identities: func(context.Context, string) []tools.Identity {
			return nil
		},
		IdentityHome: func(context.Context, string, *string, string, string) (*string, error) { return nil, nil },
		Base:         func(_, kind string, id *string) string { return qm.QuotaBase(kind, id) },
		Store:        &staleThenOK{err: errors.New("disk full"), set: map[string]qm.Quota{}},
		Backoff:      NewBackoff(clock.Now),
	}
	if _, err := d.RefreshMuseIfDue(context.Background(), "local"); err == nil || !d.Backoff.CoolingDown("local") || len(sleep.calls) != 0 {
		t.Fatal("a real failure parks muse and is not retried", err, sleep.calls)
	}
}

type grokFlakyStore struct {
	stale int
	got   []qm.Quota
}

func (s *grokFlakyStore) SetFenced(host, base string, q qm.Quota, _ *qm.Fence) error {
	if s.stale > 0 {
		s.stale--
		return qm.StaleFenceError{Host: host}
	}
	s.got = append(s.got, q)
	return nil
}

func TestGrokRestartRaceIsRetriedNotParked(t *testing.T) {
	d, _, _, _ := grokFixture(t)
	store := &grokFlakyStore{stale: 1}
	var sleep restartSleep
	d.Store = store
	d.Sleep = sleep.sleep
	got, err := d.RefreshGrokIfDue(context.Background(), "m4p")
	if err != nil || got == nil || !*got || len(store.got) != 1 {
		t.Fatal("the retry should publish the grok reading", got, err, store.got)
	}
	if d.Backoff.CoolingDown("m4p/grok") || sleep.retries() != 1 {
		t.Fatal("a reconnect must not park grok", sleep.calls)
	}
}

func TestAgyIdentitySupersededDoesNotCoolDown(t *testing.T) {
	fence := ports.HostFence{HostID: "m4p", Generation: 5}
	exe := "/usr/bin/agy"
	cfgVar, _ := qm.ConfigDirVar("agy")
	ag1 := []tools.Identity{{Name: "ag1", Kind: "agy", Env: map[string]string{cfgVar: "/home/remote/.agy-ag1"}}}
	probes := &fakeAgyProbes{err: ProbeFail{Reason: "superseded", Message: "changed"}}
	d := AgyDeps{
		Fence:              func(context.Context, string) (*ports.HostFence, error) { return &fence, nil },
		IsCurrent:          func(context.Context, ports.HostFence) bool { return true },
		Tools:              toolsMap{"m4p": {Tools: map[string]tools.ToolInfo{"agy": {Installed: true, Path: &exe}}}},
		Home:               func(context.Context, ports.HostFence) (string, error) { return "/home/remote", nil },
		Probes:             probes,
		Identities:         func(context.Context, string) []tools.Identity { return ag1 },
		KindDisabled:       func(context.Context, string) bool { return false },
		DisabledIdentities: func(context.Context, string) []string { return nil },
		Backoff:            NewFencedCooldowns(time.Now),
		AuthDenied:         NewFencedCooldowns(time.Now),
		Locks:              NewHostProbeLocks(),
	}
	d.RefreshIdentities(context.Background(), "m4p")
	if probes.calls != 1 || len(d.Backoff.m) != 0 {
		t.Fatal("a superseded identity probe must not start a cooldown", probes.calls, d.Backoff.m)
	}
	probes.err = ProbeFail{Reason: "timeout", Message: "slow"}
	d.RefreshIdentities(context.Background(), "m4p")
	if len(d.Backoff.m) != 1 {
		t.Fatal("a real identity failure still cools down", d.Backoff.m)
	}
}

func TestCodexRestartRaceIsRetriedSoon(t *testing.T) {
	f := newCodexFixture(t)
	f.d.Identities = func(context.Context, string) []tools.Identity { return nil }
	f.d.Store = qm.NewStore(t.TempDir(), nil, &restartHosts{stale: 1}, restartCache{}, nil)
	sleep := recordSupersededSleep(t)
	f.d.PollOnce(context.Background(), []string{"m4p"}, true)
	if _, ok := f.d.Store.Get("m4p/codex"); !ok || len(f.rpcs) != 2 || sleep.retries() != 1 {
		t.Fatal("a reconnect mid-probe is retried at once instead of waiting a whole poll", f.rpcs, sleep.calls)
	}
}

func TestCodexHostChangeBeforeTheProbeIsRetriedSoon(t *testing.T) {
	f := newCodexFixture(t)
	f.d.Identities = func(context.Context, string) []tools.Identity { return nil }
	stale := 1
	f.d.IsCurrent = func(context.Context, ports.HostFence) bool {
		if stale > 0 {
			stale--
			return false
		}
		return true
	}
	sleep := recordSupersededSleep(t)
	f.d.PollOnce(context.Background(), []string{"m4p"}, true)
	if _, ok := f.store.Get("m4p/codex"); !ok || len(f.rpcs) != 1 || sleep.retries() != 1 {
		t.Fatal("a host change before the probe is retried", f.rpcs, sleep.calls)
	}
}

func TestCodexRetriesAreCappedWhenTheHostKeepsReconnecting(t *testing.T) {
	f := newCodexFixture(t)
	f.d.Identities = func(context.Context, string) []tools.Identity { return nil }
	f.d.IsCurrent = func(context.Context, ports.HostFence) bool { return false }
	sleep := recordSupersededSleep(t)
	f.d.PollOnce(context.Background(), []string{"m4p"}, true)
	if len(f.rpcs) != 0 || sleep.retries() != SupersededRetryLimit {
		t.Fatal("retries stop at the limit", f.rpcs, sleep.calls)
	}
}

func TestCodexRealFailureIsNotRetried(t *testing.T) {
	f := newCodexFixture(t)
	f.d.Identities = func(context.Context, string) []tools.Identity { return nil }
	f.rpcErr = errors.New("boom")
	sleep := recordSupersededSleep(t)
	f.d.PollOnce(context.Background(), []string{"m4p"}, true)
	if len(f.rpcs) != 1 || len(sleep.calls) != 0 {
		t.Fatal("a real failure waits for the next poll", f.rpcs, sleep.calls)
	}
}
