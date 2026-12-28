//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	liveMacHost  = "mac"
	liveMacBot   = "live-bot"
	liveMacRun   = "live-run"
	liveMacTrial = "am-voice-call-trial"
	liveMacLoud  = 500
)

type liveMacHooks struct{ mgr.NopHooks }

func (liveMacHooks) IsSharedHost(context.Context, string) bool { return true }

type liveMac struct {
	t      *testing.T
	auth   *hostauth.Manager
	exec   ports.HostExecPort
	mgr    *mgr.Manager
	slug   string
	pane   string
	mu     sync.Mutex
	tunnel voicecall.MacTunnel
	reads  int
	spent  time.Duration
	worst  time.Duration
}

func startLiveMac(t *testing.T, target string) *liveMac {
	t.Helper()
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	exec := hostexec.New(hostexec.Config{LocalGeneration: auth.LocalGeneration(), Resolve: auth.Resolve})
	auth.SetExec(exec)
	slug := os.Getenv("AGM_CALL_MAC_SLUG")
	if slug == "" {
		slug = "call" + strconv.FormatInt(time.Now().UnixNano()%1000000007, 36)
	}
	m, err := mgr.New(mgr.Config{
		Auth: auth, Exec: exec, SSH: hostexec.SSH{}, Slug: slug, HasSlug: true, Hooks: liveMacHooks{},
		Local: herdr.NewClient(filepath.Join(t.TempDir(), "none.sock")),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		m.Shutdown()
		<-done
		if os.Getenv("AGM_CALL_MAC_SLUG") == "" {
			_ = os.RemoveAll(hosts.ShortDir(slug, true))
		}
	})
	session := os.Getenv("AGM_CALL_MAC_SESSION")
	if session == "" {
		session = "agents-manager"
	}
	m.Apply([]hosts.HostCfg{{Name: liveMacHost, SSH: target, HerdrSession: session, RemotePath: os.Getenv("AGM_CALL_MAC_PATH")}})
	l := &liveMac{t: t, auth: auth, exec: exec, mgr: m, slug: slug, pane: os.Getenv("AGM_CALL_MAC_PANE")}
	for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if up, _ := l.Known(liveMacHost); up {
			return l
		}
		if time.Now().After(deadline) {
			st, _ := m.StatusOf(liveMacHost)
			t.Fatalf("the Mac is not connected: %+v", st)
		}
	}
}

func (l *liveMac) client() *herdr.Client { return l.mgr.Client(liveMacHost) }

func (l *liveMac) fence(ctx context.Context) (ports.HostFence, error) {
	f, err := l.auth.CurrentFence(ctx, liveMacHost)
	if err == nil && f == nil {
		err = errors.New("the Mac is not configured")
	}
	if err != nil {
		return ports.HostFence{}, err
	}
	return *f, nil
}

func (l *liveMac) Known(host string) (bool, bool) {
	st, ok := l.mgr.StatusOf(host)
	return ok && st.Connected, ok
}

func (l *liveMac) Exec(ctx context.Context, _ string, script string, stdin []byte) (int, string, error) {
	fence, err := l.fence(ctx)
	if err != nil {
		return 0, "", err
	}
	res, err := l.exec.Exec(ports.WithExecBudget(ctx, callMacExec), fence, hosts.RemotePathPrefix(os.Getenv("AGM_CALL_MAC_PATH"))+script, stdin)
	return res.ExitCode, res.Stdout, err
}

func (l *liveMac) OpenPane(ctx context.Context, _ string) (string, string, error) {
	fence, err := l.fence(ctx)
	if err != nil {
		return "", "", err
	}
	home, err := l.auth.Home(ctx, fence)
	if err != nil {
		return "", "", err
	}
	ws, pane, err := l.client().WorkspaceCreate(home, callMacLabel, map[string]string{})
	return ws.WorkspaceID, pane.PaneID, err
}

func (l *liveMac) Type(ctx context.Context, _ string, pane, line string) error {
	if err := l.client().PaneSendTextContext(ctx, pane, line); err != nil {
		return err
	}
	time.Sleep(callMacEnter)
	return l.client().PaneSendKeys(pane, []string{"Enter"})
}

func (l *liveMac) EndTunnel(mark string) { endCallTunnel(mark) }

func (l *liveMac) workspaces() ([]ports.HerdrWorkspaceInfo, error) {
	list, err := l.client().WorkspaceList()
	out := make([]ports.HerdrWorkspaceInfo, 0, len(list))
	for _, w := range list {
		label := ""
		if w.Label != nil {
			label = *w.Label
		}
		out = append(out, ports.HerdrWorkspaceInfo{ID: w.WorkspaceID, Label: label})
	}
	return out, err
}

