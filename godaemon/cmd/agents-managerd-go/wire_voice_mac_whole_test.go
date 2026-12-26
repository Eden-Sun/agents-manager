//go:build linux

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	callLabEnv   = "AGM_FAKE_CALL_HELPER"
	callLabToken = "call-lab"
	callLabFine  = `{"microphone":"ok","audio_capture":"unknown","blackhole":"ok","process_tap":"ok"}`
)

func init() {
	if home := os.Getenv(callLabEnv); home != "" {
		os.Exit(callLabHelper(home, os.Args[1:]))
	}
}

func callLabHelper(home string, args []string) int {
	note := func(line string) {
		if f, err := os.OpenFile(filepath.Join(home, "helper.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}
	checks, err := os.ReadFile(filepath.Join(home, "checks.json"))
	if err != nil {
		checks = []byte(callLabFine)
	}
	switch args[0] {
	case "check":
		fmt.Printf(`{"v":1,"build":"fake","macos":"15.0","checks":%s}`+"\n", checks)
		return 0
	case "restore":
		note("restore")
		return 0
	}
	l, err := net.Listen("unix", filepath.Join(args[2], "a.sock"))
	if err != nil {
		return 2
	}
	conn, err := l.Accept()
	if err != nil {
		return 2
	}
	var mu sync.Mutex
	var seq uint32
	send := func(kind byte, body []byte) error {
		mu.Lock()
		defer mu.Unlock()
		head := make([]byte, 8, 8+len(body))
		head[0] = kind
		binary.BigEndian.PutUint16(head[2:], uint16(len(body)))
		binary.BigEndian.PutUint32(head[4:], seq)
		seq++
		_, err := conn.Write(append(head, body...))
		return err
	}
	recording := func() bool { _, err := os.Stat(filepath.Join(home, "recording")); return err == nil }
	speak := func() {
		for was := false; ; time.Sleep(20 * time.Millisecond) {
			if now := recording(); now != was {
				was = now
				_ = send(2, fmt.Appendf(nil, `{"type":"state","claude_recording":%v,"input_guard":"held","stuck_recording":false}`, now))
			}
			if send(1, make([]byte, 960)) != nil {
				return
			}
		}
	}
	for {
		head := make([]byte, 8)
		if _, err := io.ReadFull(conn, head); err != nil {
			note("lost")
			return 0
		}
		body := make([]byte, binary.BigEndian.Uint16(head[2:]))
		if _, err := io.ReadFull(conn, body); err != nil {
			return 0
		}
		if head[0] != 2 {
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		switch m["type"] {
		case "hello":
			note(fmt.Sprintf("claude %v", m["claude_pid"]))
			_ = send(2, fmt.Appendf(nil, `{"type":"ready","v":1,"build":"fake","macos":"15.0","checks":%s}`, checks))
		case "open":
			note(fmt.Sprintf("open %v %v", m["pane"], m["herdr_socket"]))
			_ = send(2, []byte(`{"type":"opened"}`))
			go speak()
		case "stop":
			for end := time.Now().Add(3 * time.Second); recording() && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			}
			note("stop")
			_ = send(2, []byte(`{"type":"bye","reason":"stopped","input_restored":true}`))
			return 0
		}
	}
}

type callLab struct {
	t     *testing.T
	c     *core
	lab   *remotelab.Lab
	herdr *fakeRemoteHerdrState
	mac   *voicecall.Mac
	http  http.Handler
	bot   string
	pane  string
	pid   int

	mu      sync.Mutex
	onCall  bool
	keys    []string
	helpers map[string]*exec.Cmd
}

func (l *callLab) file(name string) string { return filepath.Join(l.lab.Home, name) }

func (l *callLab) put(name, body string) {
	l.t.Helper()
	if err := os.WriteFile(l.file(name), []byte(body), 0o700); err != nil {
		l.t.Fatal(err)
	}
}

func (l *callLab) call(on bool) {
	l.mu.Lock()
	l.onCall = on
	l.mu.Unlock()
	if on {
		_ = os.WriteFile(l.file("recording"), nil, 0o600)
	} else {
		_ = os.Remove(l.file("recording"))
	}
}

func (l *callLab) handlers() {
	h, s := l.lab.Herdr, l.herdr
	h.Handle("pane.read", func(p map[string]any) (any, string, string) {
		pid, _ := p["pane_id"].(string)
		s.mu.Lock()
		text := claudeScreen(s.composer[pid])
		s.mu.Unlock()
		l.mu.Lock()
		if l.onCall && pid == l.pane {
			text += callFooterRow
		}
		l.mu.Unlock()
		format, _ := p["format"].(string)
		if format == "" {
			format = "text"
		}
		return map[string]any{"read": map[string]any{"text": text, "pane_id": pid, "source": p["source"], "format": format, "revision": 1, "truncated": false}}, "", ""
	})
	h.Handle("pane.process_info", func(p map[string]any) (any, string, string) {
		list := []any{}
		if pid, _ := p["pane_id"].(string); pid == l.pane && pid != "" {
			list = append(list, map[string]any{"pid": l.pid, "argv": []string{"claude"}})
		}
		return map[string]any{"process_info": map[string]any{"foreground_processes": list}}, "", ""
	})
	h.Handle("pane.send_keys", func(p map[string]any) (any, string, string) {
		pid, _ := p["pane_id"].(string)
		var keys []string
		for _, k := range p["keys"].([]any) {
			keys = append(keys, k.(string))
		}
		s.mu.Lock()
		text, agent := s.composer[pid], s.agents[pid]
		if slices.Contains(keys, "Enter") || slices.Contains(keys, "ctrl+u") {
			delete(s.composer, pid)
		}
		ws, _ := s.panes[pid]["workspace_id"].(string)
		s.mu.Unlock()
		if pid == l.pane {
			l.mu.Lock()
			l.keys = append(l.keys, strings.Join(keys, " "))
			l.mu.Unlock()
		}
		switch {
		case agent == nil && strings.Contains(text, " serve --dir "):
			cmd := exec.Command("/bin/sh", "-c", text)
			cmd.Env = []string{"HOME=" + l.lab.Home, "PATH=" + os.Getenv("PATH")}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if cmd.Start() == nil {
				l.mu.Lock()
				l.helpers[ws] = cmd
				l.mu.Unlock()
			}
		case text == "/voice call":
			l.call(true)
		case slices.Equal(keys, []string{"ctrl+x", "h"}):
			l.call(false)
		}
		return map[string]any{}, "", ""
	})
	h.Handle("workspace.close", func(p map[string]any) (any, string, string) {
		ws, _ := p["workspace_id"].(string)
		s.mu.Lock()
		delete(s.workspaces, ws)
		for id, pane := range s.panes {
			if pane["workspace_id"] == ws {
				delete(s.panes, id)
			}
		}
		s.mu.Unlock()
		l.endHelper(ws)
		return map[string]any{}, "", ""
	})
}

func (l *callLab) endHelper(ws string) {
	l.mu.Lock()
	cmd := l.helpers[ws]
	delete(l.helpers, ws)
	l.mu.Unlock()
	if cmd != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func (l *callLab) up() bool {
	st, ok := l.c.hosts.conns.mgr.StatusOf(l.lab.HostCfg().Name)
	return ok && st.Connected
}

func (l *callLab) get(path string) map[string]any {
	l.t.Helper()
	w := doOutboxReq(l.http, http.MethodGet, path, callLabToken)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil {
		l.t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	return out
}

func (l *callLab) voiceCall() any {
	l.t.Helper()
	projects, _ := l.get("/api/state")["projects"].([]any)
	for _, p := range projects {
		bots, _ := p.(map[string]any)["bots"].([]any)
		for _, b := range bots {
			if m := b.(map[string]any); m["id"] == l.bot {
				return m["voice_call"]
			}
		}
	}
	l.t.Fatal("the bot is not in the list")
	return nil
}

func (l *callLab) shows(ready bool, reason any) bool {
	v, _ := l.voiceCall().(map[string]any)
	return v != nil && v["ready"] == ready && v["reason"] == reason
}

func newCallLab(t *testing.T) *callLab {
	t.Helper()
	lab := remotelab.Start(t)
	l := &callLab{t: t, lab: lab, helpers: map[string]*exec.Cmd{}}
	l.put("bin/uname", "#!/bin/sh\necho Darwin\n")
	l.put("bin/sysctl", "#!/bin/sh\necho 1\n")
	l.put("bin/claude", "#!/bin/sh\n[ \"$1\" = --version ] && echo '2.1.0 (Claude Code)'\nexit 0\n")
	l.put(".claude.json", `{"voiceRequestsWhileLocked":false}`)
	opts := shadowOptions(t)
	opts.mode, opts.shadowRun = ports.ModeLive, true
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	l.c = c
	t.Cleanup(func() { _ = os.RemoveAll(hosts.ShortDir(c.instance, true)) })
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(func() { c.state.Stop(); c.state.Wait() })
	t.Cleanup(releaseRouteRuntimes)
	t.Setenv("HOME", t.TempDir())
	c.rt = newRuntimeSet(c)
	closeMaintenanceOnCleanup(t, c)
	keepLiveHTTPOffline(c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.dataRoot(), UIToken: auth.Fixed(callLabToken), Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	l.http = routes.Handler(http.NotFoundHandler())
	l.herdr = newFakeRemoteHerdrState(lab, nil)
	l.handlers()

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l.mac = c.calls.Audio.(callAudioByHost).mac
	l.mac.Helper = fmt.Appendf(nil, "#!/bin/sh\n%s='%s' GOCOVERDIR='%s' exec '%s' \"$@\"\n", callLabEnv, lab.Home, lab.Home, self)

	claude := exec.Command("sleep", "300")
	if err := claude.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = claude.Process.Kill(); _ = claude.Wait() })
	l.pid = claude.Process.Pid
	return l
}

func (l *callLab) begin() {
	t, c := l.t, l.c
	t.Helper()
	ctx, hc := context.Background(), l.lab.HostCfg()
	work := l.file("work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Hosts = append(cfg.Hosts, config.HostCfg{Name: hc.Name, SSH: hc.SSH, SSHPort: hc.SSHPort, SSHOpts: hc.SSHOpts, HerdrSession: hc.HerdrSession, RemotePath: hc.RemotePath})
		id, host := "p-call", hc.Name
		p := config.NewProject(work, id)
		p.ID, p.Host, p.Bots = &id, &host, []config.BotCfg{}
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.opts.live = true
	if err := c.start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.opts.live = false
		c.shutdown(nil)
		l.mu.Lock()
		left := make([]string, 0, len(l.helpers))
		for ws := range l.helpers {
			left = append(left, ws)
		}
		l.mu.Unlock()
		for _, ws := range left {
			l.endHelper(ws)
		}
	})
	waitCond(t, 20*time.Second, "the host is connected and its tools are known", func() bool {
		ht, known := c.hosts.tools.Snapshot(hc.Name)
		return l.up() && known && ht.Tools["claude"].Installed
	})
	w := doJSONReq(l.http, http.MethodPost, "/api/projects/p-call/bots", callLabToken, map[string]any{"name": "mac-bot", "kind": "claude"})
	var made map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil || made["bot_id"] == nil {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	l.bot = made["bot_id"].(string)
	if w := doJSONReq(l.http, http.MethodPost, "/api/bots/"+l.bot+"/start", callLabToken, map[string]any{}); w.Code != http.StatusOK && w.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	waitCond(t, 20*time.Second, "the bot runs", func() bool {
		got := l3Rows(t, c, "SELECT pane_id FROM runs WHERE state='running' AND pane_id IS NOT NULL AND bot_id='"+l.bot+"'")
		if len(got) == 1 {
			l.mu.Lock()
			l.pane = got[0]
			l.mu.Unlock()
		}
		return len(got) == 1
	})
}

func (l *callLab) dial() (call *voicecall.Call, link *voicecall.Link, state string, notices []string) {
	l.t.Helper()
	var no *voicecall.Refusal
	waitCond(l.t, 10*time.Second, "the previous call is over", func() bool {
		call, link, no = l.c.calls.Start(context.Background(), l.bot)
		return no == nil || no.Reason != voicecall.RefuseBusy
	})
	if no != nil {
		l.t.Fatalf("refused: %+v", no)
	}
	limit := time.After(40 * time.Second)
	for {
		select {
		case ev := <-link.Events:
			switch v := ev.(type) {
			case voicecall.Notice:
				notices = append(notices, v.Code)
			case voicecall.View:
				if v.State == voicecall.StateListening {
					return call, link, v.State, notices
				}
			}
		case <-link.Closed:
			return call, link, "", notices
		case <-limit:
			l.t.Fatal("the call neither began nor ended")
		}
	}
}

func (l *callLab) ended(link *voicecall.Link) voicecall.Ended {
	l.t.Helper()
	select {
	case <-link.Closed:
		return link.Final()
	case <-time.After(30 * time.Second):
		l.t.Fatal("the call did not end")
		return voicecall.Ended{}
	}
}

func (l *callLab) told(events *eventbus.Receiver[eventbus.WsEvent], want string) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for {
		ev, err := events.Recv(ctx)
		if err != nil {
			l.t.Fatalf("open pages were not told %s: %v", want, err)
		}
		if ev.Kind == eventbus.KindBotStatus && strings.Contains(string(ev.Data()), want) {
			return
		}
	}
}

func (l *callLab) helperSpaces() (out []string) {
	l.herdr.mu.Lock()
	defer l.herdr.mu.Unlock()
	for id, w := range l.herdr.workspaces {
		if w["label"] == callMacLabel {
			out = append(out, id)
		}
	}
	return out
}

func (l *callLab) free(what string) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g, err := l.c.rt.BotLock.LockBot(ctx, l.bot)
	if err != nil {
		l.t.Fatalf("%s: the bot is still locked: %v", what, err)
	}
	g.Unlock()
}

func (l *callLab) clean(what string) {
	l.t.Helper()
	l.free(what)
	waitCond(l.t, 25*time.Second, what+": nothing is left of the call", func() bool {
		dirs, _ := filepath.Glob(l.file(".config/agents-manager/voice-call/call.*"))
		socks, _ := filepath.Glob(filepath.Join(hosts.ShortDir(l.c.instance, true), "call-*.sock"))
		_, err := os.Stat(filepath.Join(l.mac.Dir, "mac-call.json"))
		_, busy := l.c.calls.ActiveCall()
		return len(l.helperSpaces())+len(dirs)+len(socks) == 0 && os.IsNotExist(err) && !busy
	})
	l.herdr.mu.Lock()
	defer l.herdr.mu.Unlock()
	if text := l.herdr.composer[l.pane]; strings.Contains(text, "voice") {
		l.t.Errorf("%s: the composer holds %q", what, text)
	}
}

func (l *callLab) log() string {
	raw, _ := os.ReadFile(l.file("helper.log"))
	return string(raw)
}

func (l *callLab) unseen(ws string) {
	t, c := l.t, l.c
	t.Helper()
	host, ctx := l.lab.HostCfg().Name, context.Background()
	if err := c.run.reconcile.runner.ReconcileHost(ctx, host); err != nil {
		t.Fatal(err)
	}
	if _, err := c.run.reconcile.scan.Rescan(ctx, host); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/panes", "/api/panes?unowned=1", "/api/projects/p-call/panes", "/api/state"} {
		raw, err := json.Marshal(l.get(path))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"`+ws+`"`) || strings.Contains(string(raw), callMacLabel) {
			t.Errorf("%s shows the helper's workspace", path)
		}
	}
	if n := l3Rows(t, c, "SELECT COUNT(*) FROM bots WHERE deleted_at IS NULL"); n[0] != "1" {
		t.Errorf("%s bots after a reconcile during the call", n[0])
	}
}

func TestAWholeCallToABotOnAMacThroughTheDaemon(t *testing.T) {
	l := newCallLab(t)
	l.begin()
	c := l.c
	host := l.lab.HostCfg().Name
	waitCond(t, 25*time.Second, "the loop's own tick learns that the host is a Mac", func() bool { return l.shows(true, nil) })

	call, link, state, notices := l.dial()
	if state != voicecall.StateListening {
		t.Fatalf("ended: %+v\n%s", link.Final(), l.log())
	}
	if !slices.Contains(notices, "tools_blocked") {
		t.Errorf("the login's setting on the Mac was not read: %v", notices)
	}
	socket, _ := c.hosts.conns.mgr.RemoteSocket(host)
	if want := fmt.Sprintf("claude %d\nopen %s %s\n", l.pid, l.pane, socket); l.log() != want {
		t.Errorf("the helper was told %q, want %q", l.log(), want)
	}
	l.free("during the call")
	spaces := l.helperSpaces()
	if len(spaces) != 1 {
		t.Fatalf("helper workspaces %v", spaces)
	}
	l.unseen(spaces[0])
	heard := false
	waitCond(t, 5*time.Second, "sound from the Mac", func() bool { _, ok := call.Speaker(); heard = heard || ok; return heard })
	c.calls.HangUp(l.bot)
	if end := l.ended(link); end.Reason != voicecall.EndHangup || end.Stuck {
		t.Errorf("%+v", end)
	}
	l.clean("hang up")

	l.herdr.mu.Lock()
	l.herdr.composer[l.pane] = "half a thought"
	l.herdr.mu.Unlock()
	if _, link, _, _ := l.dial(); l.ended(link).Reason != voicecall.RefuseDraft {
		t.Errorf("a draft: %+v", link.Final())
	}
	l.herdr.mu.Lock()
	if got := l.herdr.composer[l.pane]; got != "half a thought" {
		t.Errorf("the draft became %q", got)
	}
	delete(l.herdr.composer, l.pane)
	l.herdr.mu.Unlock()
	l.clean("a draft")

	l.put("checks.json", strings.Replace(callLabFine, `"blackhole":"ok"`, `"blackhole":"missing"`, 1))
	if _, link, _, _ := l.dial(); l.ended(link).Reason != voicecall.RefuseMacBlackHole {
		t.Errorf("without BlackHole: %+v", link.Final())
	}
	_ = os.Remove(l.file("checks.json"))
	l.clean("without BlackHole")

	if _, link, state, _ = l.dial(); state == "" {
		t.Fatalf("%+v", link.Final())
	}
	l.endHelper(l.helperSpaces()[0])
	if end := l.ended(link); end.Reason != voicecall.EndMacLink {
		t.Errorf("the helper died: %+v", end)
	}
	l.clean("the helper died")
	if !strings.Contains(l.log(), "restore") {
		t.Error("the microphone was not put back after the helper died")
	}

	if _, link, state, _ = l.dial(); state == "" {
		t.Fatalf("%+v", link.Final())
	}
	events := c.bus.Subscribe()
	defer events.Close()
	l.lab.StopSSHD()
	_, _, _ = c.hosts.conns.mgr.Reconnect(context.Background(), host)
	if end := l.ended(link); end.Reason != voicecall.EndMacLink {
		t.Errorf("the Mac went away: %+v", end)
	}
	l.free("the Mac went away")
	l.told(events, `"voice_call":{"ready":false,"reason":"mac_host_offline"}`)
	waitCond(t, 5*time.Second, "the bot shows its Mac as offline", func() bool { return l.shows(false, voicecall.RefuseMacOffline) })
	if _, link, _, _ := l.dial(); l.ended(link).Reason != voicecall.RefuseMacOffline {
		t.Errorf("a call while the Mac is away: %+v", link.Final())
	}
	l.lab.StartSSHD()
	l.told(events, `"voice_call":{"ready":true,"reason":null}`)
	waitCond(t, 30*time.Second, "the bot can be called again", func() bool { return l.shows(true, nil) })
	l.clean("the Mac came back")
	if l.mu.Lock(); l.onCall {
		t.Error("Claude is still on the call that lost its Mac")
	}
	l.mu.Unlock()
	if _, link, state, _ = l.dial(); state == "" {
		t.Fatalf("after the Mac came back: %+v", link.Final())
	}
	if w := doJSONReq(l.http, http.MethodPost, "/api/bots/"+l.bot+"/stop", callLabToken, map[string]any{}); w.Code >= 300 {
		t.Fatalf("stop: %d %s", w.Code, w.Body.String())
	}
	l.call(false)
	if end := l.ended(link); end.Reason != voicecall.EndBotStopped {
		t.Errorf("the bot was stopped: %+v", end)
	}
	l.clean("the bot was stopped")
}
