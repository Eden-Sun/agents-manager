package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

func shadowRaw(t *testing.T, c *core) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(c.shadowRoot, c.shadowWork, db.FileName)+"?mode=rw&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return raw
}

func TestRunnersWiringHasNoHolesAndSharesTheCoreSingletons(t *testing.T) {
	c := shadowCore(t, nil)
	if problems := nilFields(reflect.ValueOf(c.run), "run", true); len(problems) != 0 {
		t.Fatalf("runners wiring has holes: %v", problems)
	}
	if c.run.intents.Core != c.store || c.run.intentStore.Store != c.run.intents {
		t.Fatal("the intent adapters must sit on the one shadow store")
	}
	if c.run.restartHold.Holds != c.holds {
		t.Fatal("reconcile must release the same restart holds the restart path takes (task 115)")
	}
	if c.run.quotaCache.DB != c.conn || c.run.kindPrefs.Store != c.store {
		t.Fatal("quota cache and prefs must use the shadow pool")
	}
	if c.run.intents.Inbox == nil {
		t.Fatal("the intents failure inbox must be wired (task 115)")
	}
}

func TestRunnersIntentAdaptersWriteOnlyTheShadowDB(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	raw := shadowRaw(t, c)
	if _, err := raw.Exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','alfa','claude','h1','t')"); err != nil {
		t.Fatal(err)
	}
	id, err := c.run.intents.PrepareRestart(ctx, "a", "local", map[string]any{"why": "wiring"}, 600, c.state.BootID())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.holds.AdoptOpenIntents(ctx, c.run.intents); err != nil {
		t.Fatal(err)
	}
	open, err := c.run.intentStore.Open(ctx)
	if err != nil || len(open) != 1 || open[0].ID != id {
		t.Fatalf("open intents = %+v, %v", open, err)
	}
	if !c.holds.InProgress("a") {
		t.Fatal("the open restart intent must hold its bot")
	}
	if err := c.run.intentStore.Complete(ctx, id); err != nil {
		t.Fatal(err)
	}
	c.run.restartHold.RetainOpen(nil)
	if c.holds.InProgress("a") {
		t.Fatal("a finished intent must release the hold")
	}
	var status string
	if err := raw.QueryRow("SELECT status FROM intents WHERE id = ?", id).Scan(&status); err != nil || status != "done" {
		t.Fatalf("shadow row status = %q, %v", status, err)
	}
	live, err := sql.Open("sqlite", "file:"+db.Path(c.opts.dataDir)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	var n int
	if err := live.QueryRow("SELECT COUNT(*) FROM intents").Scan(&n); err != nil || n != 0 {
		t.Fatalf("the live DB must stay untouched: %d rows, %v", n, err)
	}
	if _, err := raw.Exec("INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES ('local','agy',1,'t')"); err != nil {
		t.Fatal(err)
	}
	if !c.run.kindPrefs.KindDisabled(ctx, "local", "agy") || c.run.kindPrefs.KindDisabled(ctx, "local", "codex") {
		t.Fatal("kind prefs must read the shadow table")
	}
}

type refusingTransport struct{ hits atomic.Int64 }

func (r *refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.hits.Add(1)
	return nil, errors.New("test: outbound HTTP refused: " + req.URL.String())
}

type outsideWatch struct {
	opts  options
	http  *refusingTransport
	rows  string
	files []string
}

func watchOutside(t *testing.T, opts options) *outsideWatch {
	t.Helper()
	w := &outsideWatch{opts: opts, http: &refusingTransport{}}
	prev := http.DefaultTransport
	http.DefaultTransport = w.http
	t.Cleanup(func() { http.DefaultTransport = prev })
	w.rows = liveRows(t, opts.dataDir)
	w.files = dirSnapshot(t, opts.dataDir)
	return w
}