func (l *liveMac) SweepPanes(context.Context, string) error {
	list, err := l.workspaces()
	for _, w := range list {
		if w.Label == callMacLabel {
			fmt.Printf("sweeping helper workspace %s\n", w.ID)
			err = errors.Join(err, l.client().WorkspaceClose(w.ID))
		}
	}
	return err
}

func (l *liveMac) ClosePane(_ context.Context, _ string, workspace string) error {
	list, err := l.workspaces()
	if err != nil {
		return err
	}
	if ours, open := callWorkspace(list, workspace); !open || !ours {
		return nil
	}
	return l.client().WorkspaceClose(workspace)
}

func (l *liveMac) Tunnel(ctx context.Context, host, socket string) (voicecall.MacTunnel, error) {
	entry, ok := l.auth.Resolve(host)
	if !ok {
		return nil, errors.New("the Mac is not configured")
	}
	tunnel, err := openCallTunnel(ctx, hostexec.SSH{}, entry.Cfg, hosts.ShortDir(l.slug, true), host, socket, nil)
	l.mu.Lock()
	l.tunnel = tunnel
	l.mu.Unlock()
	return tunnel, err
}

func (l *liveMac) BotPane(context.Context, voicecall.Owner) (string, string, error) {
	socket, ok := l.mgr.RemoteSocket(liveMacHost)
	if !ok {
		return "", "", errors.New("the Mac's Herdr socket is not known")
	}
	return l.pane, socket, nil
}

func (l *liveMac) Bot(context.Context, string) (voicecall.Bot, error) {
	return voicecall.Bot{Supported: true, RunID: liveMacRun, Running: true}, nil
}

func (l *liveMac) Lock(context.Context, string) (func(), error) { return func() {}, nil }

func (l *liveMac) Process(ctx context.Context, _, _ string) (voicecall.Process, error) {
	procs, err := l.client().PaneProcessInfoContext(ctx, l.pane)
	if err != nil {
		return voicecall.Process{}, err
	}
	for _, p := range procs {
		command := strings.Join(p.Argv, " ")
		if command == "" && p.Argv0 != nil {
			command = *p.Argv0
		}
		if p.Pid != nil && strings.HasPrefix(filepath.Base(strings.Fields(command + " -")[0]), "claude") {
			return voicecall.Process{PID: int(*p.Pid), Audio: true}, nil
		}
	}
	return voicecall.Process{}, fmt.Errorf("no running Claude Code was found in the pane: %d processes", len(procs))
}

func (l *liveMac) Screen(ctx context.Context, _, _ string) (string, error) {
	began := time.Now()
	read, err := l.client().PaneReadContext(ctx, l.pane, string(ports.PaneReadVisible), voiceCallScreenLines)
	took := time.Since(began)
	l.mu.Lock()
	l.reads++
	l.spent += took
	l.worst = max(l.worst, took)
	l.mu.Unlock()
	return read.Text, err
}

func (l *liveMac) Composer(ctx context.Context, id, run string) (string, error) {
	screen, err := l.Screen(ctx, id, run)
	if err != nil {
		return "", err
	}
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "❯"); ok {
			if strings.TrimSpace(rest) == "" {
				return "empty", nil
			}
			return "draft", nil
		}
	}
	return "unready", nil
}

func (l *liveMac) SendText(ctx context.Context, _, _, text string) error {
	return l.client().PaneSendTextContext(ctx, l.pane, text)
}

func (l *liveMac) SendKeys(_ context.Context, _, _ string, keys ...string) error {
	return l.client().PaneSendKeys(l.pane, keys)
}

type liveMacAudio struct{ mac *voicecall.Mac }

func (liveMacAudio) Ready(string) bool { return true }

func (a liveMacAudio) Open(ctx context.Context, owner voicecall.Owner, pid int) (voicecall.Device, error) {
	return a.mac.Open(ctx, liveMacHost, owner, pid)
}

func (l *liveMac) left(ctx context.Context, say func(string, ...any)) {
	const script = `d="$HOME/.config/agents-manager/voice-call"
echo "input: $(system_profiler SPAudioDataType 2>/dev/null | awk '/^ +[^ ].*:$/{name=$0} /Default Input Device: Yes/{gsub(/^ +|:$/,"",name); print name}')"
echo "helpers: $(ps -axo command= | grep -c '[a]gm-call-')"
echo "files: $(ls "$d" 2>/dev/null | tr '\n' ' ') bin: $(ls "$d/bin" 2>/dev/null | tr '\n' ' ')"
`
	code, out, err := l.Exec(ctx, liveMacHost, script, nil)
	say("on the Mac (exit %d, %v):\n%s", code, err, strings.TrimSpace(out))
	list, err := l.client().WorkspaceList()
	panes := 0
	for _, w := range list {
		if w.Label != nil && *w.Label == callMacLabel {
			panes++
		}
	}
	socks, _ := filepath.Glob(filepath.Join(hosts.ShortDir(l.slug, true), "call-*.sock"))
	say("helper workspaces: %d (%v), local tunnel sockets: %d", panes, err, len(socks))
}

