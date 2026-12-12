package core

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/remoterollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type pqrHosts struct{}

func (pqrHosts) Fence(_ context.Context, host string) (ports.HostFence, bool, error) {
	return ports.HostFence{HostID: ports.HostID(host), Generation: 1}, true, nil
}
func (pqrHosts) Connected(context.Context, ports.HostFence) bool    { return true }
func (pqrHosts) IsCurrent(context.Context, ports.HostFence) bool    { return true }
func (pqrHosts) RemotePath(context.Context, ports.HostFence) string { return "" }

type pqrExec struct {
	mu      sync.Mutex
	t       *testing.T
	calls   int
	reads   int
	out     string
	delay   time.Duration
	refuse  bool
	onRead  func()
	scripts []string
}

func (*pqrExec) PortMode() ports.Mode { return ports.ModeReplay }

func (f *pqrExec) Exec(ctx context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	f.mu.Lock()
	f.calls++
	delay, refuse := f.delay, f.refuse
	f.mu.Unlock()
	if refuse {
		return ports.ExecResult{}, ports.NewPortError(ports.PortUnavailable, "shadow 模式不對外：host exec")
	}
	if !strings.Contains(script, "python3 -c") || !strings.Contains(script, "/Users/me/.codex") || !strings.Contains(script, "8388608") {
		f.t.Errorf("script = %.80q", script)
	}
	select {
	case <-time.After(delay):
	case <-ctx.Done():
		return ports.ExecResult{}, ctx.Err()
	}
	f.mu.Lock()
	f.reads++
	f.scripts = append(f.scripts, script)
	out, onRead := f.out, f.onRead
	f.mu.Unlock()
	if onRead != nil {
		onRead()
	}
	if out == "ERROR" {
		return ports.ExecResult{}, errors.New("offline")
	}
	return ports.ExecResult{Stdout: out}, nil
}

func (*pqrExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return errors.New("not used")
}