func (w *outsideWatch) check(t *testing.T, c *core) {
	t.Helper()
	if n := c.deny.Calls(); n != 0 {
		t.Errorf("W2 reached a denied port %d times", n)
	}
	herdr, ok := c.rt.HerdrPort.(*shadow.ReplayHerdr)
	if !ok {
		t.Fatalf("shadow herdr port is %T", c.rt.HerdrPort)
	}
	if got := herdr.Intents(); len(got) != 0 {
		t.Errorf("W2 sent herdr writes in shadow mode: %+v", got)
	}
	if n := w.http.hits.Load(); n != 0 {
		t.Errorf("W2 sent %d outbound HTTP requests (the Rust upstream included)", n)
	}
	if got := dirSnapshot(t, w.opts.dataDir); !slices.Equal(got, w.files) {
		t.Errorf("W2 touched the live data dir:\nbefore %v\nafter  %v", w.files, got)
	}
	if got := liveRows(t, w.opts.dataDir); got != w.rows {
		t.Errorf("W2 wrote the live DB:\nbefore %s\nafter  %s", w.rows, got)
	}
}

func liveRows(t *testing.T, dataDir string) string {
	t.Helper()
	live, err := sql.Open("sqlite", "file:"+db.Path(dataDir)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	tables, err := live.Query("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	tables.Close()
	var out []string
	for _, name := range names {
		rows, err := live.Query(`SELECT * FROM "` + name + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		var lines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, fmt.Sprint(vals...))
		}
		rows.Close()
		sort.Strings(lines)
		out = append(out, name+"="+strings.Join(lines, ";"))
	}
	return strings.Join(out, "\n")
}

func watchedShadowCore(t *testing.T, edit func(*options)) (*core, *outsideWatch) {
	t.Helper()
	opts := shadowOptions(t)
	if edit != nil {
		edit(&opts)
	}
	w := watchOutside(t, opts)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.state.Stop()
		c.conn.Close()
	})
	return c, w
}

type stubQuotaIDs struct{}

func (stubQuotaIDs) IdentityForHost(string, string) (quota.IdentityCfg, bool) {
	return quota.IdentityCfg{}, false
}
func (stubQuotaIDs) HostToolsDetected(string) bool { return false }

type stubQuotaHosts struct{}

func (stubQuotaHosts) IsCurrent(*quota.Fence) bool { return true }

type recordingPeers struct {
	cleared []string
	noted   []string
}

func (p *recordingPeers) ClearQuota(key string)                                                  { p.cleared = append(p.cleared, key) }
func (*recordingPeers) SpawnQuotaPush(context.Context, string, string, *string, *string, string) {}
func (p *recordingPeers) NoteCleared(_ context.Context, bot string) error {
	p.noted = append(p.noted, bot)
	return nil
}

func withRunnersPeers(t *testing.T, peers runnersPeers) {
	t.Helper()
	prev := runnersPeersOf
	runnersPeersOf = func(*core) runnersPeers { return peers }
	t.Cleanup(func() { runnersPeersOf = prev })
}

func w2Loops(c *core) []string {
	var out []string
	for _, l := range c.loops {
		if knownLoops[l.name] == "W2" {
			out = append(out, l.name)
		}
	}
	return out
}

func TestRunnersWiringRegistersEveryW2LoopAndTouchesNothingOutside(t *testing.T) {
	c, w := watchedShadowCore(t, func(o *options) { o.shadowRun = true })
	if got := w2Loops(c); !slices.Equal(got, []string{"quota-codex-poller", "quota-claude-poller", "quota-grok-poller", "quota-agy-poller", "agy-login-watcher", "agy-identity-poller", "agy-kickstart", "quota-week-ratio", "codex-cold-backfill", "reset-credit-expiry", "models-slots", "webpush-incident", "webpush-main", "webpush-new-models", "webpush-claude-aliases", "webpush-reset-credits", "memstat", "db-pool", "db-optimize", "history-retention", "build-scheduler-sweeper", "build-counts-push", "default-session-poller", "remote-purge", "pane-scanner", "autostart-pane-gone", "background-stuck", "quota-muse-poller", "voice-call", "message-pretranslate"}) {
		t.Fatalf("W2 loops = %v", got)
	}
	if c.run.quotaStore == nil {
		t.Fatal("the quota store must be built in the shadow assembly")
	}
	w.check(t, c)
}

