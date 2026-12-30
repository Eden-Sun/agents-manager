package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const cacheLine = `{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":130000,"cached_input_tokens":105000,"output_tokens":2400},"last_token_usage":{"input_tokens":30000,"cached_input_tokens":25000,"output_tokens":400},"model_context_window":258400}}}` + "\n"

type cacheConnStatus struct{}

func (cacheConnStatus) StatusOf(string) (mgr.Status, bool) { return mgr.Status{Connected: true}, true }

type cacheCountTasks struct {
	ports.BgTasks
	calls atomic.Int64
}

func (b *cacheCountTasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	b.calls.Add(1)
	b.BgTasks.Go(ctx, name, fn)
}

type cacheExec struct {
	modeTestHostExec
	started chan struct{}
	release chan struct{}
	fail    bool
	text    string
}

func (e *cacheExec) Exec(ctx context.Context, _ ports.HostFence, _ string, _ []byte) (ports.ExecResult, error) {
	select {
	case e.started <- struct{}{}:
	default:
	}
	select {
	case <-e.release:
	case <-ctx.Done():
		return ports.ExecResult{}, ctx.Err()
	}
	if e.fail {
		return ports.ExecResult{}, errors.New("fake read failure")
	}
	text := cmp.Or(e.text, cacheLine)
	return ports.ExecResult{Stdout: fmt.Sprintf("AM_ROLLOUT %d\n%s", len(text), text)}, nil
}

func cacheLiveCore(t *testing.T) (*core, db.Run, *cacheExec) {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(releaseRouteRuntimes)
	c.rt = newRuntimeSet(c)
	out := &modeTestSideEffects{}
	c.outbound.http, c.outbound.ssh, c.outbound.push, c.outbound.stdio = out, out, out, out
	c.outbound.deployGit, c.outbound.deployActions = out, out
	e := &cacheExec{modeTestHostExec: modeTestHostExec{portstest.NewFakeHostExecPort(portstest.NewCallLog())}, started: make(chan struct{}, 4), release: make(chan struct{})}
	h := portstest.NewFakeHerdrPort(portstest.NewCallLog())
	h.SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Kind: "codex", AgentSession: &ports.HerdrAgentSession{Value: "session-1"}})
	c.rt.HostExec, c.rt.HerdrPort, c.rt.PaneProbe = e, modeTestHerdr{h}, modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	c.hosts.auth.Apply([]hosts.HostCfg{{Name: "test-host", SSH: "fake", HerdrSession: "fake-session"}})
	c.hosts.authority.Conns = cacheConnStatus{}
	c.hosts.sessions.Conns = cacheConnStatus{}
	wireExec(t, c, `INSERT INTO projects (id,path,label,host,created_at) VALUES ('cache-p','/tmp/fake','p','test-host','t')`)
	wireExec(t, c, `INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('cache-b','cache-p','cache','codex','fake','t')`)
	wireExec(t, c, `INSERT INTO runs (id,bot_id,state,agent_status,pane_id,started_at,native_session_id) VALUES ('cache-r','cache-b','running','idle','pane','2026-01-01T00:00:00.000Z','session-1')`)
	wireExec(t, c, `INSERT INTO lineage_sessions (id,project_id,line,session_id,state,created_at,updated_at) VALUES ('cache-l','cache-p','web','session-1','active','t','t')`)
	var bot *db.Bot
	var run *db.Run
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](t.Context(), q, "cache-b")
		if err != nil {
			return err
		}
		run, err = db.Fetch[db.Run](t.Context(), q, "cache-r")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wireExec(t, c, `UPDATE runs SET launch_rev=? WHERE id='cache-r'`, launchrev.Of(*bot))
	return c, *run, e
}