func liveSpeech(t *testing.T) [][]byte {
	path := os.Getenv("AGM_CALL_MAC_SPEECH")
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if i := bytes.Index(raw, []byte("data")); bytes.HasPrefix(raw, []byte("RIFF")) && i > 0 {
		raw = raw[i+8:]
	}
	var frames [][]byte
	for len(raw) >= voicecall.FrameBytes {
		frames, raw = append(frames, raw[:voicecall.FrameBytes]), raw[voicecall.FrameBytes:]
	}
	return frames
}

func liveLoud(frame []byte) bool {
	var sum float64
	for i := 0; i+1 < len(frame); i += 2 {
		v := float64(int16(binary.LittleEndian.Uint16(frame[i:])))
		sum += v * v
	}
	return math.Sqrt(sum/float64(len(frame)/2)) > liveMacLoud
}

func TestVoiceCallOnARealMac(t *testing.T) {
	target, mode := os.Getenv("AGM_CALL_MAC_SSH"), os.Getenv("AGM_CALL_MAC_MODE")
	if target == "" || mode == "" {
		t.Skip("set AGM_CALL_MAC_SSH and AGM_CALL_MAC_MODE to run against a real Mac")
	}
	began := time.Now()
	say := func(format string, args ...any) {
		fmt.Printf("%7d ms  %s\n", time.Since(began).Milliseconds(), fmt.Sprintf(format, args...))
	}
	ctx := context.Background()
	l := startLiveMac(t, target)
	say("connected to the Mac")
	data := os.Getenv("AGM_CALL_MAC_DATA")
	if data == "" {
		data = t.TempDir()
	}
	mac := &voicecall.Mac{Dir: voicecall.Dir(data), Host: l, Helper: voicecall.MacHelper(), Timing: voicecall.DefaultMacTiming()}
	svc := &voicecall.Service{Bots: l, Audio: liveMacAudio{mac}, NewID: func() string { return "live" }, Timing: voicecall.DefaultTiming()}
	mac.HangUp = svc.HangUpLeftover

	switch mode {
	case "setup":
		ws, pane, err := l.client().WorkspaceCreate(os.Getenv("AGM_CALL_MAC_CWD"), liveMacTrial, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		say("trial workspace %s pane %s", ws.WorkspaceID, pane.PaneID)
		l.pane = pane.PaneID
		time.Sleep(time.Second)
		if err := l.Type(ctx, liveMacHost, pane.PaneID, os.Getenv("AGM_CALL_MAC_CLAUDE")); err != nil {
			t.Fatal(err)
		}
		for range 40 {
			time.Sleep(500 * time.Millisecond)
			if state, _ := l.Composer(ctx, "", ""); state == "empty" {
				break
			}
		}
		screen, _ := l.Screen(ctx, "", "")
		say("screen:\n%s", strings.TrimSpace(screen))
		return
	case "teardown":
		if err := l.client().WorkspaceClose(os.Getenv("AGM_CALL_MAC_WORKSPACE")); err != nil {
			t.Error(err)
		}
		l.left(ctx, say)
		return
	case "probe":
		proc, err := l.Process(ctx, "", "")
		say("Claude Code process: %+v %v", proc, err)
		for range 30 {
			if _, err := l.Screen(ctx, "", ""); err != nil {
				t.Fatal(err)
			}
		}
		say("screen reads: %d, mean %v, worst %v", l.reads, l.spent/time.Duration(l.reads), l.worst)
		l.left(ctx, say)
		return
	case "fallback":
		proc, err := l.Process(ctx, "", "")
		if err != nil {
			t.Fatal(err)
		}
		dev, err := mac.Open(ctx, liveMacHost, voicecall.Owner{BotID: liveMacBot, RunID: liveMacRun}, proc.PID)
		if err != nil {
			t.Fatal(err)
		}
		l.left(ctx, say)
		forget := fmt.Sprintf(`d="$HOME/.config/agents-manager/voice-call"
printf '{"saved_uid":"a-device-that-is-gone","virtual_uid":"BlackHole2ch_UID","claude_pid":%d,"helper_pid":1}' > "$d/saved-input.json"
`, proc.PID)
		if code, _, err := l.Exec(ctx, liveMacHost, forget, nil); code != 0 || err != nil {
			t.Errorf("the record was not rewritten: %d %v", code, err)
		}
		time.Sleep(time.Second)
		say("closing the helper's pane: %v", l.SweepPanes(ctx, liveMacHost))
		time.Sleep(1500 * time.Millisecond)
		l.left(ctx, say)
		code, out, err := l.Exec(ctx, liveMacHost, `d="$HOME/.config/agents-manager/voice-call"; "$d"/bin/agm-call-* restore --wait 2`, nil)
		say("restore (exit %d, %v): %s", code, err, strings.TrimSpace(out))
		l.left(ctx, say)
		dev.Close()
		say("recover: %v", mac.Recover(ctx))
		l.left(ctx, say)
		return
	case "recover":
		for try := 1; try <= 12; try++ {
			if mac.Recover(ctx) {
				say("recovered on try %d", try)
				break
			}
			say("not recovered yet (try %d)", try)
			time.Sleep(5 * time.Second)
		}
		l.left(ctx, say)
		return
	}

	l.left(ctx, say)
	speech := liveSpeech(t)
	call, link, no := svc.Start(ctx, liveMacBot)
	if no != nil {
		t.Fatal(no.Reason)
	}
	started := time.Now()
	sinceStart := func() int64 { return time.Since(started).Milliseconds() }
	var mu sync.Mutex
	frames, loud, firstLoud := 0, 0, int64(-1)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-call.SpeakerReady():
				for {
					frame, ok := call.Speaker()
					if !ok {
						break
					}
					mu.Lock()
					frames++
					if liveLoud(frame) {
						if loud++; firstLoud < 0 {
							firstLoud = sinceStart()
						}
					}
					mu.Unlock()
				}
			}
		}
	}()
	defer close(stop)
	listening := make(chan struct{})
	go func() {
		<-listening
		time.Sleep(1500 * time.Millisecond)
		silence := make([]byte, voicecall.FrameBytes)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			frame := silence
			if i < len(speech) {
				frame = speech[i]
			}
			if i == len(speech) && len(speech) > 0 {
				say("the test sentence was sent (%d frames), call at %d ms", len(speech), sinceStart())
			}
			call.Mic(link, frame, time.Now())
		}
	}()

	hold, _ := time.ParseDuration(os.Getenv("AGM_CALL_MAC_HOLD"))
	if hold == 0 {
		hold = 25 * time.Second
	}
	var act <-chan time.Time
	answered := time.NewTicker(500 * time.Millisecond)
	defer answered.Stop()
	limit := time.After(75 * time.Second)
	up := false
	for {
		select {
		case e := <-link.Events:
			say("call at %d ms: %+v", sinceStart(), e)
			if v, ok := e.(voicecall.View); ok && !up && v.State != voicecall.StateConnecting {
				up = true
				close(listening)
				act = time.After(hold)
			}
		case <-answered.C:
			if !up || mode != "normal" {
				continue
			}
			screen, _ := l.Screen(ctx, "", "")
			if i := strings.LastIndex(screen, "User (voice):"); i >= 0 && strings.Contains(screen[i:], "Claude (voice):") {
				mu.Lock()
				heard := loud
				mu.Unlock()
				if heard > 5 {
					say("understood and answered:\n%s", strings.TrimSpace(screen[i:min(len(screen), i+400)]))
					answered.Stop()
					act = time.After(3 * time.Second)
				}
			}
		case <-act:
			act = nil
			mu.Lock()
			say("speaker frames %d, loud %d, first loud at %d ms of the call", frames, loud, firstLoud)
			mu.Unlock()
			switch mode {
			case "cut":
				say("cutting the tunnel")
				l.mu.Lock()
				tunnel := l.tunnel
				l.mu.Unlock()
				tunnel.Close()
			case "kill":
				say("KILL %d", os.Getpid())
				signal.Ignore(syscall.SIGHUP)
				select {}
			default:
				say("hanging up")
				svc.HangUp(liveMacBot)
			}
		case <-link.Closed:
			say("ended at %d ms of the call: %+v", sinceStart(), link.Final())
			time.Sleep(time.Second)
			l.mu.Lock()
			say("screen reads during the call: %d, mean %v, worst %v", l.reads, l.spent/time.Duration(max(l.reads, 1)), l.worst)
			l.mu.Unlock()
			if mode == "cut" {
				for i := 0; i < 4; i++ {
					time.Sleep(5 * time.Second)
					l.left(ctx, say)
				}
				say("recover: %v", mac.Recover(ctx))
			}
			l.left(ctx, say)
			return
		case <-limit:
			say("giving up, hanging up")
			svc.HangUp(liveMacBot)
			limit = nil
		}
	}
}