func TestRunnersCreditExpiryLoopTicksIntoTheShadowCopyAndJoinsOnShutdown(t *testing.T) {
	withRunnersPeers(t, runnersPeers{quotaIDs: stubQuotaIDs{}, quotaHosts: stubQuotaHosts{}})
	c, w := watchedShadowCore(t, func(o *options) { o.shadowRun = true })
	if got := w2Loops(c); !slices.Equal(got, []string{"quota-codex-poller", "quota-claude-poller", "quota-grok-poller", "quota-agy-poller", "agy-login-watcher", "agy-identity-poller", "agy-kickstart", "quota-week-ratio", "codex-cold-backfill", "reset-credit-expiry", "models-slots", "webpush-incident", "webpush-main", "webpush-new-models", "webpush-claude-aliases", "webpush-reset-credits", "memstat", "db-pool", "db-optimize", "history-retention", "build-scheduler-sweeper", "build-counts-push", "default-session-poller", "remote-purge", "pane-scanner", "autostart-pane-gone", "background-stuck", "quota-muse-poller", "voice-call", "message-pretranslate"}) {
		t.Fatalf("W2 loops = %v", got)
	}
	expires := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	c.run.quotaStore.Set("local", "codex", quota.Quota{
		UpdatedAt:    quota.NowString(),
		ResetCredits: &quota.ResetCredits{Available: 1, Credits: []quota.ResetCredit{{ID: "rc-w2", Status: "available", ExpiresAt: &expires}}},
	})
	keep := c.loops[:0:0]
	for _, l := range c.loops {
		if l.name == creditExpiryLoopName {
			keep = append(keep, l)
		}
	}
	c.loops, c.recover, c.bgWait = keep, nil, 10*time.Second
	if err := c.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw := shadowRaw(t, c)
	key := rq.CreditExpiryEventKey("rc-w2")
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		if err := raw.QueryRow("SELECT COUNT(*) FROM supervisor_inbox WHERE event_key = ?", key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the credit-expiry worker never ticked into the shadow inbox")
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw.Close()
	if got := c.state.Background.Unfinished(); !slices.Equal(got, []string{creditExpiryLoopName}) {
		t.Fatalf("running loops = %v", got)
	}
	began := time.Now()
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatalf("shutdown left %v running", left)
	}
	if got := c.state.Background.Unfinished(); len(got) != 0 || time.Since(began) > 5*time.Second {
		t.Fatalf("the worker parked on its 10-minute wait must return on cancel: left %v after %v", got, time.Since(began))
	}
	w.check(t, c)
}

