//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/hostloops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const liveCoreState = `d="$HOME/.config/agents-manager/voice-call"
echo "devices: $(system_profiler SPAudioDataType 2>/dev/null | awk '/^ +[^ ].*:$/{name=$0} /Default (Input|Output) Device: Yes/{gsub(/^ +|:$/,"",name); printf "%s | ", name}')"
echo "output: $(osascript -e 'get volume settings' 2>/dev/null)"
echo "helpers: $(ps -axo command= | grep -c '[a]gm-call-')"
echo "files: $(ls "$d" 2>/dev/null | tr '\n' ' ')"
`

type quietHost struct{ mgr.NopHooks }

func (quietHost) IsSharedHost(context.Context, string) bool { return true }

func (quietHost) BaselineDetected(context.Context, string, ports.HostFence, string) {}

type liveMacCore struct {
	t     *testing.T
	c     *core
	macs  *macHosts
	mac   *voicecall.Mac
	began time.Time
}

func (l *liveMacCore) say(format string, args ...any) {
	fmt.Printf("%7d ms  %s\n", time.Since(l.began).Milliseconds(), fmt.Sprintf(format, args...))
}

func (l *liveMacCore) state(ctx context.Context) string {
	l.t.Helper()
	code, out, err := l.macs.Exec(ctx, liveMacHost, liveCoreState, nil)
	if code != 0 || err != nil {
		l.t.Fatalf("the Mac's state could not be read: %d %v", code, err)
	}
	return strings.TrimSpace(out)
}

func (l *liveMacCore) workspaces(ctx context.Context) []ports.HerdrWorkspaceInfo {
	l.t.Helper()
	fence, session, err := l.macs.session(ctx, liveMacHost)
	if err != nil {
		l.t.Fatal(err)
	}
	list, err := l.c.rt.HerdrPort.WorkspaceList(ctx, fence, session)
	if err != nil {
		l.t.Fatal(err)
	}
	return list
}

func (l *liveMacCore) helpersOpen(ctx context.Context) (n int) {
	for _, w := range l.workspaces(ctx) {
		if w.Label == callMacLabel {
			n++
		}
	}
	return n
}

func newLiveMacCore(t *testing.T, target, session, remotePath string) *liveMacCore {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode, opts.shadowRun = ports.ModeLive, true
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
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

	conns := c.hosts.conns.mgr
	*c.hosts.conns.peers = hostConnPeers{Events: func() hostloops.HostEvents { return quietHost{} }}
	c.hosts.conns.hooks.Attach(nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { conns.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); conns.Shutdown(); <-done })
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Hosts = append(cfg.Hosts, config.HostCfg{Name: liveMacHost, SSH: target, SSHPort: 22, HerdrSession: session, RemotePath: remotePath})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	conns.Apply(hostwire.HostCfgs(cfg.Hosts))
	l := &liveMacCore{t: t, c: c, macs: c.callHost.macs, mac: c.calls.Audio.(callAudioByHost).mac, began: time.Now()}
	waitCond(t, 40*time.Second, "the Mac is connected", func() bool { up, _ := l.macs.Known(liveMacHost); return up })
	return l
}

func (l *liveMacCore) call(ctx context.Context, speech [][]byte, end func()) voicecall.Ended {
	l.t.Helper()
	call, link, no := l.c.calls.Start(ctx, liveMacBot)
	if no != nil {
		l.t.Fatal(no.Reason)
	}
	started := time.Now()
	stop := make(chan struct{})
	defer close(stop)
	var mu sync.Mutex
	frames, loud := 0, 0
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-call.SpeakerReady():
				for frame, ok := call.Speaker(); ok; frame, ok = call.Speaker() {
					mu.Lock()
					frames++
					if liveLoud(frame) {
						loud++
					}
					mu.Unlock()
				}
			}
		}
	}()
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		silence := make([]byte, voicecall.FrameBytes)
		for i := -400; ; i++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			frame := silence
			if i >= 0 && i < len(speech) {
				frame = speech[i]
			}
			call.Mic(link, frame, time.Now())
		}
	}()
	var act <-chan time.Time
	look := time.NewTicker(500 * time.Millisecond)
	defer look.Stop()
	limit := time.After(60 * time.Second)
	up, heard := false, false
	for {
		select {
		case e := <-link.Events:
			l.say("call at %d ms: %+v", time.Since(started).Milliseconds(), e)
			if v, ok := e.(voicecall.View); ok && v.State == voicecall.StateListening && !up {
				up = true
				if g, err := l.c.rt.BotLock.LockBot(ctx, liveMacBot); err != nil {
					l.t.Errorf("the bot is locked during the call: %v", err)
				} else {
					g.Unlock()
				}
				if n := l.helpersOpen(ctx); n != 1 {
					l.t.Errorf("%d helper workspaces during the call", n)
				}
				if len(speech) == 0 {
					act = time.After(4 * time.Second)
				} else {
					act = time.After(30 * time.Second)
				}
			}
		case <-look.C:
			if !up || heard || len(speech) == 0 {
				continue
			}
			screen, _ := voiceCallBots{l.c}.Screen(ctx, liveMacBot, liveMacRun)
			mu.Lock()
			n := loud
			mu.Unlock()
			if i := strings.LastIndex(screen, "User (voice):"); i >= 0 && strings.Contains(screen[i:], "Claude (voice):") && n > 5 {
				heard = true
				l.say("understood and answered: %q", screen[i:min(len(screen), i+130)])
				act = time.After(3 * time.Second)
			}
		case <-act:
			act = nil
			mu.Lock()
			l.say("speaker frames %d, loud %d", frames, loud)
			mu.Unlock()
			if len(speech) > 0 && !heard {
				l.t.Error("the spoken question was not answered")
			}
			end()
		case <-link.Closed:
			l.say("ended at %d ms of the call: %+v", time.Since(started).Milliseconds(), link.Final())
			return link.Final()
		case <-limit:
			l.t.Error("the call did not get through in time")
			l.c.calls.HangUp(liveMacBot)
		}
	}
}

func TestTheDaemonsOwnCallPartsOnARealMac(t *testing.T) {
	target, mode := os.Getenv("AGM_CALL_MAC_SSH"), os.Getenv("AGM_CALL_MAC_CORE")
	if target == "" || mode == "" {
		t.Skip("set AGM_CALL_MAC_SSH and AGM_CALL_MAC_CORE to run against a real Mac")
	}
	l := newLiveMacCore(t, target, os.Getenv("AGM_CALL_MAC_SESSION"), os.Getenv("AGM_CALL_MAC_PATH"))
	c, m := l.c, l.macs
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
	defer cancel()
	l.say("connected through the daemon's host manager")
	before := l.state(ctx)
	l.say("before:\n%s", before)
	if !strings.Contains(before, "helpers: 0") || l.helpersOpen(ctx) != 0 {
		t.Fatal("a call is running on the Mac, or one was not cleaned up: nothing is touched")
	}
	if changed := m.learn(ctx); len(changed) != 1 || !m.isMac(liveMacHost) {
		t.Fatalf("not learned as a Mac: %v", changed)
	}
	l.say("learn: it is a Mac")
	if mode == "probe" {
		code, out, err := m.Exec(ctx, liveMacHost, os.Getenv("AGM_CALL_MAC_PROBE"), nil)
		l.say("probe (exit %d, %v):\n%s", code, err, strings.TrimSpace(out))
		return
	}

	open := len(l.workspaces(ctx))
	fence, session, err := m.session(ctx, liveMacHost)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := c.rt.HerdrPort.ProbeSocket(ctx, fence, session)
	if err != nil {
		t.Fatal(err)
	}
	for name, shut := range map[string]func(ws string) error{
		"ClosePane":  func(ws string) error { return m.ClosePane(ctx, liveMacHost, ws) },
		"SweepPanes": func(string) error { return m.SweepPanes(ctx, liveMacHost) },
	} {
		ws, pane, err := m.OpenPane(ctx, liveMacHost)
		if err != nil {
			t.Fatal(err)
		}
		hidden := c.lcPoll.probes.IsProbe(socket, ws)
		err = shut(ws)
		l.say("OpenPane %s %s hidden=%v, %s: %v, helper workspaces left %d", ws, pane, hidden, name, err, l.helpersOpen(ctx))
		if !hidden || err != nil || l.helpersOpen(ctx) != 0 {
			t.Fatal("the helper's workspace is not handled")
		}
	}

	trial, first, err := c.rt.HerdrPort.WorkspaceCreate(ctx, fence, session, os.Getenv("AGM_CALL_MAC_CWD"), liveMacTrial, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		l.say("closing the trial workspace: %v", c.rt.HerdrPort.WorkspaceClose(ctx, fence, session, trial.ID))
		time.Sleep(time.Second)
		if n := len(l.workspaces(ctx)); n != open {
			l.say("workspaces before %d, after %d (other bots may have changed theirs)", open, n)
		}
	}()
	for _, q := range []string{
		"INSERT INTO projects(id,path,label,host,created_at) VALUES('live-p','/live','live','" + liveMacHost + "','t')",
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('" + liveMacBot + "','live-p','live','claude','t','t')",
		"INSERT INTO runs(id,bot_id,state,agent_status,pane_id,workspace_id,herdr_session,started_at) VALUES('" + liveMacRun + "','" + liveMacBot + "','running','idle','" + first.ID + "','" + trial.ID + "','" + session + "','t')",
	} {
		apibotExec(t, c, q)
	}
	time.Sleep(time.Second)
	if err := m.Type(ctx, liveMacHost, first.ID, os.Getenv("AGM_CALL_MAC_CLAUDE")); err != nil {
		t.Fatal(err)
	}
	bots := voiceCallBots{c}
	composer := func(want string) {
		t.Helper()
		got := ""
		for range 40 {
			if got, err = bots.Composer(ctx, liveMacBot, liveMacRun); got == want && err == nil {
				l.say("the daemon's composer reader says %q", got)
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		screen, _ := bots.Screen(ctx, liveMacBot, liveMacRun)
		t.Fatalf("composer is %q (%v), not %q:\n%s", got, err, want, screen)
	}
	composer("empty")
	proc, err := bots.Process(ctx, liveMacBot, liveMacRun)
	l.say("process %+v %v", proc, err)
	if err != nil || proc.PID == 0 || proc.Tools == voicecall.ToolsUnknown {
		t.Error("the process or the tool setting could not be read on the Mac")
	}
	bot, _, _, _, err := c.callHost.load(ctx, liveMacBot)
	if err != nil || bot == nil {
		t.Fatal(err)
	}
	view, known := c.voiceCallView(ctx, *bot, liveMacHost)
	l.say("voice_call %v %v", view, known)
	pane, sock, err := m.BotPane(ctx, voicecall.Owner{BotID: liveMacBot, RunID: liveMacRun})
	l.say("BotPane %s, socket known=%v, %v", pane, sock != "", err)

	tick, stopTick := context.WithCancel(ctx)
	ticking := make(chan struct{})
	go func() { c.watchCallMacs(tick, m, l.mac); close(ticking) }()
	defer func() { stopTick(); <-ticking }()
	record := filepath.Join(voicecall.Dir(c.dataRoot()), "mac-call.json")
	settled := func(name string) {
		t.Helper()
		waitCond(t, 45*time.Second, name+": the record is gone", func() bool { _, err := os.Stat(record); return os.IsNotExist(err) })
		after := l.state(ctx)
		socks, _ := filepath.Glob(filepath.Join(hosts.ShortDir(c.instance, true), "call-*.sock"))
		l.say("%s: Mac as before=%v, helper workspaces %d, tunnel sockets %d", name, after == before, l.helpersOpen(ctx), len(socks))
		if after != before {
			l.say("now:\n%s", after)
		}
		if len(socks) != 0 || l.helpersOpen(ctx) != 0 || !strings.Contains(after, "helpers: 0") || strings.Split(after, "\n")[0] != strings.Split(before, "\n")[0] {
			t.Errorf("%s: something was left behind", name)
		}
		composer("empty")
	}
	hangup := func() { l.say("hanging up"); c.calls.HangUp(liveMacBot) }

	if end := l.call(ctx, liveSpeech(t), hangup); end.Reason != voicecall.EndHangup || end.Stuck {
		t.Errorf("hang-up: %+v", end)
	}
	settled("after the hang-up")

	if err := bots.SendText(ctx, liveMacBot, liveMacRun, "a draft"); err != nil {
		t.Fatal(err)
	}
	composer("draft")
	if end := l.call(ctx, nil, hangup); end.Reason != "bot_draft" {
		t.Errorf("draft: %+v", end)
	}
	if err := bots.SendKeys(ctx, liveMacBot, liveMacRun, "ctrl+u"); err != nil {
		t.Fatal(err)
	}
	settled("after the refused call")

	end := l.call(ctx, nil, func() {
		var rec struct{ Tunnel string }
		raw, err := os.ReadFile(record)
		if err == nil {
			err = json.Unmarshal(raw, &rec)
		}
		pid, _ := strconv.Atoi(strings.SplitN(rec.Tunnel, ":", 2)[0])
		l.say("cutting the call's tunnel (%v)", err)
		if p, ferr := os.FindProcess(pid); ferr == nil && pid > 1 {
			_ = p.Kill()
		}
	})
	if end.Reason != "mac_link_lost" {
		t.Errorf("cut: %+v", end)
	}
	settled("after the cut, by the 10 s tick")
}