func (*pqrExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

func (f *pqrExec) set(edit func(*pqrExec)) {
	f.mu.Lock()
	edit(f)
	f.mu.Unlock()
}

func (f *pqrExec) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

type pqrClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *pqrClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *pqrClock) age(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

type pqrRollouts struct {
	local  *pqRollouts
	remote *remoterollout.Reader
}

func (r pqrRollouts) LocalTail(ctx context.Context, bot db.Bot, session string) (string, bool) {
	return r.local.LocalTail(ctx, bot, session)
}

func (r pqrRollouts) RemotePending(ctx context.Context, bot db.Bot, run db.Run, host, session string) ([]codexasync.AsyncQuestion, bool) {
	return r.remote.RemotePending(ctx, bot, run, host, session)
}

var _ codexasync.Rollouts = pqrRollouts{}

type pqRemoteCodex struct {
	*pqRig
	ssh   *pqrExec
	clock *pqrClock
	ids   map[string]map[string]string
}

func (g *pqRig) setSession(live *string) {
	g.sessions.mu.Lock()
	defer g.sessions.mu.Unlock()
	if live == nil {
		delete(g.sessions.live, pqPane)
		return
	}
	g.sessions.live[pqPane] = *live
}

func (g *pqRig) cxBot(t *testing.T) db.Bot {
	t.Helper()
	b, err := botByID(context.Background(), g.store, "cx")
	if err != nil || b == nil {
		t.Fatal(b, err)
	}
	return *b
}

func remoteCodexReal(t *testing.T, log string) *pqRemoteCodex {
	t.Helper()
	g := newPQ(t)
	g.exec(t, "UPDATE projects SET host='m4p' WHERE id='p'")
	g.exec(t, `UPDATE bots SET env_json='{"CODEX_HOME":"/Users/me/.codex"}' WHERE id='cx'`)
	live := pqSession
	g.codex(t, nil, pqCollapsed, &live, pqSession)
	g.exec(t, "UPDATE runs SET runtime_identity='', launch_rev=? WHERE bot_id='cx'", launchrev.Of(g.cxBot(t)))
	r := &pqRemoteCodex{pqRig: g, ssh: &pqrExec{t: t, out: log}, clock: &pqrClock{at: time.Unix(1_000_000, 0)}, ids: map[string]map[string]string{}}
	reader := remoterollout.New(remoterollout.Deps{Store: g.store, Hosts: pqrHosts{}, Exec: r.ssh, Tasks: appstate.NewBackground(),
		LiveSession: func(ctx context.Context, run db.Run, pane string) (string, bool, bool) {
			s, ok := g.sessions.LiveSession(ctx, run, pane)
			return s, ok, true
		},
		IdentityEnv: func(_ context.Context, host, name string) (map[string]string, bool) {
			v, ok := r.ids[host+"/"+name]
			return v, ok
		},
		LaunchRev: launchrev.Of,
		Now:       r.clock.now,
	})
	obs, err := codexasync.New(context.Background(), codexasync.Deps{Store: g.store, Panes: g.panes, Sessions: g.sessions,
		Rollouts: pqrRollouts{local: g.rollouts, remote: reader}, Tasks: &portstest.FakeBgTasks{}, EmitBotStatus: func(context.Context, string) {}})
	if err != nil {
		t.Fatal(err)
	}
	runtime.Load().CodexAsync = obs
	return r
}

func (r *pqRemoteCodex) wantReads(t *testing.T, n int) {
	t.Helper()
	if got := r.ssh.count(); got != n {
		t.Fatalf("reads = %d, want %d", got, n)
	}
}

func TestRemoteCodexAPIReadsOptionsAndSingleFlightsPollingForTwentySeconds(t *testing.T) {
	r := remoteCodexReal(t, pqAsk("remote", `[{"title":"Remote question?","options":["A","B"]}]`))
	r.ssh.set(func(f *pqrExec) { f.delay = 40 * time.Millisecond })
	var a, b map[string]any
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a = r.get(t, "cx") }()
	go func() { defer wg.Done(); b = r.get(t, "cx") }()
	wg.Wait()
	if pqJSON(t, a) != pqJSON(t, b) {
		t.Fatalf("%v != %v", a, b)
	}
	if q := questionAt(t, a, 0); q["question"] != "Remote question?" || pqJSON(t, q["options"]) != `[{"description":"","label":"A"},{"description":"","label":"B"}]` {
		t.Fatalf("%v", q)
	}
	r.ssh.set(func(f *pqrExec) { f.out = "ERROR" })
	r.clock.age(15 * time.Second)
	if pqJSON(t, r.get(t, "cx")) != pqJSON(t, a) {
		t.Fatal("still fresh at fifteen seconds")
	}
	r.wantReads(t, 1)
	r.clock.age(6 * time.Second)
	if body := r.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("%v", body)
	}
	r.wantReads(t, 2)
}

func TestChangingIdentityOrEnvWhileRunningNeverReadsTheNewDirectory(t *testing.T) {
	r := remoteCodexReal(t, pqAsk("old", `[{"title":"Old account question?"}]`))
	r.ids["m4p/old-account"] = map[string]string{"CODEX_HOME": "/Users/me/.codex"}
	r.ids["m4p/new-account"] = map[string]string{"CODEX_HOME": "/Users/me/.codex-new"}
	r.exec(t, "UPDATE bots SET identity='old-account', env_json='{}' WHERE id='cx'")
	r.exec(t, "UPDATE runs SET runtime_identity='old-account', launch_rev=? WHERE id='rcx'", launchrev.Of(r.cxBot(t)))
	r.exec(t, "UPDATE bots SET identity='new-account' WHERE id='cx'")
	if q := questionAt(t, r.get(t, "cx"), 0); q["question"] != "Old account question?" {
		t.Fatalf("%v", q)
	}
	r.wantReads(t, 1)
	if s := r.ssh.scripts[0]; strings.Contains(s, ".codex-new") {
		t.Fatalf("read the new account's home: %.120q", s)
	}
	r.clock.age(21 * time.Second)
	r.exec(t, `UPDATE bots SET env_json='{"CODEX_HOME":"/Users/me/changed-env"}' WHERE id='cx'`)
	body := r.get(t, "cx")
	if body["questions"] != nil || pqJSON(t, body["async_screen"]) != `{"count":1,"expanded":false}` {
		t.Fatalf("changed env cannot be proven to be the launch env: %v", body)
	}
	r.wantReads(t, 1)
}

