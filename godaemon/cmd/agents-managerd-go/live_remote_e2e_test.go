//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type fakeRemoteAgent struct {
	WorkspaceID string
	TabID       string
	PaneID      string
	Name        string
	Kind        string
	Status      string
	Env         map[string]string
}

type fakeRemoteHerdrState struct {
	mu         sync.Mutex
	nextID     int
	workspaces map[string]map[string]any
	panes      map[string]map[string]any
	agents     map[string]*fakeRemoteAgent
	closed     []string
	paneEnv    map[string]map[string]string
	composer   map[string]string
	onPrompt   func(agent *fakeRemoteAgent, text string)
}

func newFakeRemoteHerdrState(lab *remotelab.Lab, onPrompt func(agent *fakeRemoteAgent, text string)) *fakeRemoteHerdrState {
	s := &fakeRemoteHerdrState{
		workspaces: map[string]map[string]any{},
		panes:      map[string]map[string]any{},
		agents:     map[string]*fakeRemoteAgent{},
		paneEnv:    map[string]map[string]string{},
		composer:   map[string]string{},
		onPrompt:   onPrompt,
	}
	s.register(lab.Herdr)
	return s
}

func (s *fakeRemoteHerdrState) agentJSON(a *fakeRemoteAgent) map[string]any {
	return map[string]any{
		"name":              a.Name,
		"agent":             a.Kind,
		"agent_status":      a.Status,
		"workspace_id":      a.WorkspaceID,
		"tab_id":            a.TabID,
		"pane_id":           a.PaneID,
		"interactive_ready": true,
		"launch_pending":    false,
		"state_change_seq":  1,
		"revision":          1,
	}
}

func (s *fakeRemoteHerdrState) findAgentLocked(target string) *fakeRemoteAgent {
	if a, ok := s.agents[target]; ok {
		return a
	}
	for _, a := range s.agents {
		if a.Name == target {
			return a
		}
	}
	return nil
}

