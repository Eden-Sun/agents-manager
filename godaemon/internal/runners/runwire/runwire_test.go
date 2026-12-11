package runwire

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t'),('pr','/pr','pr','r1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','alfa','claude','h1','t'),('r','pr','remote','claude','h3','t');
`

func shadow(t *testing.T) (*db.CoreStore, *sql.DB) {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return store, raw
}

type ids struct{ detected bool }

func (i ids) IdentityForHost(_, name string) (qm.IdentityCfg, bool) {
	if name == "cc1" {
		return qm.IdentityCfg{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/x"}}, true
	}
	return qm.IdentityCfg{}, false
}

func (i ids) HostToolsDetected(string) bool { return i.detected }

type pushLog struct {
	mu      sync.Mutex
	pushed  []string
	cleared []string
}

func (p *pushLog) SpawnQuotaPush(_ context.Context, host, base string, bucket, _ *string, key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := ""
	if bucket != nil {
		b = *bucket
	}
	p.pushed = append(p.pushed, host+"|"+base+"|"+b+"|"+key)
}

func (p *pushLog) ClearQuota(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleared = append(p.cleared, key)
}

func quotaAccess(t *testing.T, noFiveHour func(string) bool) (*QuotaAccess, *pushLog, *sql.DB) {
	t.Helper()
	_, raw := shadow(t)
	auth := hostauth.New("/home/u", hostauth.Hooks{})
	push := &pushLog{}
	cache := qm.SQLCache{DB: raw}
	qs := qm.NewStore("/data", ids{detected: true}, QuotaHosts{Fences: auth}, cache, nil)
	return &QuotaAccess{Mode: ports.ModeReplay, Store: qs, Ids: ids{detected: true}, Push: push, Cleared: push, NoFiveHour: noFiveHour}, push, raw
}

func never(string) bool { return false }

func future() *string {
	s := time.Now().UTC().Add(2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	return &s
}

func TestQuotaAccessResolvesKeysLikeRust(t *testing.T) {
	a, _, _ := quotaAccess(t, never)
	key, err := a.ResolveKey(ctx, hosts.LocalHost, "claude", nil)
	if err != nil || key != "claude" {
		t.Fatalf("local default key = %q, %v", key, err)
	}
	cc1 := "cc1"
	key, err = a.ResolveKey(ctx, "r1", "claude", &cc1)
	if err != nil || key != "r1/claude:cc1" {
		t.Fatalf("remote identity key = %q, %v", key, err)
	}
	a.Ids = ids{detected: false}
	ghost := "ghost"
	_, err = a.ResolveKey(ctx, "r1", "claude", &ghost)
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("undetected identity table must be unavailable, got %v", err)
	}
}

func TestQuotaAccessStoresSnapshotsInTheShadowCacheAndPushesTheLimitHit(t *testing.T) {
	a, push, raw := quotaAccess(t, never)
	bucket := "five_hour"
	snap := ports.QuotaSnapshot{
		FiveHour:  &ports.Window{UsedPct: 23},
		LimitHit:  &ports.LimitHit{Message: "Usage limit reached", Until: future(), At: qm.NowString(), Bucket: &bucket},
		UpdatedAt: qm.NowString(),
		Source:    "quota-port-test",
	}
	if err := a.StoreSnapshot(ctx, "r1/claude:cc1", snap); err != nil {
		t.Fatal(err)
	}
	got, err := a.Snapshot(ctx, "r1/claude:cc1")
	if err != nil || got == nil || got.FiveHour == nil || got.FiveHour.UsedPct != 23 || got.Host != "r1" || got.LimitHit == nil {
		t.Fatalf("snapshot = %+v, %v", got, err)
	}
	var n int
	if err := raw.QueryRow("SELECT COUNT(*) FROM quota_cache WHERE key = 'r1/claude:cc1'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("quota_cache rows = %d, %v", n, err)
	}
	if len(push.pushed) != 1 || push.pushed[0] != "r1|claude:cc1|five_hour|r1/claude:cc1" {
		t.Fatalf("pushes = %v", push.pushed)
	}
	if err := a.ClearLimit(ctx, "r1/claude:cc1"); err != nil {
		t.Fatal(err)
	}
	got, _ = a.Snapshot(ctx, "r1/claude:cc1")
	if got == nil || got.LimitHit != nil || len(push.cleared) != 1 || push.cleared[0] != "r1/claude:cc1" {
		t.Fatalf("after clear: %+v cleared=%v", got, push.cleared)
	}
	if missing, err := a.Snapshot(ctx, "codex"); err != nil || missing != nil {
		t.Fatalf("unknown key = %+v, %v", missing, err)
	}
}

func TestQuotaAccessSkipsTheFiveHourPushForIdentitiesWithoutThatWindow(t *testing.T) {
	a, push, _ := quotaAccess(t, func(key string) bool { return key == "claude:cc1" })
	five, seven := "five_hour", "seven_day"
	hit := func(bucket *string) ports.QuotaSnapshot {
		return ports.QuotaSnapshot{LimitHit: &ports.LimitHit{Message: "m", Until: future(), At: qm.NowString(), Bucket: bucket}, UpdatedAt: qm.NowString(), Source: "t"}
	}
	if err := a.StoreSnapshot(ctx, "claude:cc1", hit(&five)); err != nil {
		t.Fatal(err)
	}
	if len(push.pushed) != 0 {
		t.Fatalf("five_hour hit on a no-5h identity must not push: %v", push.pushed)
	}
	if err := a.StoreSnapshot(ctx, "claude:cc1", hit(&seven)); err != nil {
		t.Fatal(err)
	}
	if len(push.pushed) != 1 || push.pushed[0] != "local|claude:cc1|seven_day|claude:cc1" {
		t.Fatalf("pushes = %v", push.pushed)
	}
}

func TestQuotaAccessRejectsMalformedKeysAndRestoresHits(t *testing.T) {
	a, _, _ := quotaAccess(t, never)
	for _, key := range []string{"", "/claude", "r1/"} {
		err := a.StoreSnapshot(ctx, key, ports.QuotaSnapshot{})
		var pe *ports.PortError
		if !errors.As(err, &pe) || pe.Kind != ports.PortInvalidInput {
			t.Fatalf("key %q: %v", key, err)
		}
	}
	bucket := "five_hour"
	hit := ports.LimitHit{Message: "Usage limit reached", Until: future(), At: qm.NowString(), Bucket: &bucket}
	if err := a.RecordLimitHit(ctx, "claude:cc1", hit); err != nil {
		t.Fatal(err)
	}
	got, _ := a.Snapshot(ctx, "claude:cc1")
	if got == nil || got.LimitHit == nil || got.LimitHit.Message != hit.Message || *got.LimitHit.Until != *hit.Until {
		t.Fatalf("restored hit = %+v", got)
	}
	if a.PortMode() != ports.ModeReplay {
		t.Fatal("mode must come from the wiring")
	}
}

func TestQuotaHostsFollowsTheHostGeneration(t *testing.T) {
	auth := hostauth.New("/home/u", hostauth.Hooks{})
	auth.Apply([]hosts.HostCfg{{Name: "r1", SSH: "u@r1", HerdrSession: "s"}})
	h := QuotaHosts{Fences: auth}
	f, _ := auth.CurrentFence(ctx, "r1")
	fence := &qm.Fence{Host: "r1", Generation: f.Generation}
	if !h.IsCurrent(fence) || !h.IsCurrent(nil) {
		t.Fatal("fresh fence must be current")
	}
	auth.Reconnect("r1")
	if h.IsCurrent(fence) {
		t.Fatal("a reconnect must retire the old generation")
	}
	if h.IsCurrent(&qm.Fence{Host: "gone", Generation: 1}) {
		t.Fatal("unknown host is never current")
	}
}

type sessions map[string]string

func (s sessions) SessionForHost(_ context.Context, host ports.HostID) (ports.SessionID, bool) {
	v, ok := s[host]
	return v, ok
}

func (s sessions) IsConnected(_ context.Context, fence ports.HostFence, _ ports.SessionID) (bool, error) {
	return fence.HostID != "down", nil
}

func (s sessions) SessionForBot(_ context.Context, _ ports.BotID, host ports.HostID) (*ports.SessionID, error) {
	v, ok := s[host]
	if !ok {
		return nil, nil
	}
	return &v, nil
}

func testHosts(isolated bool) (Hosts, *hostauth.Manager) {
	auth := hostauth.New("/home/u", hostauth.Hooks{})
	auth.Apply([]hosts.HostCfg{{Name: "r1", SSH: "u@r1", HerdrSession: "s"}, {Name: "down", SSH: "u@down", HerdrSession: "s"}, {Name: "nosess", SSH: "u@n"}})
	return Hosts{Auth: auth, Sessions: sessions{"local": "main", "r1": "s", "down": "s"}, Instance: func() (string, bool) { return "iso", isolated }}, auth
}

func TestReconcileHostAdaptersReadTheAuthorityAndSessions(t *testing.T) {
	h, auth := testHosts(false)
	state := HostState{h}
	if !state.HasSession(ctx, "r1") || state.HasSession(ctx, "nosess") || !state.Connected(ctx, "r1") || state.Connected(ctx, "down") || state.Connected(ctx, "nosess") {
		t.Fatal("session/connected projection is wrong")
	}
	fence, ok := state.Fence(ctx, "r1")
	if !ok || !state.IsCurrent(ctx, fence) {
		t.Fatal("fence must be current")
	}
	if _, ok := state.Fence(ctx, "ghost"); ok {
		t.Fatal("unknown host has no fence")
	}
	auth.Reconnect("r1")
	if state.IsCurrent(ctx, fence) {
		t.Fatal("reconnect retires the fence")
	}

	pass := PassHosts{h}
	if s, ok := pass.SessionForHost(ctx, "r1"); !ok || s != "s" {
		t.Fatalf("pass session = %q %v", s, ok)
	}
	if _, ok := pass.Fence(ctx, "r1", "s"); !ok || pass.Isolated() {
		t.Fatal("pass fence/isolated")
	}
	iso, _ := testHosts(true)
	if !(PassHosts{iso}).Isolated() {
		t.Fatal("an instance slug means isolated")
	}

	panes := PaneHosts{h}
	if _, s, err := panes.ClientFor(ctx, "r1"); err != nil || s != "s" {
		t.Fatalf("client for r1: %q %v", s, err)
	}
	for host, want := range map[string]ports.LcErrorKind{"ghost": ports.LcNotFound, "nosess": ports.LcUpstream, "down": ports.LcUpstream} {
		_, _, err := panes.ClientFor(ctx, host)
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Kind != want {
			t.Fatalf("%s: %v", host, err)
		}
	}
	if panes.SessionForHost(ctx, "nosess") != "" || panes.SessionForHost(ctx, "local") != "main" {
		t.Fatal("pane session projection")
	}
	if got := (HostNames{Auth: auth}).Names(ctx); len(got) != 4 {
		t.Fatalf("names = %v", got)
	}
}

func TestSpawnFenceCallbackDoesNotReenterTheGateWhileAWriterQueues(t *testing.T) {
	h, auth := testHosts(false)
	herdr := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	agentCwd := "/w"
	herdr.SetPane(ports.HerdrPaneInfo{ID: "p1", Cwd: agentCwd})
	sp := SpawnHosts{Auth: auth, Sessions: sessions{"r1": "s"}, Herdr: herdr}
	fence := sp.Fence(ctx, "r1")
	if fence == nil {
		t.Fatal("r1 must have a fence")
	}
	if sp.Fence(ctx, "ghost") != nil {
		t.Fatal("an unknown host must return a nil interface")
	}
	_ = h
	done := make(chan error, 1)
	writer := make(chan struct{})
	go func() {
		err, ran := fence.RunCurrent(ctx, func(ctx context.Context) error {
			go func() {
				auth.Reconnect("r1")
				close(writer)
			}()
			time.Sleep(50 * time.Millisecond)
			if !fence.IsCurrentNow() {
				return errors.New("fence must still be current inside the callback")
			}
			if s := fence.SessionForBot(ctx, "r"); s == nil || *s != "s" {
				return errors.New("session lookup failed inside the callback")
			}
			client := fence.Herdr(ctx, "s")
			if client == nil {
				return errors.New("no herdr client inside the callback")
			}
			pane, err := client.PaneGet(ctx, "p1")
			if err != nil || pane == nil || pane.Cwd == nil || *pane.Cwd != "/w" {
				return errors.New("pane read failed inside the callback")
			}
			_, err = client.AgentList(ctx)
			return err
		})
		if err == nil && !ran {
			err = errors.New("callback did not run")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunCurrent deadlocked with a queued writer")
	}
	select {
	case <-writer:
	case <-time.After(5 * time.Second):
		t.Fatal("the queued writer never got the gate")
	}
	if fence.IsCurrentNow() || fence.SessionForBot(ctx, "r") != nil || fence.Herdr(ctx, "s") != nil {
		t.Fatal("after the reconnect the old fence must refuse everything")
	}
	if err, ran := fence.RunCurrent(ctx, func(context.Context) error { return nil }); ran || err != nil {
		t.Fatalf("stale fence ran=%v err=%v", ran, err)
	}
	if fence.AuthorityKey() == sp.Fence(ctx, "r1").AuthorityKey() {
		t.Fatal("a new generation needs a new authority key")
	}
}

func TestSpawnHostsListsAgentsWithTheirNativeSession(t *testing.T) {
	_, auth := testHosts(false)
	herdr := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	term, blank, other := "t-1", "  ", "name"
	herdr.SetAgent(ports.HerdrAgentInfo{Name: "a", PaneID: "p1", TerminalID: &term, AgentSession: &ports.HerdrAgentSession{Value: " sid-1 "}})
	herdr.SetAgent(ports.HerdrAgentInfo{Name: "b", PaneID: "p2", TerminalID: &blank, AgentSession: &ports.HerdrAgentSession{Kind: &other, Value: "x"}})
	sp := SpawnHosts{Auth: auth, Sessions: sessions{"r1": "s"}, Herdr: herdr}
	agents, current, err := sp.AgentList(ctx, "r1", "s")
	if err != nil || !current || len(agents) != 2 {
		t.Fatalf("agents=%v current=%v err=%v", agents, current, err)
	}
	by := map[string]int{}
	for i, a := range agents {
		by[a.PaneID] = i
	}
	a, b := agents[by["p1"]], agents[by["p2"]]
	if a.TerminalID == nil || *a.TerminalID != "t-1" || a.NativeSessionID == nil || *a.NativeSessionID != "sid-1" {
		t.Fatalf("p1 = %+v", a)
	}
	if b.TerminalID != nil || b.NativeSessionID != nil {
		t.Fatalf("p2 = %+v", b)
	}
	if _, current, err := sp.AgentList(ctx, "ghost", "s"); err != nil || current {
		t.Fatalf("ghost host: current=%v err=%v", current, err)
	}
}

func TestIntentStoreAndHoldsReachTheRealIntentsTables(t *testing.T) {
	core, raw := shadow(t)
	store := &intents.Store{Core: core, Inbox: intents.SupervisorInbox{}}
	holds := intents.NewHolds()
	a := IntentStore{Store: store}
	id, err := store.PrepareRestart(ctx, "a", "local", map[string]any{"why": "t"}, 600, "boot-1")
	if err != nil {
		t.Fatal(err)
	}
	open, err := a.Open(ctx)
	if err != nil || len(open) != 1 || open[0].ID != id || open[0].SubjectID != "a" || open[0].Kind == "" {
		t.Fatalf("open = %+v, %v", open, err)
	}
	got, err := a.Get(ctx, id)
	if err != nil || got == nil || got.Host != "local" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if missing, err := a.Get(ctx, "nope"); err != nil || missing != nil {
		t.Fatalf("missing = %+v, %v", missing, err)
	}
	if err := holds.AdoptOpenIntents(ctx, store); err != nil {
		t.Fatal(err)
	}
	if !holds.InProgress("a") {
		t.Fatal("an open restart intent must hold its bot")
	}
	hold := RestartHold{Holds: holds}
	hold.RetainOpen([]string{id})
	if !holds.InProgress("a") {
		t.Fatal("RetainOpen must keep the listed intent")
	}
	hold.RetainOpen(nil)
	if holds.InProgress("a") {
		t.Fatal("RetainOpen must release intents that are no longer open")
	}
	if err := a.Complete(ctx, id); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := raw.QueryRow("SELECT status FROM intents WHERE id = ?", id).Scan(&status); err != nil || status != "done" {
		t.Fatalf("status = %q, %v", status, err)
	}
	if err := a.SweepFinished(ctx); err != nil {
		t.Fatal(err)
	}
	hold.ReleaseIntent("unknown")
}

func TestSpawnHintsMergeHintsWithSessionClaims(t *testing.T) {
	core, _ := shadow(t)
	clock := portstest.NewFakeClock(1_790_000_000_000)
	store := spawnhints.Store{DB: core, Clock: clock, Sessions: sessions{"local": "main"}}
	if err := store.Record(ctx, "a", "p-hint"); err != nil {
		t.Fatal(err)
	}
	if err := store.Claim(ctx, "a", "p-claim"); err != nil {
		t.Fatal(err)
	}
	a := SpawnHints{Store: store}
	got, err := a.ForHost(ctx, "local", "main")
	if err != nil || got["p-hint"] != "a" || got["p-claim"] != "a" || len(got) != 2 {
		t.Fatalf("owners = %v, %v", got, err)
	}
	other, err := a.ForHost(ctx, "local", "other-session")
	if err != nil || len(other) != 1 || other["p-hint"] != "a" {
		t.Fatalf("other session = %v, %v", other, err)
	}
	a.Consume(ctx, "local", "p-hint")
	a.PruneStale(ctx)
	a.PruneDeadClaims(ctx, "local", "main", []string{"p-claim"})
	got, _ = a.ForHost(ctx, "local", "main")
	if len(got) != 1 || got["p-claim"] != "a" {
		t.Fatalf("after consume = %v", got)
	}
}

func TestQuotaAccessWithoutItsDependenciesReportsUnavailableInsteadOfPanicking(t *testing.T) {
	unavailable := func(what string, err error) {
		t.Helper()
		var pe *ports.PortError
		if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
			t.Fatalf("%s: want PortUnavailable, got %v", what, err)
		}
	}
	bucket := "five_hour"
	hit := ports.LimitHit{Message: "m", Until: future(), At: qm.NowString(), Bucket: &bucket}
	for name, a := range map[string]*QuotaAccess{"nil adapter": nil, "no store": {Mode: ports.ModeReplay}} {
		_, err := a.ResolveKey(ctx, "local", "claude", nil)
		unavailable(name+" ResolveKey", err)
		snap, err := a.Snapshot(ctx, "claude")
		if snap != nil {
			t.Fatalf("%s: an unwired snapshot must not look like a reading: %+v", name, snap)
		}
		unavailable(name+" Snapshot", err)
		unavailable(name+" StoreSnapshot", a.StoreSnapshot(ctx, "claude", ports.QuotaSnapshot{}))
		unavailable(name+" RecordLimitHit", a.RecordLimitHit(ctx, "claude", hit))
		unavailable(name+" ClearLimit", a.ClearLimit(ctx, "claude"))
	}
	full, push, _ := quotaAccess(t, never)
	partial := *full
	partial.Push, partial.NoFiveHour, partial.Cleared = nil, nil, nil
	unavailable("hit without push", partial.StoreSnapshot(ctx, "claude", ports.QuotaSnapshot{LimitHit: &hit, UpdatedAt: qm.NowString()}))
	unavailable("clear without push clearer", partial.ClearLimit(ctx, "claude"))
	if got, _ := full.Snapshot(ctx, "claude"); got != nil {
		t.Fatalf("a refused write must not reach the store: %+v", got)
	}
	if len(push.pushed) != 0 || len(push.cleared) != 0 {
		t.Fatalf("a refused write must not push: %v %v", push.pushed, push.cleared)
	}
}
