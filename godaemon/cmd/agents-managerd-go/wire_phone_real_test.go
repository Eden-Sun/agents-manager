//go:build linux

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	phoneSession   = "11111111-2222-4333-8444-555555555555"
	phoneConfig    = "[[identities]]\nname = \"cc1\"\nkind = \"claude\"\n[identities.env]\nCLAUDE_CONFIG_DIR = \"%s/.claude-cc1\"\n"
	phoneBypassRow = "  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	phoneClaude    = `#!/bin/sh
dir="${CLAUDE_SECURESTORAGE_CONFIG_DIR:-${CLAUDE_CONFIG_DIR:-$HOME/.claude}}"
case "$(cat "$dir/.credentials.json" 2>/dev/null)" in
voice) echo '{"loggedIn":true,"authMethod":"claude.ai","loginExpiresAt":"2027-01-01T00:00:00Z"}' ;;
own) echo '{"loggedIn":true,"authMethod":"claude.ai","loginExpiresAt":"2026-12-30T00:00:00Z"}' ;;
*) echo '{"loggedIn":false}' ;;
esac
`
)

type phoneStart struct {
	args []string
	env  map[string]string
}

func (s phoneStart) phone() bool {
	_, login := s.env[voicecall.EnvLogin]
	_, audio := s.env[voicecall.EnvAudio]
	return login || audio
}

type phoneSnap struct {
	db, dir string
	agents  map[string]ports.HerdrAgentInfo
	envs    map[string]map[string]string
	procs   map[string]int64
}

type phoneHerdr struct {
	*portstest.FakeHerdrPort
	t *testing.T

	mu     sync.Mutex
	agents map[string]ports.HerdrAgentInfo
	envs   map[string]map[string]string
	procs  map[string]int64
	starts []phoneStart
	typed  []string
	box    string
	footer string
	log    string
	fail   func(phoneStart) error
	at     func(event string)
}

func (h *phoneHerdr) event(name string) {
	h.mu.Lock()
	at := h.at
	h.mu.Unlock()
	if at != nil {
		at(name)
	}
}

func (h *phoneHerdr) keep(pane string, env map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.envs[pane] = env
}

func (h *phoneHerdr) WorkspaceCreate(ctx context.Context, f ports.HostFence, s ports.SessionID, cwd, label string, env map[string]string) (ports.HerdrWorkspaceInfo, ports.HerdrPaneInfo, error) {
	w, p, err := h.FakeHerdrPort.WorkspaceCreate(ctx, f, s, cwd, label, env)
	h.keep(p.ID, env)
	return w, p, err
}

func (h *phoneHerdr) TabCreate(ctx context.Context, f ports.HostFence, s ports.SessionID, ws, cwd, label string, env map[string]string) (ports.HerdrPaneInfo, error) {
	p, err := h.FakeHerdrPort.TabCreate(ctx, f, s, ws, cwd, label, env)
	h.keep(p.ID, env)
	return p, err
}

func (h *phoneHerdr) AgentStart(ctx context.Context, f ports.HostFence, s ports.SessionID, name, kind, pane string, args []string, timeout uint64) (ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	start := phoneStart{slices.Clone(args), h.envs[pane]}
	h.starts = append(h.starts, start)
	fail := h.fail
	h.mu.Unlock()
	if start.phone() {
		h.event("phone run starting")
	} else {
		h.event("normal run starting")
	}
	if fail != nil {
		if err := fail(start); err != nil {
			return ports.HerdrAgentInfo{}, err
		}
	}
	cmd := exec.Command("sleep", "300")
	for k, v := range start.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if err := cmd.Start(); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	h.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	id, session := "id", phoneSession
	if i := slices.Index(args, "--session-id"); i >= 0 {
		session = args[i+1]
	}
	info := ports.HerdrAgentInfo{Name: name, Kind: kind, PaneID: pane, Status: "idle", AgentSession: &ports.HerdrAgentSession{Kind: &id, Value: session}}
	h.mu.Lock()
	h.procs[pane], h.agents[pane] = int64(cmd.Process.Pid), info
	h.mu.Unlock()
	return info, nil
}

func (h *phoneHerdr) AgentGet(_ context.Context, _ ports.HostFence, _ ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for pane, a := range h.agents {
		if pane == target || a.Name == target {
			return &a, nil
		}
	}
	return nil, nil
}

func (h *phoneHerdr) AgentWaitReady(ctx context.Context, f ports.HostFence, s ports.SessionID, _, target string, _ []string, _ uint64) (ports.HerdrAgentInfo, error) {
	h.event("agent launched")
	a, err := h.AgentGet(ctx, f, s, target)
	if a == nil {
		return ports.HerdrAgentInfo{}, fmt.Errorf("no agent %s: %v", target, err)
	}
	return *a, nil
}

func (h *phoneHerdr) SessionSnapshot(context.Context, ports.HostFence, ports.SessionID) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	agents, panes := []ports.HerdrAgentInfo{}, []map[string]any{}
	for pane, a := range h.agents {
		agents = append(agents, a)
		panes = append(panes, map[string]any{"pane_id": pane, "workspace_id": "w72-ws", "agent": a.Kind, "agent_status": a.Status})
	}
	return json.Marshal(map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w72-ws", "label": "w72"}}, "tabs": []any{}, "panes": panes, "agents": agents})
}

func (h *phoneHerdr) AgentList(context.Context, ports.HostFence, ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Collect(maps.Values(h.agents)), nil
}

func (h *phoneHerdr) PaneProcessInfo(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string) ([]ports.HerdrProcessInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pid, ok := h.procs[pane]
	if !ok {
		return nil, nil
	}
	return []ports.HerdrProcessInfo{{Argv: []string{"claude"}, PID: &pid}}, nil
}

func (h *phoneHerdr) PaneClose(ctx context.Context, f ports.HostFence, s ports.SessionID, pane string) error {
	h.mu.Lock()
	delete(h.procs, pane)
	delete(h.agents, pane)
	h.mu.Unlock()
	return h.FakeHerdrPort.PaneClose(ctx, f, s, pane)
}

func (h *phoneHerdr) read(pane string, source ports.PaneReadSource) ports.HerdrPaneRead {
	h.mu.Lock()
	defer h.mu.Unlock()
	var b strings.Builder
	for _, line := range h.typed {
		b.WriteString("❯ " + line + "\n")
	}
	b.WriteString(turboRule + "\n❯ " + h.box + "\n" + turboRule + "\n" + h.footer)
	return ports.HerdrPaneRead{PaneID: pane, Source: string(source), Format: "ansi", Text: b.String()}
}

func (h *phoneHerdr) PaneReadANSI(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	h.event("composer read")
	return h.read(pane, source), nil
}

func (h *phoneHerdr) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, source ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	return h.read(pane, source), nil
}

func (h *phoneHerdr) PaneSendText(_ context.Context, _ ports.HostFence, _ ports.SessionID, _, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !strings.HasSuffix(text, "\n") {
		h.box += text
	}
	return nil
}

func (h *phoneHerdr) AgentSendKeys(ctx context.Context, f ports.HostFence, s ports.SessionID, target string, keys []string) error {
	a, _ := h.AgentGet(ctx, f, s, target)
	if a == nil {
		return fmt.Errorf("no agent %s", target)
	}
	return h.PaneSendKeys(ctx, f, s, a.PaneID, keys)
}

func (h *phoneHerdr) PaneSendKeys(_ context.Context, _ ports.HostFence, _ ports.SessionID, pane string, keys []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(keys, "ctrl+c") {
		delete(h.procs, pane)
		delete(h.agents, pane)
		h.box = ""
	}
	if h.box != "" && slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, "enter") }) {
		if h.log != "" {
			line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": h.box}})
			if err != nil {
				return err
			}
			f, err := os.OpenFile(h.log, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err := f.Write(append(line, '\n')); err != nil {
				return err
			}
		}
		h.typed, h.box = append(h.typed, h.box), ""
	}
	return nil
}

type phoneHosts struct {
	*portstest.FakeHostRuntime
	h *phoneHerdr
}

func (p phoneHosts) SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error) {
	p.h.event("session for bot")
	return p.FakeHostRuntime.SessionForBot(ctx, bot, host)
}

type phoneExec struct {
	ports.HostExecPort
	bin string
}

func (e phoneExec) Exec(ctx context.Context, f ports.HostFence, script string, in []byte) (ports.ExecResult, error) {
	if !strings.Contains(script, e.bin) || !strings.Contains(script, "auth status") {
		return e.HostExecPort.Exec(ctx, f, script, in)
	}
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", script).Output()
	return ports.ExecResult{Stdout: string(out)}, err
}

type phoneEnv struct {
	*w72Env
	h    *phoneHerdr
	home string
	stop context.CancelFunc
}

func phoneHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for path, body := range map[string]string{
		".claude-voice/.credentials.json": "voice", ".claude/.credentials.json": "own", ".claude-cc1/.credentials.json": "own",
		"bin/claude": phoneClaude, "work/README": "x",
	} {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func phoneCore(t *testing.T, home string, from *phoneSnap) *phoneEnv {
	t.Helper()
	h := &phoneHerdr{footer: phoneBypassRow, FakeHerdrPort: portstest.NewFakeHerdrPort(portstest.NewCallLog()), t: t, envs: map[string]map[string]string{}, procs: map[string]int64{}, agents: map[string]ports.HerdrAgentInfo{}}
	host := portstest.NewFakeHostRuntime(portstest.NewCallLog())
	bin := filepath.Join(home, "bin/claude")
	opts := shadowOptions(t)
	root, err := shadowRootOf(opts.shadowDB, opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.toml"), fmt.Appendf(nil, phoneConfig, home), 0o600); err != nil {
		t.Fatal(err)
	}
	if from != nil {
		if err := os.Remove(opts.shadowDB); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(from.db, opts.shadowDB); err != nil {
			t.Fatal(err)
		}
	}
	saved := domains
	at := slices.IndexFunc(saved, func(d domain) bool { return d.name == "hosts" })
	before := domain{"phone ports", func(c *core) error {
		c.rt.HerdrPort, c.rt.HostExec = h, phoneExec{c.rt.HostExec, bin}
		return nil
	}}
	after := domain{"phone hosts", func(c *core) error {
		c.rt.HostRuntime = phoneHosts{host, h}
		return nil
	}}
	domains = slices.Insert(slices.Insert(slices.Clone(saved), at+1, after), at, before)
	c, err := buildCoreForTest(t, opts)
	domains = saved
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := sync.OnceFunc(func() { cancel(); c.state.Stop(); c.conn.Close(); deps.Reset() })
	t.Cleanup(stop)
	e := &phoneEnv{w72Env: &w72Env{bp1Env: &bp1Env{t: t, c: c}, herdr: h.FakeHerdrPort}, h: h, home: home, stop: stop}
	depstest.Live(t, deps.Deps{DB: c.conn, UIToken: auth.Fixed(bp1UIToken)})
	e.handler = routes.Handler(http.NotFoundHandler())
	fence, err := c.hosts.auth.CurrentFence(t.Context(), "local")
	if err != nil || fence == nil {
		t.Fatal("the local host has no fence", err)
	}
	session := c.hosts.sessions.LocalSession
	host.SetFence("local", *fence)
	host.SetBotSession("local", "w72-b", session)
	host.SetConnected(*fence, session, true)
	probe, err := c.hosts.auth.Fence(t.Context(), "local")
	if err != nil || probe == nil {
		t.Fatal(err)
	}
	if !c.hosts.tools.Publish(t.Context(), c.hosts.auth, "local", tools.HostTools{Tools: map[string]tools.ToolInfo{"claude": {Path: &bin}}}, *probe) {
		t.Fatal("the tools were not published")
	}
	c.phone.Poll, c.phoneHost.audioReady = 20*time.Millisecond, func() bool { return true }
	c.lcSend.peers.LocalTranscriptAllowed = func(_ context.Context, _ db.Bot, got string) bool { return got == filepath.Join(home, "session.jsonl") }
	c.phoneHost.env = voicecall.PhoneEnv(home, home+"/.claude-voice")
	c.phone.Dir = filepath.Join(t.TempDir(), "voice-call")
	if from != nil {
		c.phone.Dir = from.dir
		h.agents, h.envs, h.procs = from.agents, from.envs, from.procs
	} else {
		apibotExec(t, c, fmt.Sprintf(w72Seed, "claude"))
		apibotExec(t, c, "DELETE FROM messages; DELETE FROM turns; UPDATE projects SET path='"+home+"/work'")
		apibotExec(t, c, "UPDATE bots SET model='opus', effort='high', auto_approve=1, identity='cc1' WHERE id='w72-b'")
		apibotExec(t, c, "UPDATE runs SET herdr_session='"+string(session)+"', native_session_id='"+phoneSession+"', started_at='2026-12-12T00:00:00.000Z' WHERE id='w72-run'")
		h.agents["w72-pane"] = ports.HerdrAgentInfo{Name: "w72-agent", Kind: "claude", PaneID: "w72-pane", Status: "idle"}
	}
	if from != nil {
		c.phone.Load()
		for _, name := range []string{"adopt open intents", "reconcile local host"} {
			if err := recoverStep(t, c, name).run(ctx); err != nil {
				t.Fatal(name, err)
			}
		}
	}
	go c.phone.Run(ctx)
	if from != nil {
		c.run.reconcile.runner.AutostartAfterReconcile(ctx, "local", true)
	}
	return e
}

func (e *phoneEnv) snapshot() *phoneSnap {
	e.t.Helper()
	s := &phoneSnap{db: filepath.Join(e.t.TempDir(), "copy.db"), dir: filepath.Join(e.t.TempDir(), "voice-call")}
	file := ""
	if err := e.c.conn.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&file); err != nil {
		e.t.Error(err)
	}
	raw, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(10000)")
	if err != nil {
		e.t.Error(err)
		return s
	}
	defer raw.Close()
	if _, err := raw.Exec("VACUUM INTO '" + s.db + "'"); err != nil {
		e.t.Error(err)
	}
	if err := os.CopyFS(s.dir, os.DirFS(e.c.phone.Dir)); err != nil {
		e.t.Error(err)
	}
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	s.agents, s.envs, s.procs = maps.Clone(e.h.agents), maps.Clone(e.h.envs), maps.Clone(e.h.procs)
	return s
}

func (e *phoneEnv) mode() string {
	s, _ := e.c.phone.View("w72-b", nil)["mode"].(string)
	return s
}

func (e *phoneEnv) runs() string {
	return strings.Join(l3Rows(e.t, e.c, "SELECT id||' '||state||' '||COALESCE(native_session_id,'-') FROM runs ORDER BY rowid"), "; ")
}

func (e *phoneEnv) lastStart() phoneStart {
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	if len(e.h.starts) == 0 {
		return phoneStart{}
	}
	return e.h.starts[len(e.h.starts)-1]
}

func (e *phoneEnv) active() string {
	return strings.Join(l3Rows(e.t, e.c, "SELECT id FROM runs WHERE state IN ('starting','running','stopping')"), ",")
}

func (e *phoneEnv) wait(what string, ok func() bool) {
	e.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			e.t.Fatalf("%s: mode %s, runs %s, starts %+v, typed %q box %q, turns %v", what, e.mode(), e.runs(), e.h.starts, e.h.typed, e.h.box,
				l3Rows(e.t, e.c, "SELECT status||' '||delivery FROM turns"))
		}
	}
}

func (e *phoneEnv) normal(what string) {
	e.t.Helper()
	e.wait(what, func() bool {
		return e.mode() == voicecall.PhoneOff && len(l3Rows(e.t, e.c, "SELECT id FROM runs WHERE state='running'")) == 1
	})
	if _, err := os.Stat(filepath.Join(e.c.phone.Dir, "phone.json")); !os.IsNotExist(err) {
		e.t.Fatalf("%s: the record is still there: %v", what, err)
	}
	if run := e.active(); run == "w72-run" && len(e.h.starts) == 0 {
		return
	}
	e.h.mu.Lock()
	for pane := range e.h.procs {
		if (phoneStart{env: e.h.envs[pane]}).phone() {
			e.t.Errorf("%s: a phone run is still alive in %s", what, pane)
		}
	}
	e.h.mu.Unlock()
	start := e.lastStart()
	args := " " + strings.Join(start.args, " ") + " "
	for _, want := range []string{" --resume " + phoneSession + " ", " --model opus ", " --effort high ", "--dangerously-skip-permissions"} {
		if !strings.Contains(args, want) {
			e.t.Fatalf("%s: args %q lack %q", what, args, want)
		}
	}
	if start.phone() || strings.Contains(args, "--permission-mode manual") || start.env["CLAUDE_CONFIG_DIR"] != e.home+"/.claude-cc1" {
		e.t.Fatalf("%s: phone settings are left over: %q %v", what, args, start.env)
	}
}

func (e *phoneEnv) enter() string {
	e.t.Helper()
	run, no := e.c.phone.Enter(context.Background(), "w72-b", 0)
	if no != nil {
		e.t.Fatalf("%+v; runs %s", *no, e.runs())
	}
	start := e.lastStart()
	args := " " + strings.Join(start.args, " ") + " "
	if !start.phone() || !strings.Contains(args, " --resume "+phoneSession+" ") || !strings.Contains(args, " --permission-mode manual ") || strings.Contains(args, "--dangerously-skip-permissions") {
		e.t.Fatalf("the phone run started with %q %v", args, start.env)
	}
	e.idle()
	return run
}

func (e *phoneEnv) hook(payload map[string]any) {
	e.t.Helper()
	if err := e.c.lcObs.hooks.ProcessFor(context.Background(), hookrecv.HookBody{BotID: "w72-b", Provider: "claude", Payload: payload}, nil); err != nil {
		e.t.Fatal(err)
	}
}

func (e *phoneEnv) idle() {
	apibotExec(e.t, e.c, "UPDATE runs SET agent_status='idle' WHERE state='running'")
	e.hook(map[string]any{"hook_event_name": "SessionStart", "source": "resume", "session_id": phoneSession})
}

func TestPhoneModeOnTheRealWiringDeliversAQueuedMessageOnceAfterTheReturn(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	run := e.enter()
	if e.active() != run || e.mode() != voicecall.PhoneOn {
		t.Fatal(e.mode(), e.runs())
	}
	w := e.send(http.MethodPost, "/api/bots/w72-b/prompt", `{"text":"after the call please","queue_if_busy":true}`)
	if w.Code/100 != 2 || e.json(w)["delivery"] != "queued" {
		t.Fatal(w.Code, w.Body)
	}
	e.c.lcSend.send.Queue.ScheduleFlushQueued("w72-b")
	time.Sleep(300 * time.Millisecond)
	if e.h.read("", "").Text != turboRule+"\n❯ \n"+turboRule+"\n"+phoneBypassRow {
		t.Fatalf("typed during the call: %q %q", e.h.typed, e.h.box)
	}
	e.c.phone.Exit("w72-b")
	e.normal("after the call")
	log := filepath.Join(e.home, "session.jsonl")
	if err := os.WriteFile(log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	e.h.log = log
	e.h.mu.Unlock()
	apibotExec(t, e.c, "UPDATE runs SET transcript_path='"+log+"' WHERE state='running'")
	e.idle()
	e.c.lcSend.send.Queue.ScheduleFlushQueued("w72-b")
	sent := func() (n int) {
		e.h.mu.Lock()
		defer e.h.mu.Unlock()
		for _, line := range e.h.typed {
			n += strings.Count(line, "after the call please")
		}
		return n
	}
	e.wait("the queued message", func() bool { return sent() == 1 })
	e.wait("the proof of delivery", func() bool {
		return e.count("SELECT COUNT(*) FROM turns WHERE status='in_flight' AND delivery='ok'") == 1
	})
	e.c.lcSend.send.Queue.ScheduleFlushQueued("w72-b")
	time.Sleep(300 * time.Millisecond)
	if sent() != 1 || e.count("SELECT COUNT(*) FROM turns WHERE status='queued'") != 0 {
		t.Fatalf("sent %d times: %q", sent(), e.h.typed)
	}
}

func TestADaemonRebuiltAtAnyStepOfPhoneModeEndsOnTheOriginalSession(t *testing.T) {
	home := phoneHome(t)
	e := phoneCore(t, home, nil)
	snaps := map[string]*phoneSnap{}
	var order []string
	take := func(name string) {
		if snaps[name] == nil {
			snaps[name], order = e.snapshot(), append(order, name)
		}
	}
	e.h.at = func(event string) {
		_, err := os.Stat(filepath.Join(e.c.phone.Dir, "phone.json"))
		switch leaving := e.mode() == voicecall.PhoneReturning; {
		case err != nil:
		case event == "composer read" && !leaving:
			take("record written")
		case event == "session for bot" && e.active() == "" && !leaving:
			take("old run stopped")
		case event == "phone run starting":
			take("phone run starting")
		case event == "agent launched" && !leaving:
			take("phone run launched")
		case event == "session for bot" && e.active() == "" && leaving:
			take("return stopped the phone run")
		case event == "normal run starting":
			take("normal run starting")
		}
	}
	e.enter()
	take("phone run started")
	e.c.phone.Exit("w72-b")
	e.normal("without a restart")
	e.stop()
	want := []string{"record written", "old run stopped", "phone run starting", "phone run launched", "phone run started", "return stopped the phone run", "normal run starting"}
	if !slices.Equal(order, want) {
		t.Fatalf("steps seen %q, want %q", order, want)
	}
	for _, name := range want {
		t.Run(name, func(t *testing.T) {
			next := phoneCore(t, home, snaps[name])
			next.normal(name)
			if name == "record written" && next.active() != "w72-run" {
				t.Fatalf("a bot that was never stopped was moved: %s", next.runs())
			}
		})
	}
}

func TestAnExpiredRestartIntentDoesNotLeaveABotDownAfterACall(t *testing.T) {
	home := phoneHome(t)
	e := phoneCore(t, home, nil)
	var snap *phoneSnap
	e.enter()
	e.h.at = func(event string) {
		if snap == nil && event == "session for bot" && e.active() == "" {
			snap = e.snapshot()
		}
	}
	e.c.phone.Exit("w72-b")
	e.normal("without a restart")
	e.stop()
	raw, err := sql.Open("sqlite", "file:"+snap.db)
	if err != nil {
		t.Fatal(err)
	}
	res, err := raw.Exec("UPDATE intents SET status='abandoned' WHERE status IN ('pending','running')")
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("%d open restart intents at the stop", n)
	}
	raw.Close()
	phoneCore(t, home, snap).normal("the intent is gone")
}

func TestAPhoneLaunchThatFailsBringsTheBotBack(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	e.h.fail = func(s phoneStart) error {
		if s.phone() {
			return fmt.Errorf("agent.start refused")
		}
		return nil
	}
	if _, no := e.c.phone.Enter(context.Background(), "w72-b", 0); no == nil || no.Reason != voicecall.EndSwitchFailed {
		t.Fatalf("%+v", no)
	}
	if got := l3Rows(t, e.c, "SELECT state FROM runs ORDER BY rowid"); len(got) < 2 || got[0] != "exited" || got[1] != "exited" {
		t.Fatalf("a failed start left %v", got)
	}
	e.normal("the failed launch")
}

func TestTheMoveRuleOfAnAcceptEditsBotIsGoneOnlyDuringTheCall(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	apibotExec(t, e.c, `UPDATE bots SET args_json='["--permission-mode","acceptEdits","--verbose"]' WHERE id='w72-b'`)
	e.h.mu.Lock()
	e.h.footer = "  ⏵⏵ accept edits on (shift+tab to cycle)\n"
	e.h.mu.Unlock()
	settings := func() string {
		args := e.lastStart().args
		raw, err := os.ReadFile(args[slices.Index(args, "--settings")+1])
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	e.enter()
	if got := settings(); strings.Contains(got, "Bash(mv") || strings.Contains(got, `"allow"`) {
		t.Fatalf("a call could move files without a question: %s", got)
	}
	if args := e.lastStart().args; !slices.Contains(args, "--verbose") || slices.Contains(args, "acceptEdits") {
		t.Fatal(args)
	}
	e.c.phone.Exit("w72-b")
	e.wait("the return", func() bool {
		return e.mode() == voicecall.PhoneOff && len(l3Rows(t, e.c, "SELECT id FROM runs WHERE state='running'")) == 1
	})
	if got := settings(); !strings.Contains(got, "Bash(mv *)") || !slices.Contains(e.lastStart().args, "acceptEdits") {
		t.Fatalf("after the call: %v %s", e.lastStart().args, got)
	}
}

func TestTheModeBeforeTheCallComesBackAfterAHangUpACrashAndARestart(t *testing.T) {
	const plan, auto = "  ⏸ plan mode on (shift+tab to cycle)\n", "  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	back := func(t *testing.T, e *phoneEnv) {
		t.Helper()
		e.wait("the return", func() bool {
			return e.mode() == voicecall.PhoneOff && len(l3Rows(t, e.c, "SELECT id FROM runs WHERE state='running'")) == 1
		})
		start := e.lastStart()
		args := " " + strings.Join(start.args, " ") + " "
		if start.phone() || !strings.Contains(args, " --permission-mode plan ") || strings.Contains(args, " auto ") || strings.Contains(args, " acceptEdits ") || strings.Contains(args, " manual ") || strings.Contains(args, " --dangerously-skip-permissions ") {
			t.Fatalf("the bot came back with %q", args)
		}
	}
	const edits = "  ⏵⏵ accept edits on (shift+tab to cycle)\n"
	for _, how := range []string{"hang up", "hang up in accept edits", "the phone run died", "daemon restart"} {
		t.Run(how, func(t *testing.T) {
			home := phoneHome(t)
			e := phoneCore(t, home, nil)
			footer := func(s string) { e.h.mu.Lock(); e.h.footer = s; e.h.mu.Unlock() }
			footer(plan)
			run := e.enter()
			footer(auto)
			if how == "hang up in accept edits" {
				footer(edits)
			}
			switch how {
			case "daemon restart":
				snap := e.snapshot()
				e.stop()
				e = phoneCore(t, home, snap)
			case "the phone run died":
				apibotExec(t, e.c, "UPDATE runs SET state='exited' WHERE id='"+run+"'")
				e.c.phone.Exit("w72-b")
			default:
				e.c.phone.Exit("w72-b")
			}
			back(t, e)
		})
	}
}

func TestTheOwnModeSurvivesAStopUntilAMessageRecordsItAgain(t *testing.T) {
	for _, how := range []string{"stop", "stop and daemon restart", "daemon restart before the stop is noticed", "a new conversation in the call, then stop"} {
		t.Run(how, func(t *testing.T) {
			home := phoneHome(t)
			e := phoneCore(t, home, nil)
			e.h.mu.Lock()
			e.h.footer = "  ⏸ plan mode on (shift+tab to cycle)\n"
			e.h.mu.Unlock()
			run := e.enter()
			restart := func() {
				snap := e.snapshot()
				e.stop()
				e = phoneCore(t, home, snap)
			}
			if strings.HasPrefix(how, "a new conversation") {
				apibotExec(t, e.c, "UPDATE runs SET native_session_id='sid-new', state='stopped', ended_at='2099-01-01T00:00:00Z' WHERE id='"+run+"'")
				e.c.phone.Exit("w72-b")
			} else if how == "daemon restart before the stop is noticed" {
				apibotExec(t, e.c, "UPDATE runs SET state='stopped', ended_at='2099-01-01T00:00:00Z' WHERE id='"+run+"'")
				restart()
			} else {
				if _, err := e.c.lcRun.stop.StopBot(t.Context(), "w72-b"); err != nil {
					t.Fatal(err)
				}
				e.c.phone.Exit("w72-b")
			}
			e.wait("the end of phone mode", func() bool { return e.mode() == voicecall.PhoneOff })
			if how == "stop and daemon restart" {
				restart()
			}
			if e.active() != "" {
				t.Fatal("a stopped bot came back by itself", e.runs())
			}
			start := func() string {
				t.Helper()
				if _, err := e.c.lcRun.start.StartBotWith(t.Context(), "w72-b", ports.StartOpts{ResumeNative: true}); err != nil {
					t.Fatal(err)
				}
				return " " + strings.Join(e.lastStart().args, " ") + " "
			}
			session := phoneSession
			if strings.HasPrefix(how, "a new conversation") {
				session = "sid-new"
			}
			for _, when := range []string{"the first start", "the start after a crash without a message"} {
				if args := start(); !strings.Contains(args, " --permission-mode plan ") || !strings.Contains(args, " --resume "+session+" ") {
					t.Fatalf("%s: %q", when, args)
				}
				apibotExec(t, e.c, "UPDATE runs SET native_session_id='"+session+"', state='exited' WHERE id='"+e.active()+"'")
			}
			start()
			now := e.active()
			apibotExec(t, e.c, "UPDATE runs SET native_session_id='"+session+"' WHERE id='"+now+"'")
			apibotExec(t, e.c, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at,claude_submit_event_id) SELECT 'said',id,'"+now+"','web','completed','ok','2099-01-01T00:00:00Z','ev' FROM conversations WHERE bot_id='w72-b' LIMIT 1")
			apibotExec(t, e.c, "UPDATE runs SET state='exited' WHERE id='"+now+"'")
			if args := start(); strings.Contains(args, "--permission-mode") {
				t.Fatalf("the mode the user may have changed since is overruled: %q", args)
			}
		})
	}
}

func TestOnlyTheAgreedBackgroundJobsAreStoppedForACall(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	e.h.footer = "  ⏵⏵ bypass permissions on (shift+tab to cycle) · 2 shells\n"
	for _, agreed := range []uint32{0, 1} {
		if _, no := e.c.phone.Enter(context.Background(), "w72-b", agreed); no == nil || no.Reason != voicecall.RefuseBackgroundJobs || no.Detail != "2" {
			t.Fatalf("agreed to %d: %+v", agreed, no)
		}
		if e.active() != "w72-run" || len(e.h.starts) != 0 || e.mode() != voicecall.PhoneOff {
			t.Fatalf("a refused dial changed the bot: %s %s", e.runs(), e.mode())
		}
	}
	apibotExec(t, e.c, "UPDATE runs SET agent_status='working' WHERE id='w72-run'")
	if _, no := e.c.phone.Enter(context.Background(), "w72-b", 2); no == nil || no.Reason != voicecall.RefuseWorking {
		t.Fatalf("a bot in the middle of a turn: %+v", no)
	}
	apibotExec(t, e.c, "UPDATE runs SET agent_status='idle' WHERE id='w72-run'")
	run, no := e.c.phone.Enter(context.Background(), "w72-b", 2)
	if no != nil || run == "w72-run" || !e.lastStart().phone() {
		t.Fatalf("%s %+v", run, no)
	}
	e.h.mu.Lock()
	e.h.footer = phoneBypassRow
	e.h.mu.Unlock()
	e.c.phone.Exit("w72-b")
	e.normal("the call")
}

func TestAPhoneRunNeverWritesQuotaOrLimitsForTheBotsOwnLogin(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	say := func(used int) {
		t.Helper()
		e.hook(map[string]any{
			"hook_event_name": "StatusLine", "status_line": "x", "session_id": phoneSession,
			"rate_limits": map[string]any{"five_hour": map[string]any{"used_percentage": float64(used), "resets_at": float64(time.Now().Add(time.Hour).Unix())}},
		})
	}
	quota := func() string {
		q, ok := e.c.run.quotaStore.Get("claude:cc1")
		if q.FiveHour == nil {
			return fmt.Sprint(ok)
		}
		return fmt.Sprint(ok, *q.FiveHour)
	}
	say(11)
	before := quota()
	if !strings.HasPrefix(before, "true") {
		t.Fatalf("a normal run's reading was not stored: %s", before)
	}
	e.enter()
	say(99)
	bot, run := turboRow(t, e.w72Env)
	if err := e.c.lcErr.marks.MarkClaudeLimitHit(t.Context(), bot, "You've hit your session limit · resets 3pm"); err != nil {
		t.Fatal(err)
	}
	if q, _ := e.c.run.quotaStore.Get("claude:cc1"); quota() != before || q.LimitHit != nil {
		t.Fatalf("the phone run wrote to cc1: %s, was %s, limit %+v", quota(), before, q.LimitHit)
	}
	if run.StatusLine == nil {
		t.Fatal("the bot's own status line stopped updating")
	}
	e.c.phone.Exit("w72-b")
	e.normal("after the call")
	say(12)
	if quota() == before {
		t.Fatal("readings did not resume after the call")
	}
}

func TestASignedOutVoiceLoginAsksForALogin(t *testing.T) {
	home := phoneHome(t)
	e := phoneCore(t, home, nil)
	voice := filepath.Join(home, ".claude-voice/.credentials.json")
	write := func(body string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(voice, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(voice, at, at); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(-time.Hour)
	write("expired", at)
	if no := e.c.phoneHost.CheckLogin(t.Context(), "w72-b"); no == nil || no.Reason != voicecall.RefuseLoginMissing {
		t.Fatalf("%+v", no)
	}
	if no := e.c.phoneHost.notReady(); no == nil || no.Reason != voicecall.RefuseLoginMissing {
		t.Fatalf("%+v", no)
	}
	write("voice", at)
	if no := e.c.phoneHost.CheckLogin(t.Context(), "w72-b"); no != nil {
		t.Fatalf("one bad answer blocks calls for good: %+v", no)
	}
	write("own", at)
	if no := e.c.phoneHost.CheckLogin(t.Context(), "w72-b"); no != nil && no.Reason != voicecall.RefuseLoginUnusable {
		t.Fatalf("%+v", no)
	}
	if no := e.c.phoneHost.notReady(); no != nil {
		t.Fatalf("an unusable answer was remembered: %+v", no)
	}
}