func TestRemoteCodexFailureAndTimeoutAreCachedAndKeepScreenCount(t *testing.T) {
	failed := remoteCodexReal(t, "ERROR")
	for range 2 {
		wantJSON(t, failed.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
	}
	failed.wantReads(t, 1)

	slow := remoteCodexReal(t, "not reached")
	slow.ssh.set(func(f *pqrExec) { f.delay = 30 * time.Second })
	at := time.Now()
	if body := slow.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("%v", body)
	}
	if time.Since(at) >= 3*time.Second {
		t.Fatalf("took %v", time.Since(at))
	}
	at = time.Now()
	wantJSON(t, slow.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
	if time.Since(at) >= 500*time.Millisecond {
		t.Fatal("timeout must be cached")
	}
	slow.wantReads(t, 0)
}

func TestRemoteCodexReadsAgainOnlyForANewLiveSession(t *testing.T) {
	r := remoteCodexReal(t, strings.Join([]string{pqAsk("first", `[{"title":"Skipped?"}]`), pqAsk("second", `[{"title":"Still queued?","options":["Yes"]}]`)}, "\n"))
	if body := r.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("two unresolved calls for one queue item must degrade: %v", body)
	}
	r.panes.SetPlain(pqPane, "• Queued follow-up inputs\n  Still queued?\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n")
	if q := questionAt(t, r.get(t, "cx"), 0); q["question"] != "Still queued?" {
		t.Fatalf("%v", q)
	}
	r.wantReads(t, 1)
	next := "new-session"
	r.setSession(&next)
	r.ssh.set(func(f *pqrExec) { f.out = pqAsk("third", `[{"title":"New question?"}]`) + "\n" + pqReply("third", 0) })
	r.panes.SetPlain(pqPane, pqCollapsed)
	if body := r.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("answered question is not pending in new session: %v", body)
	}
	r.wantReads(t, 2)
}

func TestRemoteCodexDBSessionFallbackReadsTheRolloutOnce(t *testing.T) {
	r := remoteCodexReal(t, pqAsk("fallback", `[{"title":"Fallback question?"}]`))
	r.setSession(nil)
	if body := r.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("%v", body)
	}
	r.panes.SetPlain(pqPane, "Fallback question?\n"+pqCollapsed)
	if q := questionAt(t, r.get(t, "cx"), 0); q["question"] != "Fallback question?" {
		t.Fatalf("%v", q)
	}
	r.wantReads(t, 1)
}

func TestTheReaderDiscardsATailWhenTheLiveSessionMovesDuringTheRead(t *testing.T) {
	for name, after := range map[string]func(*pqRig){
		"another session": func(g *pqRig) { next := "new-session"; g.setSession(&next) },
		"binding lost":    func(g *pqRig) { g.setSession(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			r := remoteCodexReal(t, pqAsk("old", `[{"title":"Old question?"}]`))
			r.panes.SetPlain(pqPane, "Old question?\n"+pqCollapsed)
			r.ssh.set(func(f *pqrExec) { f.onRead = func() { after(r.pqRig) } })
			wantJSON(t, r.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
			r.wantReads(t, 1)
		})
	}
}

func TestAShadowHostExecRefusalDegradesToTheScreenCount(t *testing.T) {
	r := remoteCodexReal(t, pqAsk("remote", `[{"title":"Remote question?"}]`))
	r.ssh.set(func(f *pqrExec) { f.refuse = true })
	for range 2 {
		wantJSON(t, r.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
	}
	r.wantReads(t, 0)
	if r.ssh.calls != 1 {
		t.Fatalf("the refusal is cached: %d calls", r.ssh.calls)
	}
}