func (s *fakeRemoteHerdrState) register(h *remotelab.FakeHerdr) {
	h.Handle("session.snapshot", func(map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		ws := make([]map[string]any, 0, len(s.workspaces))
		for _, w := range s.workspaces {
			ws = append(ws, w)
		}
		ps := make([]map[string]any, 0, len(s.panes))
		for _, p := range s.panes {
			ps = append(ps, p)
		}
		return map[string]any{"snapshot": map[string]any{"workspaces": ws, "panes": ps}}, "", ""
	})
	h.Handle("workspace.get", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		id, _ := p["workspace_id"].(string)
		w, ok := s.workspaces[id]
		if !ok {
			return nil, "workspace_not_found", id
		}
		return map[string]any{"workspace": w}, "", ""
	})
	h.Handle("tab.create", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.nextID++
		pid := fmt.Sprintf("pane-%d", s.nextID)
		pane := map[string]any{"pane_id": pid, "workspace_id": p["workspace_id"], "tab_id": fmt.Sprintf("tab-%d", s.nextID), "revision": 1}
		s.panes[pid] = pane
		s.paneEnv[pid] = envOf(p["env"])
		return map[string]any{"root_pane": pane}, "", ""
	})
	h.Handle("workspace.list", func(map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		ws := make([]map[string]any, 0, len(s.workspaces))
		for _, w := range s.workspaces {
			ws = append(ws, w)
		}
		return map[string]any{"workspaces": ws}, "", ""
	})
	h.Handle("workspace.create", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.nextID++
		wsID := fmt.Sprintf("ws-%d", s.nextID)
		tabID := fmt.Sprintf("tab-%d", s.nextID)
		paneID := fmt.Sprintf("pane-%d", s.nextID)
		label, _ := p["label"].(string)
		w := map[string]any{"workspace_id": wsID, "label": label, "pane_count": 1}
		pane := map[string]any{"pane_id": paneID, "workspace_id": wsID, "tab_id": tabID, "revision": 1}
		s.workspaces[wsID] = w
		s.panes[paneID] = pane
		s.paneEnv[paneID] = envOf(p["env"])
		return map[string]any{"workspace": w, "root_pane": pane}, "", ""
	})
	h.Handle("workspace.close", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		wsID, _ := p["workspace_id"].(string)
		delete(s.workspaces, wsID)
		for pid, pane := range s.panes {
			if pane["workspace_id"] == wsID {
				delete(s.panes, pid)
				delete(s.agents, pid)
			}
		}
		return map[string]any{}, "", ""
	})
	h.Handle("pane.list", func(map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		ps := make([]map[string]any, 0, len(s.panes))
		for _, pane := range s.panes {
			ps = append(ps, pane)
		}
		return map[string]any{"panes": ps}, "", ""
	})
	h.Handle("pane.get", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		pid, _ := p["pane_id"].(string)
		pane, ok := s.panes[pid]
		if !ok {
			return nil, "pane_not_found", pid
		}
		return map[string]any{"pane": pane}, "", ""
	})
	h.Handle("pane.read", func(p map[string]any) (any, string, string) {
		pid, _ := p["pane_id"].(string)
		source, _ := p["source"].(string)
		format, _ := p["format"].(string)
		s.mu.Lock()
		text := claudeScreen(s.composer[pid])
		if a := s.agents[pid]; a != nil && a.Kind == "codex" {
			text = "• Done.\n\n\u001b[0m\u001b[1m\u001b[48;2;59;64;76m›\u001b[0m\u001b[48;2;59;64;76m \u001b[0m\u001b[2m\u001b[48;2;59;64;76mAsk Codex to do anything\u001b[0m\u001b[48;2;59;64;76m   \u001b[0m\n\n  gpt-5 · ~/project\n"
			if s.composer[pid] != "" {
				text = "› " + s.composer[pid] + "\n"
			}
		}
		s.mu.Unlock()
		return map[string]any{"read": map[string]any{"text": text, "pane_id": pid, "source": source, "format": format, "revision": 1, "truncated": false}}, "", ""
	})
	h.Handle("pane.process_info", func(map[string]any) (any, string, string) {
		return map[string]any{"processes": []any{}}, "", ""
	})
	h.Handle("pane.send_text", func(map[string]any) (any, string, string) { return map[string]any{}, "", "" })
	h.Handle("pane.send_text", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		pid, _ := p["pane_id"].(string)
		text, _ := p["text"].(string)
		var a *fakeRemoteAgent
		var submitted string
		if before, _, nl := strings.Cut(text, "\n"); nl {
			s.composer[pid] += before
			a, submitted = s.submitLocked(pid)
		} else {
			s.composer[pid] += text
		}
		cb := s.onPrompt
		s.mu.Unlock()
		if a != nil && cb != nil {
			cb(a, submitted)
		}
		return map[string]any{}, "", ""
	})
	h.Handle("pane.send_keys", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		pid, _ := p["pane_id"].(string)
		keys, _ := p["keys"].([]any)
		var a *fakeRemoteAgent
		var submitted string
		for _, k := range keys {
			if k == "Enter" {
				a, submitted = s.submitLocked(pid)
			}
		}
		cb := s.onPrompt
		s.mu.Unlock()
		if a != nil && cb != nil {
			cb(a, submitted)
		}
		return map[string]any{}, "", ""
	})
	h.Handle("pane.close", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		pid, _ := p["pane_id"].(string)
		delete(s.panes, pid)
		delete(s.agents, pid)
		s.closed = append(s.closed, pid)
		s.mu.Unlock()
		h.Emit("pane.exited", map[string]any{"pane_id": pid})
		return map[string]any{}, "", ""
	})
	h.Handle("tab.list", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		wsID, _ := p["workspace_id"].(string)
		var tabs []map[string]any
		seen := map[string]bool{}
		for _, pane := range s.panes {
			if wsID != "" && pane["workspace_id"] != wsID {
				continue
			}
			tid, _ := pane["tab_id"].(string)
			if tid == "" || seen[tid] {
				continue
			}
			seen[tid] = true
			tabs = append(tabs, map[string]any{"id": tid, "workspace_id": pane["workspace_id"], "label": "", "pane_count": 1})
		}
		return map[string]any{"tabs": tabs}, "", ""
	})
	h.Handle("tab.close", func(map[string]any) (any, string, string) { return map[string]any{"closed": true}, "", "" })
	h.Handle("agent.list", func(map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		out := make([]map[string]any, 0, len(s.agents))
		for _, a := range s.agents {
			out = append(out, s.agentJSON(a))
		}
		return map[string]any{"agents": out}, "", ""
	})
	h.Handle("agent.get", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		target, _ := p["target"].(string)
		a := s.findAgentLocked(target)
		if a == nil {
			return nil, "agent_not_found", target
		}
		return map[string]any{"agent": s.agentJSON(a)}, "", ""
	})
	h.Handle("agent.start", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.nextID++
		wsID, _ := p["workspace_id"].(string)
		if wsID == "" {
			wsID = fmt.Sprintf("ws-%d", s.nextID)
		}
		tabID := fmt.Sprintf("tab-%d", s.nextID)
		paneID, _ := p["pane_id"].(string)
		if paneID == "" {
			paneID = fmt.Sprintf("pane-%d", s.nextID)
		} else if existing, ok := s.panes[paneID]; ok {
			if tw, ok := existing["workspace_id"].(string); ok && tw != "" {
				wsID = tw
			}
			if tt, ok := existing["tab_id"].(string); ok && tt != "" {
				tabID = tt
			}
		}
		name, _ := p["name"].(string)
		kind, _ := p["kind"].(string)
		if kind == "" {
			kind = "claude"
		}
		env := map[string]string{}
		if rawEnv, ok := p["env"].(map[string]any); ok {
			for k, v := range rawEnv {
				if sv, ok := v.(string); ok {
					env[k] = sv
				}
			}
		}
		if _, ok := s.workspaces[wsID]; !ok {
			s.workspaces[wsID] = map[string]any{"workspace_id": wsID, "label": name, "pane_count": 1}
		}
		s.panes[paneID] = map[string]any{
			"pane_id": paneID, "workspace_id": wsID, "tab_id": tabID,
			"agent": kind, "agent_status": "idle", "revision": 1,
		}
		if len(env) == 0 {
			env = s.paneEnv[paneID]
		}
		a := &fakeRemoteAgent{
			WorkspaceID: wsID, TabID: tabID, PaneID: paneID,
			Name: name, Kind: kind, Status: "idle", Env: env,
		}
		s.agents[paneID] = a
		return map[string]any{"agent": s.agentJSON(a)}, "", ""
	})
	h.Handle("agent.wait", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		target, _ := p["target"].(string)
		a := s.findAgentLocked(target)
		if a == nil {
			return nil, "agent_not_found", target
		}
		return map[string]any{"agent": s.agentJSON(a)}, "", ""
	})
	h.Handle("agent.prompt", func(p map[string]any) (any, string, string) {
		s.mu.Lock()
		target, _ := p["target"].(string)
		text, _ := p["text"].(string)
		a := s.findAgentLocked(target)
		cb := s.onPrompt
		s.mu.Unlock()
		if a == nil {
			return nil, "agent_not_found", target
		}
		if cb != nil {
			cb(a, text)
		}
		return map[string]any{}, "", ""
	})
}

