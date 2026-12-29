//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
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
	phoneSession  = "11111111-2222-4333-8444-555555555555"
	phoneConfig   = "[[identities]]\nname = \"cc1\"\nkind = \"claude\"\n[identities.env]\nCLAUDE_CONFIG_DIR = \"%s/.claude-cc1\"\n"
	phoneClaude   = "#!/bin/sh\necho '{\"loggedIn\":true}'\n"
	callFooterRow = "  ✔ Call · listening · ctrl+x m to mute · ctrl+x h to hang up\n"
)

type phoneStart struct {
	args []string
	env  map[string]string
}

type phoneHerdr struct {
	*portstest.FakeHerdrPort
	t *testing.T

	mu      sync.Mutex
	agents  map[string]ports.HerdrAgentInfo
	envs    map[string]map[string]string
	procs   map[string]int64
	starts  []phoneStart
	typed   []string
	box     string
	footer  string
	answers bool
	log     string
	fail    func(phoneStart) error
	at      func(event string)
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
	h.event("run starting")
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
	if slices.Equal(keys, []string{"ctrl+x", "h"}) {
		h.footer = strings.Replace(h.footer, callFooterRow, "", 1)
	}
	if h.box == "/voice call" && slices.Equal(keys, []string{"Enter"}) && h.answers {
		h.typed, h.box, h.footer = append(h.typed, h.box), "", h.footer+callFooterRow
		return nil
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
		".claude/.credentials.json": "own", ".claude-cc1/.credentials.json": "own",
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

func phoneCore(t *testing.T, home string, _ any) *phoneEnv {
	t.Helper()
	h := &phoneHerdr{FakeHerdrPort: portstest.NewFakeHerdrPort(portstest.NewCallLog()), t: t, envs: map[string]map[string]string{}, procs: map[string]int64{}, agents: map[string]ports.HerdrAgentInfo{}}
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
	saved := domains
	at := slices.IndexFunc(saved, func(d domain) bool { return d.name == "hosts" })
	before := domain{"phone ports", func(c *core) error {
		c.rt.HerdrPort = h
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
	c.callHost.ready = func() bool { return true }
	c.lcSend.peers.LocalTranscriptAllowed = func(_ context.Context, _ db.Bot, got string) bool { return got == filepath.Join(home, "session.jsonl") }
	apibotExec(t, c, fmt.Sprintf(w72Seed, "claude"))
	apibotExec(t, c, "DELETE FROM messages; DELETE FROM turns; UPDATE projects SET path='"+home+"/work'")
	apibotExec(t, c, "UPDATE bots SET model='opus', effort='high', auto_approve=1, identity='cc1' WHERE id='w72-b'")
	apibotExec(t, c, "UPDATE runs SET herdr_session='"+string(session)+"', native_session_id='"+phoneSession+"', started_at='2026-12-12T00:00:00.000Z' WHERE id='w72-run'")
	h.agents["w72-pane"] = ports.HerdrAgentInfo{Name: "w72-agent", Kind: "claude", PaneID: "w72-pane", Status: "idle"}
	_ = ctx
	return e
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
			e.t.Fatalf("%s: runs %s, starts %+v, typed %q box %q, turns %v", what, e.runs(), e.h.starts, e.h.typed, e.h.box,
				l3Rows(e.t, e.c, "SELECT status||' '||delivery FROM turns"))
		}
	}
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

type callAudio struct {
	mu   sync.Mutex
	pids []int
	open int
}

type callDevice struct {
	a    *callAudio
	done chan struct{}
	once sync.Once
}

func (a *callAudio) Ready(string) bool { return true }

func (a *callAudio) Open(_ context.Context, _ voicecall.Owner, pid int) (voicecall.Device, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pids, a.open = append(a.pids, pid), a.open+1
	return &callDevice{a: a, done: make(chan struct{})}, nil
}

func (d *callDevice) WriteMic([]byte) error { return nil }

func (d *callDevice) ReadSpeaker([]byte) error {
	select {
	case <-d.done:
		return errors.New("closed")
	case <-time.After(20 * time.Millisecond):
		return nil
	}
}

func (d *callDevice) InUse(context.Context) (bool, error) { return true, nil }

func (d *callDevice) Done() <-chan struct{} { return d.done }

func (d *callDevice) Close() {
	d.once.Do(func() {
		close(d.done)
		d.a.mu.Lock()
		d.a.open--
		d.a.mu.Unlock()
	})
}

func (e *phoneEnv) calls() (*voicecall.Service, *callAudio) {
	a := &callAudio{}
	e.h.mu.Lock()
	e.h.answers = true
	e.h.mu.Unlock()
	timing := voicecall.DefaultTiming()
	timing.Poll, timing.Settle, timing.Ready, timing.Start = 10*time.Millisecond, time.Millisecond, 200*time.Millisecond, 20*time.Second
	return &voicecall.Service{Bots: voiceCallBots{e.c}, Audio: a, NewID: db.NewULID, Timing: timing}, a
}

func (e *phoneEnv) process(env ...string) int {
	e.t.Helper()
	cmd := exec.Command("sleep", "300")
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	e.h.mu.Lock()
	e.h.procs["w72-pane"] = int64(cmd.Process.Pid)
	e.h.mu.Unlock()
	return cmd.Process.Pid
}

func (e *phoneEnv) dial(s *voicecall.Service) (state string, end voicecall.Ended) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, link, no := s.Start(ctx, "w72-b")
	for end := time.Now().Add(30 * time.Second); no != nil && no.Reason == voicecall.RefuseBusy && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		_, link, no = s.Start(ctx, "w72-b")
	}
	if no != nil {
		return "", voicecall.NewEnded(no.Reason, no.Detail)
	}
	limit := time.After(30 * time.Second)
	for {
		select {
		case ev := <-link.Events:
			if v, ok := ev.(voicecall.View); ok && v.State == voicecall.StateListening {
				return v.State, voicecall.Ended{}
			}
		case <-link.Closed:
			return "", link.Final()
		case <-limit:
			e.t.Fatal("the call neither began nor ended")
		}
	}
}

func (e *phoneEnv) hangUp(s *voicecall.Service) {
	e.t.Helper()
	s.HangUp("w72-b")
	s.Shutdown(5 * time.Second)
}

func TestACallIsTypedIntoTheSessionThatIsAlreadyRunning(t *testing.T) {
	for name, footer := range map[string]string{
		"background jobs in bypass mode":    "  ⏵⏵ bypass permissions on (shift+tab to cycle) · 2 shells\n",
		"auto mode in the middle of a turn": "  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt\n",
		"manual mode":                       "  ⏸ manual mode on · ? for shortcuts\n",
	} {
		t.Run(name, func(t *testing.T) {
			e := phoneCore(t, phoneHome(t), nil)
			e.h.footer = footer
			if strings.Contains(footer, "esc to interrupt") {
				apibotExec(t, e.c, "UPDATE runs SET agent_status='working' WHERE id='w72-run'")
			}
			pid := e.process(voicecall.EnvAudio + "=" + e.c.callHost.conf)
			s, audio := e.calls()
			if state, end := e.dial(s); state != voicecall.StateListening {
				t.Fatalf("%+v", end)
			}
			if !slices.Equal(e.sentLines(), []string{"/voice call"}) || len(e.h.starts) != 0 || e.active() != "w72-run" {
				t.Fatalf("typed %q, starts %d, runs %s", e.sentLines(), len(e.h.starts), e.runs())
			}
			if !slices.Equal(audio.pids, []int{pid}) {
				t.Fatalf("the audio was opened for %v, the bot's Claude Code is %d", audio.pids, pid)
			}
			e.hangUp(s)
			e.h.mu.Lock()
			left := e.h.footer
			e.h.mu.Unlock()
			if left != footer || audio.open != 0 || len(e.h.starts) != 0 || e.active() != "w72-run" {
				t.Fatalf("after the call: footer %q, audio open %d, starts %d, runs %s", left, audio.open, len(e.h.starts), e.runs())
			}
		})
	}
}

func TestABotStartedBeforeCallsExistedNeedsOneRestartAndIsNeverRestartedForIt(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	e.process("HOME=" + e.home)
	s, audio := e.calls()
	if _, end := e.dial(s); end.Reason != voicecall.RefuseRestart {
		t.Fatalf("%+v", end)
	}
	if len(e.sentLines()) != 0 || len(e.h.starts) != 0 || e.active() != "w72-run" || len(audio.pids) != 0 {
		t.Fatalf("a refused call touched the bot: typed %q, starts %d, runs %s", e.sentLines(), len(e.h.starts), e.runs())
	}
	if _, err := e.c.lcRun.start.RestartBotWith(context.Background(), "w72-b", ports.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	start := e.lastStart()
	if len(e.h.starts) != 1 || start.env[voicecall.EnvAudio] != e.c.callHost.conf {
		t.Fatalf("an ordinary start did not carry the call audio: %v", start.env)
	}
	for k := range start.env {
		if strings.Contains(k, "SECURESTORAGE") {
			t.Fatalf("a start carries another login: %v", start.env)
		}
	}
	if args := strings.Join(start.args, " "); strings.Contains(args, "--permission-mode manual") || !strings.Contains(args, "--dangerously-skip-permissions") {
		t.Fatalf("the permission mode was changed for calls: %s", args)
	}
	e.idle()
	if state, end := e.dial(s); state != voicecall.StateListening {
		t.Fatalf("after the restart: %+v", end)
	}
	e.hangUp(s)
	if len(e.h.starts) != 1 {
		t.Fatalf("the call restarted the bot: %d starts", len(e.h.starts))
	}
}

func TestADraftOrAQuestionOnTheScreenRefusesTheCallAndIsLeftAlone(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	e.process(voicecall.EnvAudio + "=" + e.c.callHost.conf)
	s, _ := e.calls()
	e.h.mu.Lock()
	e.h.box = "half a thought"
	e.h.mu.Unlock()
	if _, end := e.dial(s); end.Reason != voicecall.RefuseDraft {
		t.Fatalf("a draft: %+v", end)
	}
	e.h.mu.Lock()
	box := e.h.box
	e.h.box = ""
	e.h.mu.Unlock()
	if box != "half a thought" || len(e.sentLines()) != 0 {
		t.Fatalf("the draft became %q, typed %q", box, e.sentLines())
	}
	apibotExec(t, e.c, "UPDATE runs SET agent_status='blocked' WHERE id='w72-run'")
	if _, end := e.dial(s); end.Reason != voicecall.RefuseDialog || len(e.sentLines()) != 0 {
		t.Fatalf("a permission question: %+v, typed %q", end, e.sentLines())
	}
	e.h.mu.Lock()
	keys := len(e.h.typed)
	e.h.mu.Unlock()
	if keys != 0 || len(e.h.starts) != 0 {
		t.Fatal("a refused call sent keys or restarted the bot")
	}
}

func TestOnlyALocalClaudeBotOfItsOwnIsGivenTheCallAudio(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	h := e.c.callHost
	parent, api := "p", `{"ANTHROPIC_BASE_URL":"http://x"}`
	base := db.Bot{ID: "b", Kind: "claude", ManagedBy: "user"}
	for name, c := range map[string]struct {
		edit func(b *db.Bot)
		host string
		want bool
	}{
		"a local claude bot":      {func(*db.Bot) {}, "local", true},
		"a bot on another host":   {func(*db.Bot) {}, "m4p", false},
		"another kind":            {func(b *db.Bot) { b.Kind = "codex" }, "local", false},
		"a child":                 {func(b *db.Bot) { b.ParentBotID = &parent }, "local", false},
		"a bot on an API key":     {func(b *db.Bot) { b.EnvJSON = api }, "local", false},
		"a bot with its own ALSA": {func(b *db.Bot) { b.EnvJSON = `{"ALSA_CONFIG_PATH":"/x"}` }, "local", false},
	} {
		bot := base
		c.edit(&bot)
		env := h.launchEnv(bot, c.host)
		if got := env[voicecall.EnvAudio] == h.conf && len(env) == 1; got != c.want && voicecall.Embedded() {
			t.Errorf("%s: %v", name, env)
		}
	}
	if processHas("A=1\x00ALSA_CONFIG_PATH=/other\x00", voicecall.EnvAudio, "/conf") || !processHas("A=1\x00ALSA_CONFIG_PATH=/conf\x00", voicecall.EnvAudio, "/conf") || processHas("A=1\x00", voicecall.EnvAudio, "/conf") {
		t.Error("the process environment was misread")
	}
}

func TestARecordOfTheRemovedPhoneModeRestartsThatBotExactlyOnce(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	dir := filepath.Dir(e.c.callHost.conf)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "phone.json")
	if err := os.WriteFile(record, []byte(`{"bot_id":"w72-b","from_run":"old","run":"w72-run","session":"`+phoneSession+`","switched":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	e.h.envs["w72-pane"] = map[string]string{"CLAUDE_SECURESTORAGE_CONFIG_DIR": e.home + "/.claude-voice"}
	e.h.mu.Unlock()
	legacy := voicecall.NewLegacy(filepath.Dir(dir), e.c.callHost)
	legacy.Poll = 10 * time.Millisecond
	for range 2 {
		legacy.Restore(context.Background())
		e.wait("the restart to settle", func() bool { return !e.c.lcRun.start.InProgress("w72-b") })
	}
	start := e.lastStart()
	args := " " + strings.Join(start.args, " ") + " "
	if len(e.h.starts) != 1 || !strings.Contains(args, " --resume "+phoneSession+" ") || start.env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] != "" {
		t.Fatalf("%d starts, last %q %v", len(e.h.starts), args, start.env)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("the record is still there: %v", err)
	}
	if e.active() == "w72-run" || e.active() == "" {
		t.Fatalf("runs %s", e.runs())
	}
	if _, err := os.Stat(e.home + "/.claude-voice"); !os.IsNotExist(err) {
		t.Fatal("the old voice login folder was touched")
	}
}