func TestLiveCodexCacheReadsInBackgroundOnceAndUpdatesLineage(t *testing.T) {
	c, run, e := cacheLiveCore(t)
	tasks := &cacheCountTasks{BgTasks: c.rt.BgTasks}
	c.rt.BgTasks = tasks
	defer func() {
		select {
		case <-e.release:
		default:
			close(e.release)
		}
		c.rt.BgTasks.Wait()
	}()
	returned := make(chan struct{})
	go func() { c.refreshCodexCache(t.Context(), run, "pane"); close(returned) }()
	select {
	case <-e.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no remote read")
	}
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("sweep blocked by remote read")
	}
	c.refreshCodexCache(t.Context(), run, "pane")
	if got := tasks.calls.Load(); got != 1 {
		t.Fatalf("started %d tasks for the same run", got)
	}
	close(e.release)
	c.rt.BgTasks.Wait()
	select {
	case <-e.started:
		t.Fatal("duplicate read during the same run")
	default:
	}
	pct, ok := c.lcTurn.ledger.PromptCache().CodexContextPct("cache-r")
	if !ok || pct < 11.60 || pct > 11.62 {
		t.Fatalf("context = %v %v", pct, ok)
	}
	var in, cached, out, ctx int64
	if err := c.conn.QueryRow(`SELECT input_tokens,cached_input_tokens,output_tokens,context_tokens FROM lineage_sessions WHERE id='cache-l'`).Scan(&in, &cached, &out, &ctx); err != nil {
		t.Fatal(err)
	}
	if in != 130000 || cached != 105000 || out != 2400 || ctx != 30000 {
		t.Fatalf("lineage = %d %d %d %d", in, cached, out, ctx)
	}
}

func TestLiveCodexCacheDiscardsAReplacedHost(t *testing.T) {
	c, run, e := cacheLiveCore(t)
	defer func() {
		select {
		case <-e.release:
		default:
			close(e.release)
		}
		c.rt.BgTasks.Wait()
	}()
	c.refreshCodexCache(t.Context(), run, "pane")
	select {
	case <-e.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no remote read")
	}
	c.hosts.auth.Reconnect("test-host")
	close(e.release)
	c.rt.BgTasks.Wait()
	if _, ok := c.lcTurn.ledger.PromptCache().CodexContextPct("cache-r"); ok {
		t.Fatal("stale host wrote context")
	}
	var n int64
	if err := c.conn.QueryRow(`SELECT COALESCE(context_tokens,0) FROM lineage_sessions WHERE id='cache-l'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale host wrote lineage: %d %v", n, err)
	}
}

func TestShadowCodexCacheDoesNotCallRemotePorts(t *testing.T) {
	c := shadowCore(t, nil)
	wireExec(t, c, `INSERT INTO projects (id,path,label,host,created_at) VALUES ('cache-p','/tmp/fake','p','test-host','t')`)
	wireExec(t, c, `INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('cache-b','cache-p','cache','codex','fake','t')`)
	pane, session := "pane", "session-1"
	before := c.deny.Calls()
	tasks := &cacheCountTasks{BgTasks: c.rt.BgTasks}
	c.rt.BgTasks = tasks
	c.refreshCodexCache(t.Context(), db.Run{ID: "cache-r", BotID: "cache-b", PaneID: &pane, NativeSessionID: &session}, pane)
	c.rt.BgTasks.Wait()
	if tasks.calls.Load() != 0 {
		t.Fatalf("shadow scheduled %d remote jobs", tasks.calls.Load())
	}
	if got := c.deny.Calls() - before; got != 0 {
		t.Fatalf("shadow made %d remote calls", got)
	}
}

func TestLiveCodexCacheBacksOffAfterReadFailure(t *testing.T) {
	c, run, e := cacheLiveCore(t)
	e.fail = true
	defer func() {
		select {
		case <-e.release:
		default:
			close(e.release)
		}
		c.rt.BgTasks.Wait()
	}()
	c.refreshCodexCache(t.Context(), run, "pane")
	select {
	case <-e.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no remote read")
	}
	close(e.release)
	c.rt.BgTasks.Wait()
	c.refreshCodexCache(t.Context(), run, "pane")
	c.rt.BgTasks.Wait()
	select {
	case <-e.started:
		t.Fatal("failure was retried before the backoff expired")
	default:
	}
	if _, ok := c.lcTurn.ledger.PromptCache().CodexContextPct("cache-r"); ok {
		t.Fatal("failed read wrote context")
	}
}

func TestLiveCodexCacheBindsAnIdleRunsNativeSessionBeforeReading(t *testing.T) {
	c, run, e := cacheLiveCore(t)
	defer func() {
		select {
		case <-e.release:
		default:
			close(e.release)
		}
		c.rt.BgTasks.Wait()
	}()
	client, err := (pollFallback{c}).CodexClient(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	epoch, ok := (pollFallback{c}).TargetEpoch(client.Fence())
	if !ok {
		t.Fatal("no target epoch for the remote host")
	}
	terminal := "term-1"
	c.rt.HerdrPort.(modeTestHerdr).SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Kind: "codex", TerminalID: &terminal, AgentSession: &ports.HerdrAgentSession{Value: "session-1"}})
	wireExec(t, c, `UPDATE runs SET native_session_id=NULL, herdr_session='fake-session', terminal_id=?, host='test-host', host_generation=? WHERE id='cache-r'`, terminal, epoch)
	if err := c.store.Read(func(q db.CoreConn) error {
		fresh, err := db.Fetch[db.Run](t.Context(), q, "cache-r")
		if err == nil {
			run = *fresh
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.refreshCodexCache(t.Context(), run, "pane")
	select {
	case <-e.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no remote read")
	}
	close(e.release)
	c.rt.BgTasks.Wait()
	var native *string
	if err := c.conn.QueryRow(`SELECT native_session_id FROM runs WHERE id='cache-r'`).Scan(&native); err != nil {
		t.Fatal(err)
	}
	if native == nil || *native != "session-1" {
		t.Fatalf("native session = %v", native)
	}
	if pct, ok := c.lcTurn.ledger.PromptCache().CodexContextPct("cache-r"); !ok || pct < 11.60 || pct > 11.62 {
		t.Fatalf("context = %v %v", pct, ok)
	}
}

func TestARemoteCodexRunLearnsWhatAColdStartCosts(t *testing.T) {
	c, run, e := cacheLiveCore(t)
	close(e.release)
	at := time.Now().UTC().Add(-time.Hour)
	reset := at.Add(4 * time.Hour).Unix()
	e.text = `{"timestamp":"` + at.Format(time.RFC3339) + `","type":"turn_context","payload":{"model":"gpt-6.3-astra"}}` + "\n"
	total := 0
	for i := range 4 {
		total += 150_000
		e.text += fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d},"last_token_usage":{"input_tokens":150000,"cached_input_tokens":10000},"model_context_window":400000},"rate_limits":{"limit_id":"codex","plan_type":"plus","primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d}}}}`,
			at.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), total, 10+7*i, reset) + "\n"
	}
	c.refreshCodexCacheNow(t.Context(), run, "pane")
	if pct, _, ok := c.lcTurn.ledger.ColdCost(run.ID); !ok || pct != 7 {
		t.Fatal(pct, ok)
	}
	var rows int
	if err := c.conn.QueryRowContext(t.Context(), "SELECT count(*) FROM quota_samples WHERE key='test-host/codex' AND pool='cold:gpt-6.3-astra'").Scan(&rows); err != nil || rows != 3 {
		t.Fatal(rows, err)
	}
	other := "gpt-6.3-sol"
	run.RuntimeModel = &other
	c.refreshColdCost(t.Context(), c.run.pollers.codex, ports.HostFence{HostID: "test-host"}, run)
	if pct, _, ok := c.lcTurn.ledger.ColdCost(run.ID); ok {
		t.Fatal("a model without samples shows a number", pct)
	}
}