func TestRunnersLateBoundQuotaAndLimitClearerAreUnavailableUntilWired(t *testing.T) {
	peers := &recordingPeers{}
	withRunnersPeers(t, runnersPeers{quotaPush: peers, judgeNoter: peers})
	c := shadowCore(t, nil)
	ctx := context.Background()
	unavailable := func(what string, err error) {
		t.Helper()
		var pe *ports.PortError
		if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
			t.Fatalf("%s: want PortUnavailable, got %v", what, err)
		}
	}
	c.rt.QuotaAccess = nil
	c.run.quotaStore = nil
	snap, err := c.run.quota.Snapshot(ctx, "codex")
	if snap != nil {
		t.Fatalf("an unwired quota must not look like a reading: %+v", snap)
	}
	unavailable("Snapshot", err)
	_, err = c.run.quota.ResolveKey(ctx, "local", "codex", nil)
	unavailable("ResolveKey", err)
	unavailable("StoreSnapshot", c.run.quota.StoreSnapshot(ctx, "codex", ports.QuotaSnapshot{}))
	unavailable("RecordLimitHit", c.run.quota.RecordLimitHit(ctx, "codex", ports.LimitHit{}))
	unavailable("ClearLimit", c.run.quota.ClearLimit(ctx, "codex"))
	unavailable("TurnCloseClearLimit", c.run.limits.TurnCloseClearLimit(ctx, "a"))
	cleared, err := c.run.limits.ClearLimitHitOlderThan(ctx, db.Bot{ID: "a", Kind: "codex"}, time.Now())
	if cleared {
		t.Fatal("an unwired clearer must not report a clear")
	}
	unavailable("ClearLimitHitOlderThan", err)
	orphan := quota.NewStore(c.shadowRoot, stubQuotaIDs{}, stubQuotaHosts{}, c.run.quotaCache, nil)
	c.run.quotaStore, c.run.peers = orphan, runnersPeers{judgeNoter: peers}
	unavailable("clearer without push", c.run.limits.TurnCloseClearLimit(ctx, "a"))
	c.run.peers = runnersPeers{quotaPush: peers}
	unavailable("clearer without judge", c.run.limits.TurnCloseClearLimit(ctx, "a"))
	if len(peers.cleared) != 0 || len(peers.noted) != 0 {
		t.Fatalf("an unwired clearer must not push or note: %v %v", peers.cleared, peers.noted)
	}
}

func TestRunnersLateBoundQuotaAndLimitClearerReachTheOneQuotaStoreOnceWired(t *testing.T) {
	peers := &recordingPeers{}
	withRunnersPeers(t, runnersPeers{quotaIDs: stubQuotaIDs{}, quotaHosts: stubQuotaHosts{}, quotaPush: peers, judgeNoter: peers})
	c := shadowCore(t, nil)
	ctx := context.Background()
	raw := shadowRaw(t, c)
	if _, err := raw.Exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','alfa','codex','h1','t')"); err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	bucket := "seven_day"
	c.run.quotaStore.Set("local", "codex", quota.Quota{UpdatedAt: quota.NowString(), SevenDay: &quota.Window{UsedPct: 100}})
	c.run.quotaStore.RestoreLimitHit("local", "codex", quota.LimitHit{Message: "limit", Until: &until, At: quota.NowString(), Bucket: &bucket})
	c.rt.QuotaAccess = &runwire.QuotaAccess{Mode: ports.ModeReplay, Store: c.run.quotaStore, Ids: stubQuotaIDs{}, Push: peers, Cleared: peers, NoFiveHour: func(string) bool { return false }}
	snap, err := c.run.quota.Snapshot(ctx, "codex")
	if err != nil || snap == nil || snap.LimitHit == nil || snap.SevenDay == nil || snap.SevenDay.UsedPct != 100 {
		t.Fatalf("wired snapshot = %+v, %v", snap, err)
	}
	if err := c.run.limits.TurnCloseClearLimit(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if q, _ := c.run.quotaStore.Get("codex"); q.LimitHit != nil {
		t.Fatalf("the clearer must clear the one quota store: %+v", q.LimitHit)
	}
	if snap, _ := c.run.quota.Snapshot(ctx, "codex"); snap == nil || snap.LimitHit != nil {
		t.Fatalf("QuotaAccess must see the same store the clearer cleared: %+v", snap)
	}
	if !slices.Equal(peers.cleared, []string{"codex"}) || !slices.Equal(peers.noted, []string{"a"}) {
		t.Fatalf("push cleared %v, judge noted %v", peers.cleared, peers.noted)
	}
	unknown := c.run.limits.TurnCloseClearLimit(ctx, "nobody")
	var pe *ports.PortError
	if !errors.As(unknown, &pe) || pe.Kind != ports.PortNotFound {
		t.Fatalf("an unknown bot = %v", unknown)
	}
}

func TestRunnersLimitClearerReadsItsPeersAtCallTimeSoALaterWiringTakesEffect(t *testing.T) {
	withRunnersPeers(t, runnersPeers{quotaIDs: stubQuotaIDs{}, quotaHosts: stubQuotaHosts{}})
	c := shadowCore(t, nil)
	ctx := context.Background()
	raw := shadowRaw(t, c)
	if _, err := raw.Exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','alfa','codex','h1','t')"); err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	bucket := "seven_day"
	c.run.quotaStore.Set("local", "codex", quota.Quota{UpdatedAt: quota.NowString(), SevenDay: &quota.Window{UsedPct: 100}})
	c.run.quotaStore.RestoreLimitHit("local", "codex", quota.LimitHit{Message: "limit", Until: &until, At: quota.NowString(), Bucket: &bucket})
	err := c.run.limits.TurnCloseClearLimit(ctx, "a")
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("before push and judge are wired: %v", err)
	}
	late := &recordingPeers{}
	c.run.peers.quotaPush, c.run.peers.judgeNoter = late, late
	if err := c.run.limits.TurnCloseClearLimit(ctx, "a"); err != nil {
		t.Fatalf("wiring push and judge after the core was built must take effect: %v", err)
	}
	if q, _ := c.run.quotaStore.Get("codex"); q.LimitHit != nil {
		t.Fatalf("the late-wired clearer must clear the one quota store: %+v", q.LimitHit)
	}
	if !slices.Equal(late.cleared, []string{"codex"}) || !slices.Equal(late.noted, []string{"a"}) {
		t.Fatalf("push cleared %v, judge noted %v", late.cleared, late.noted)
	}
	cleared, err := c.run.limits.ClearLimitHitOlderThan(ctx, db.Bot{ID: "a", ProjectID: "p", Kind: "codex"}, time.Now())
	if err != nil || cleared {
		t.Fatalf("nothing left to clear: %v, %v", cleared, err)
	}
}