func doJSONReq(h http.Handler, method, target, token string, body any) *httptest.ResponseRecorder {
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			panic(err)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+target, bytes.NewReader(raw))
	req.Header.Set("X-AM-Token", token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func runRemoteStopHook(t *testing.T, labHome, hookScript, botID, hookToken, sessionID, transcriptPath, reply string, extraEnv map[string]string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"hook_event_name":        "Stop",
		"session_id":             sessionID,
		"transcript_path":        transcriptPath,
		"last_assistant_message": reply,
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", hookScript, "claude", botID, hookToken)
	cmd.Stdin = bytes.NewReader(payload)
	env := []string{
		"PATH=" + filepath.Join(labHome, "bin") + ":/usr/bin:/bin",
		"HOME=" + labHome,
		"AM_BOT_ID=" + botID,
		"AM_HOOK_TOKEN=" + hookToken,
	}
	for k, v := range extraEnv {
		if k == "PATH" || k == "HOME" {
			continue
		}
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("remote hook.sh failed: %v\n%s", err, string(out))
	}
}

func appendClaudeAssistantJSONL(t *testing.T, path, sessionID, uuid, msgID, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(map[string]any{
		"type":      "assistant",
		"uuid":      uuid,
		"sessionId": sessionID,
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"message": map[string]any{
			"role":    "assistant",
			"id":      msgID,
			"content": []map[string]any{{"type": "text", "text": text}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

func waitCond(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestLiveRemoteBotLifecycleE2E(t *testing.T) {
	lab := remotelab.Start(t)
	labHost := lab.HostCfg().Name

	fakeClaude := filepath.Join(lab.Bin, "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"2.1.0 (Claude Code)\"; exit 0; fi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var lastEnv map[string]string
	var transcriptPath string

	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	opts.shadowRun = true
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	if c.instance == "" {
		t.Fatal("must have isolated instance")
	}
	t.Cleanup(func() { _ = os.RemoveAll(hosts.ShortDir(c.instance, true)) })
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(func() { c.state.Stop(); c.state.Wait() })
	t.Cleanup(releaseRouteRuntimes)

	home := t.TempDir()
	t.Setenv("HOME", home)
	c.rt = newRuntimeSet(c)
	closeMaintenanceOnCleanup(t, c)
	keepLiveHTTPOffline(c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}

	const tok = "live-e2e-tok"
	deps.Configure(deps.Deps{
		DB:         c.conn,
		DataDir:    c.dataRoot(),
		UIToken:    auth.Fixed(tok),
		Standalone: true,
		Upstream:   http.NotFoundHandler(),
	})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core,misc,outbox")
	h := routes.Handler(http.NotFoundHandler())

	herdrState := newFakeRemoteHerdrState(lab, func(agent *fakeRemoteAgent, _ string) {
		mu.Lock()
		lastEnv = make(map[string]string, len(agent.Env))
		for k, v := range agent.Env {
			lastEnv[k] = v
		}
		tp := transcriptPath
		mu.Unlock()
		botDir := filepath.Join(lab.Home, hosts.RemoteRootFor(c.instance, true), "bots", agent.Env["AM_BOT_ID"])
		hookScript := filepath.Join(botDir, "hook.sh")
		status := func(st string) {
			lab.Herdr.Emit("pane.agent_status_changed", map[string]any{"pane_id": agent.PaneID, "agent": agent.Kind, "agent_status": st})
		}
		status("working")
		appendClaudeAssistantJSONL(t, tp, "sess-1", "u1", "m1", "FIRST_REMOTE_REPLY")
		runRemoteStopHook(t, lab.Home, hookScript, agent.Env["AM_BOT_ID"], agent.Env["AM_HOOK_TOKEN"], "sess-1", tp, "FIRST_REMOTE_REPLY", agent.Env)
		status("idle")
	})

	hc := lab.HostCfg()
	ctx := context.Background()
	remoteProj := filepath.Join(lab.Home, "proj-e2e")
	if err := os.MkdirAll(remoteProj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Hosts = append(cfg.Hosts, config.HostCfg{
			Name:         hc.Name,
			SSH:          hc.SSH,
			SSHPort:      hc.SSHPort,
			SSHOpts:      hc.SSHOpts,
			HerdrSession: hc.HerdrSession,
			RemotePath:   hc.RemotePath,
		})
		projectID, host := "p-e2e", labHost
		p := config.NewProject(remoteProj, projectID)
		p.ID, p.Host, p.Bots = &projectID, &host, []config.BotCfg{}
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := c.start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })

	waitCond(t, 20*time.Second, "lab host connected and tools detected", func() bool {
		st, ok := c.hosts.conns.mgr.StatusOf(labHost)
		if !ok || !st.Connected {
			return false
		}
		ht, known := c.hosts.tools.Snapshot(labHost)
		return known && ht.Tools["claude"].Installed
	})

	wCreate := doJSONReq(h, http.MethodPost, "/api/projects/p-e2e/bots", tok, map[string]any{
		"name":      "rem-bot",
		"kind":      "claude",
		"autostart": true,
	})
	if wCreate.Code != http.StatusCreated && wCreate.Code != http.StatusOK {
		t.Fatalf("create remote bot failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(wCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	botID, _ := created["bot_id"].(string)
	wStart := doJSONReq(h, http.MethodPost, "/api/bots/"+botID+"/start", tok, map[string]any{})
	if wStart.Code != http.StatusOK && wStart.Code != http.StatusAccepted {
		t.Fatalf("start remote bot failed: %d %s", wStart.Code, wStart.Body.String())
	}
	if botID == "" {
		t.Fatalf("created bot missing id: %s", wCreate.Body.String())
	}

	mu.Lock()
	transcriptPath = filepath.Join(lab.Home, ".claude", "projects", "proj-e2e", "sess-1.jsonl")
	mu.Unlock()

	botRemoteDir := filepath.Join(lab.Home, hosts.RemoteRootFor(c.instance, true), "bots", botID)
	waitCond(t, 15*time.Second, "remote bot started and hook.sh installed", func() bool {
		if _, err := os.Stat(filepath.Join(botRemoteDir, "hook.sh")); err != nil {
			return false
		}
		herdrState.mu.Lock()
		defer herdrState.mu.Unlock()
		for _, a := range herdrState.agents {
			if a.Env["AM_BOT_ID"] == botID {
				return true
			}
		}
		return false
	})

	wPrompt := doJSONReq(h, http.MethodPost, "/api/bots/"+botID+"/prompt", tok, map[string]any{
		"text": "hello first",
	})
	if wPrompt.Code != http.StatusOK && wPrompt.Code != http.StatusAccepted {
		t.Fatalf("prompt remote bot failed: %d %s", wPrompt.Code, wPrompt.Body.String())
	}

	waitCond(t, 15*time.Second, "FIRST_REMOTE_REPLY in GET /messages", func() bool {
		wMsg := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/messages", tok)
		return wMsg.Code == http.StatusOK && strings.Contains(wMsg.Body.String(), "FIRST_REMOTE_REPLY")
	})

	lab.StopSSHD()
	_, _, _ = c.hosts.conns.mgr.Reconnect(ctx, labHost)
	waitCond(t, 10*time.Second, "lab host disconnected after StopSSHD", func() bool {
		st, ok := c.hosts.conns.mgr.StatusOf(labHost)
		return ok && !st.Connected
	})

	mu.Lock()
	envCopy := lastEnv
	tp := transcriptPath
	mu.Unlock()
	appendClaudeAssistantJSONL(t, tp, "sess-1", "u2", "m2", "REPLAYED_AFTER_RECONNECT")
	runRemoteStopHook(t, lab.Home, filepath.Join(botRemoteDir, "hook.sh"), envCopy["AM_BOT_ID"], envCopy["AM_HOOK_TOKEN"], "sess-1", tp, "REPLAYED_AFTER_RECONNECT", envCopy)

	spoolDir := filepath.Join(botRemoteDir, "hook-spool.d")
	entries, err := os.ReadDir(spoolDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected queued spool file while sshd stopped: entries=%v err=%v", entries, err)
	}
	if wMsg := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/messages", tok); strings.Contains(wMsg.Body.String(), "REPLAYED_AFTER_RECONNECT") {
		t.Fatal("offline queued hook appeared before reconnect")
	}

	lab.StartSSHD()
	waitCond(t, 25*time.Second, "lab host reconnected and queued hook replayed", func() bool {
		wMsg := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/messages", tok)
		return wMsg.Code == http.StatusOK && strings.Contains(wMsg.Body.String(), "REPLAYED_AFTER_RECONNECT")
	})

	waitCond(t, 10*time.Second, "remote spool drained", func() bool {
		e, err := os.ReadDir(spoolDir)
		return err == nil && len(e) == 0
	})

	wAtt := doAttachReq(h, http.MethodPost, "/api/bots/"+botID+"/attachments?name=note.txt", tok, "text/plain", []byte("remote-attach-payload"))
	if wAtt.Code != http.StatusOK {
		t.Fatalf("remote attachment upload failed: %d %s", wAtt.Code, wAtt.Body.String())
	}
	var att map[string]any
	if err := json.Unmarshal(wAtt.Body.Bytes(), &att); err != nil {
		t.Fatal(err)
	}
	attID, _ := att["id"].(string)
	if got := doAttachReq(h, http.MethodGet, "/api/attachments/"+attID, tok, "", nil); got.Code != http.StatusOK || got.Body.String() != "remote-attach-payload" {
		t.Fatalf("GET remote attachment = %d %q", got.Code, got.Body.String())
	}
	if matches, _ := filepath.Glob(filepath.Join(remoteProj, ".agents-manager", "attachments", "*note.txt")); len(matches) != 1 {
		t.Fatalf("remote attachment copy missing: %v", matches)
	} else if b, err := os.ReadFile(matches[0]); err != nil || string(b) != "remote-attach-payload" {
		t.Fatalf("remote attachment copy = %q %v", b, err)
	}

	oldFence, err := c.hosts.auth.Fence(ctx, labHost)
	if err != nil || oldFence == nil {
		t.Fatalf("fence before generation change: %v", err)
	}
	if ok, msg, found := c.hosts.conns.mgr.Reconnect(ctx, labHost); !ok || !found {
		t.Fatalf("host generation change failed: ok=%v found=%v msg=%s", ok, found, msg)
	}
	waitCond(t, 25*time.Second, "lab host reconnected after generation change", func() bool {
		st, ok := c.hosts.conns.mgr.StatusOf(labHost)
		return ok && st.Connected
	})
	newFence, err := c.hosts.auth.Fence(ctx, labHost)
	if err != nil || newFence == nil || newFence.Generation == oldFence.Generation {
		t.Fatalf("host generation did not advance: old=%d new=%v err=%v", oldFence.Generation, newFence, err)
	}
	staleMarker := filepath.Join(lab.Home, "stale-ran")
	if _, err := c.rt.HostExec.Exec(ctx, *oldFence, "touch "+staleMarker, nil); err == nil {
		t.Fatal("stale generation fence executed on the replaced host")
	}
	if _, err := os.Stat(staleMarker); !os.IsNotExist(err) {
		t.Fatalf("stale command ran on the new host: %v", err)
	}
	if res, err := c.rt.HostExec.Exec(ctx, *newFence, "true", nil); err != nil || res.ExitCode != 0 {
		t.Fatalf("current generation fence refused: %+v %v", res, err)
	}

	wStop := doJSONReq(h, http.MethodPost, "/api/bots/"+botID+"/stop", tok, map[string]any{})
	if wStop.Code != http.StatusOK && wStop.Code != http.StatusNoContent {
		t.Fatalf("stop remote bot failed: %d %s", wStop.Code, wStop.Body.String())
	}
	herdrState.mu.Lock()
	closedCount := len(herdrState.closed)
	herdrState.mu.Unlock()
	if closedCount == 0 {
		t.Fatal("expected pane.close on stop")
	}

	wDel := doJSONReq(h, http.MethodDelete, "/api/bots/"+botID, tok, nil)
	if wDel.Code != http.StatusOK && wDel.Code != http.StatusNoContent {
		t.Fatalf("delete remote bot failed: %d %s", wDel.Code, wDel.Body.String())
	}
	var deletedAt *string
	if err := c.conn.QueryRow(`SELECT deleted_at FROM bots WHERE id = ?`, botID).Scan(&deletedAt); err != nil || deletedAt == nil {
		t.Fatalf("expected bot deleted_at set: %v %v", deletedAt, err)
	}
	waitCond(t, 15*time.Second, "remote bot directory purged after delete", func() bool {
		_, err := os.Stat(botRemoteDir)
		return os.IsNotExist(err)
	})

}

func envOf(raw any) map[string]string {
	out := map[string]string{}
	if m, ok := raw.(map[string]any); ok {
		for k, v := range m {
			if sv, ok := v.(string); ok {
				out[k] = sv
			}
		}
	}
	return out
}

func claudeScreen(composer string) string {
	return "────────────────────────────────────────\n❯ " + composer + "\n────────────────────────────────────────\n  ? for shortcuts\n"
}

func (s *fakeRemoteHerdrState) submitLocked(pid string) (*fakeRemoteAgent, string) {
	text := s.composer[pid]
	delete(s.composer, pid)
	if text == "" || strings.HasPrefix(text, "export ") || strings.HasPrefix(text, "cd ") {
		return nil, ""
	}
	return s.findAgentLocked(pid), text
}