func TestAResumedRemoteCodexRunShowsItsLastUsageAsSoonAsItIsUp(t *testing.T) {
	c, _, e := cacheLiveCore(t)
	close(e.release)
	client, err := (pollFallback{c}).CodexClient(t.Context(), db.Run{ID: "cache-r", BotID: "cache-b"})
	if err != nil {
		t.Fatal(err)
	}
	epoch, ok := (pollFallback{c}).TargetEpoch(client.Fence())
	if !ok {
		t.Fatal("no target epoch for the remote host")
	}
	c.rt.HerdrPort.(modeTestHerdr).SetAgent(ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Kind: "codex"})
	wireExec(t, c, `UPDATE runs SET native_session_id=NULL, resume_session_id='session-1', herdr_session='fake-session', host='test-host', host_generation=? WHERE id='cache-r'`, epoch)
	var called string
	c.codexRunUp(func(_, run string) { called = run })("cache-b", "cache-r")
	c.rt.BgTasks.Wait()
	if called != "cache-r" {
		t.Fatalf("notice capture run = %q", called)
	}
	run := map[string]any{"id": "cache-r", "resume_session_id": "session-1"}
	c.lcTurn.ledger.PromptCache().Annotate(run, "codex", time.Now(), nil)
	pc, ok := run["prompt_cache"].(map[string]any)
	if !ok || pc["context_used_tokens"] != int64(30000) {
		t.Fatalf("prompt_cache = %v", run["prompt_cache"])
	}
}