type blockingReviveEnv struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingReviveEnv) AutostartStatus(string) reconcile.AutostartStatus {
	return reconcile.AutostartDone
}
func (b *blockingReviveEnv) Connected(context.Context, string) bool               { return true }
func (b *blockingReviveEnv) HerdrMaintenanceActive(context.Context) (bool, error) { return false, nil }
func (b *blockingReviveEnv) StartBotLocked(context.Context, ports.BotLockGuard, string) (string, error) {
	close(b.started)
	<-b.release
	return "r2", nil
}

func TestShutdownGivesUpWhenAutostartReviverStalls(t *testing.T) {
	c := shadowCore(t, nil)
	c.bgWait = 50 * time.Millisecond
	raw := shadowRaw(t, c)
	if _, err := raw.Exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO bots (id, project_id, name, kind, hook_token, autostart, created_at) VALUES ('b1','p','alfa','claude','h1',1,'t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO runs (id, bot_id, state, exit_reason, started_at, ended_at) VALUES ('r1','b1','exited','pane gone','t','t')"); err != nil {
		t.Fatal(err)
	}
	env := &blockingReviveEnv{started: make(chan struct{}), release: make(chan struct{})}
	rev, err := reconcile.NewAutostartReviver(reconcile.ReviveDeps{
		Store: c.store, Boot: env, Hosts: env, Maintenance: env, Starter: env, Locks: c.rt.BotLock, Shutdown: c.lifetime(),
	})
	if err != nil {
		t.Fatal(err)
	}
	c.run.reconcile.reviver = rev
	released := false
	defer func() {
		if !released {
			close(env.release)
			rev.Wait()
		}
	}()
	rev.SpawnRevive("local", []reconcile.Lost{{BotID: "b1", RunID: "r1"}})
	<-env.started
	done := make(chan []string, 1)
	go func() { done <- c.shutdown(nil) }()
	select {
	case left := <-done:
		if !slices.Contains(left, "autostart-reviver") {
			t.Fatalf("shutdown must report stalled autostart-reviver, got %v", left)
		}
	case <-time.After(time.Second):
		close(env.release)
		released = true
		<-done
		t.Fatal("shutdown hung waiting on stalled autostart-reviver")
	}
	close(env.release)
	released = true
	rev.Wait()
}
