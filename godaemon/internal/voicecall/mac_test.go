//go:build unix

package voicecall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(b)
}

func (l *lockedLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

type fakeMac struct {
	t      *testing.T
	home   string
	path   string
	mu     sync.Mutex
	up     bool
	known  bool
	seen   []string
	panes  map[string]*exec.Cmd
	closed []string
	links  int
	noType bool
	ended  []string
	stray  []string
	swept  int
	during func(step string)
}

var okChecks = map[string]string{"microphone": "ok", "audio_capture": "unknown", "blackhole": "ok", "process_tap": "ok"}

func with(checks map[string]string, name, value string) map[string]string {
	out := map[string]string{}
	for k, v := range checks {
		out[k] = v
	}
	out[name] = value
	return out
}

func newMac(t *testing.T, plan fakePlan) (*Service, *fakeBots, *Mac, *fakeMac) {
	t.Helper()
	home, err := os.MkdirTemp("", "mac")
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(home, "stub")
	if err := errors.Join(os.Mkdir(stub, 0o700), os.WriteFile(filepath.Join(stub, "uname"), []byte("#!/bin/sh\necho Darwin\n"), 0o700), os.WriteFile(filepath.Join(stub, "sysctl"), []byte("#!/bin/sh\necho 1\n"), 0o700)); err != nil {
		t.Fatal(err)
	}
	f := &fakeMac{t: t, home: home, path: stub + ":" + os.Getenv("PATH"), up: true, known: true, panes: map[string]*exec.Cmd{}}
	t.Cleanup(func() {
		for ws := range f.panes {
			_ = f.ClosePane(context.Background(), "", ws)
		}
		_ = os.RemoveAll(home)
	})
	if plan.V == 0 {
		plan.V = 1
	}
	if plan.Check == nil {
		plan.Check = okChecks
	}
	if plan.Ready == nil {
		plan.Ready = okChecks
	}
	f.plan(plan)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := fmt.Sprintf("#!/bin/sh\n%s='%s' exec '%s' \"$@\"\n", fakeHelperEnv, home, self)
	mac := &Mac{Dir: filepath.Join(home, "daemon"), Host: f, Helper: []byte(helper), Timing: MacTiming{
		Settle: time.Millisecond, Socket: 4 * time.Second, Reply: 4 * time.Second, Open: 4 * time.Second, Silence: time.Second, Bye: 2 * time.Second,
	}}
	b := newBots()
	b.onEnter = func(b *fakeBots) { b.line = "✔ Call · listening"; f.record(true) }
	b.onHangUp = func() { f.record(false) }
	s, _ := newService(b)
	s.Audio = macOnly{mac}
	mac.HangUp = s.HangUpLeftover
	return s, b, mac, f
}

type macOnly struct{ m *Mac }

func (a macOnly) Ready(string) bool { return true }

func (a macOnly) Open(ctx context.Context, o Owner, pid int) (Device, error) {
	return a.m.Open(ctx, "mac", o, pid)
}

func (f *fakeMac) plan(p fakePlan) {
	raw, err := json.Marshal(p)
	if err == nil {
		err = os.WriteFile(filepath.Join(f.home, "plan.json"), raw, 0o600)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeMac) record(on bool) {
	path := filepath.Join(f.home, "recording")
	if on {
		_ = os.WriteFile(path, nil, 0o600)
	} else {
		_ = os.Remove(path)
	}
}

func (f *fakeMac) log() string {
	raw, _ := os.ReadFile(filepath.Join(f.home, "helper.log"))
	return string(raw)
}

func (f *fakeMac) root() string { return filepath.Join(f.home, ".config/agents-manager/voice-call") }

func (f *fakeMac) Known(string) (bool, bool) { f.mu.Lock(); defer f.mu.Unlock(); return f.up, f.known }

func (f *fakeMac) setUp(up bool) { f.mu.Lock(); defer f.mu.Unlock(); f.up = up }

func (f *fakeMac) shell(ctx context.Context, script string) *exec.Cmd {
	f.mu.Lock()
	f.seen = append(f.seen, script)
	f.mu.Unlock()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + f.home, "PATH=" + f.path, "GOCOVERDIR=" + f.home}
	return cmd
}

func (f *fakeMac) reached(step string) {
	if f.during != nil {
		f.during(step)
	}
}

func (f *fakeMac) Exec(ctx context.Context, _, script string, stdin []byte) (int, string, error) {
	if up, _ := f.Known(""); !up {
		return 0, "", errors.New("ssh failed")
	}
	cmd := f.shell(ctx, script)
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.Output()
	f.reached(script)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(out), nil
	}
	return 0, string(out), err
}

func (f *fakeMac) OpenPane(context.Context, string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ws := fmt.Sprintf("w%d", len(f.panes)+1)
	f.panes[ws] = nil
	f.reached("pane")
	return ws, ws + ":p1", nil
}

func (f *fakeMac) Type(_ context.Context, _, pane, line string) error {
	if f.noType {
		return nil
	}
	cmd := f.shell(context.Background(), line)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.panes[strings.TrimSuffix(pane, ":p1")] = cmd
	f.reached("type")
	return nil
}

func (f *fakeMac) ClosePane(_ context.Context, _, ws string) error {
	f.mu.Lock()
	cmd, open := f.panes[ws]
	f.panes[ws] = nil
	if open {
		f.closed = append(f.closed, ws)
	}
	f.mu.Unlock()
	if cmd != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
		_ = cmd.Wait()
	}
	return nil
}

type fakeTunnel struct {
	f    *fakeMac
	path string
	once sync.Once
}

func (f *fakeMac) Tunnel(_ context.Context, _, socket string) (MacTunnel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.links++
	f.reached("tunnel")
	return &fakeTunnel{f: f, path: socket}, nil
}

func (t *fakeTunnel) Dial(ctx context.Context) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", t.path)
}

func (t *fakeTunnel) Mark() string { return "tunnel:" + t.path }

func (f *fakeMac) EndTunnel(mark string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = append(f.ended, mark)
}

func (f *fakeMac) SweepPanes(context.Context, string) error {
	f.mu.Lock()
	stray := f.stray
	f.stray = nil
	f.swept += len(stray)
	f.mu.Unlock()
	for _, ws := range stray {
		_ = f.ClosePane(context.Background(), "", ws)
	}
	return nil
}

func (t *fakeTunnel) Close() {
	t.once.Do(func() { t.f.mu.Lock(); t.f.links--; t.f.mu.Unlock() })
}

func (f *fakeMac) BotPane(context.Context, Owner) (string, string, error) {
	return "bot:p1", "/run/herdr.sock", nil
}

func (f *fakeMac) nothingLeft(m *Mac) {
	f.t.Helper()
	dirs, _ := filepath.Glob(filepath.Join(f.root(), "call.*"))
	if len(dirs) != 0 {
		f.t.Errorf("call directories left on the Mac: %v", dirs)
	}
	if files := m.recordFiles(); len(files) != 0 {
		f.t.Errorf("the record is still there: %v", files)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for ws, cmd := range f.panes {
		if cmd != nil {
			f.t.Errorf("pane %s is still open", ws)
		}
	}
	if f.links != 0 {
		f.t.Errorf("%d ssh connections left", f.links)
	}
}

func startMac(t *testing.T, s *Service) (*Call, *Link) {
	t.Helper()
	c, l, no := s.Start(context.Background(), "b1")
	if no != nil {
		t.Fatalf("refused: %+v", no)
	}
	return c, l
}

func finalOf(t *testing.T, l *Link) Ended {
	t.Helper()
	select {
	case <-l.Closed:
		return l.Final()
	case <-time.After(15 * time.Second):
		t.Fatal("the call did not end")
		return Ended{}
	}
}

func onTheMac(t *testing.T, l *Link) {
	t.Helper()
	limit := time.After(15 * time.Second)
	for {
		select {
		case e := <-l.Events:
			if v, ok := e.(View); ok && v.State == StateListening {
				return
			}
		case <-l.Closed:
			t.Fatalf("ended early: %+v", l.Final())
		case <-limit:
			t.Fatal("never listening")
		}
	}
}

func TestACallOnAMacCarriesAudioBothWaysAndLeavesNothingBehind(t *testing.T) {
	var logged lockedLog
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(old)
	s, b, mac, f := newMac(t, fakePlan{})
	c, l := startMac(t, s)
	onTheMac(t, l)
	frame := bytes.Repeat([]byte{0x21}, FrameBytes)
	heard := false
	for end := time.Now().Add(5 * time.Second); !heard && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		c.Mic(l, bytes.Clone(frame), time.Now())
		for {
			got, ok := c.Speaker()
			if !ok {
				break
			}
			heard = heard || got[0] == 0x21^0xff && got[1] == 0x21
		}
	}
	if !heard {
		t.Error("the phone's voice did not travel to the Mac and back")
	}
	c.End(EndHangup, "")
	if end := finalOf(t, l); end.Reason != EndHangup || end.Stuck {
		t.Errorf("%+v", end)
	}
	if keys := b.sent(); keys[len(keys)-1] != "ctrl+x h" {
		t.Errorf("keys %v", keys)
	}
	f.nothingLeft(mac)
	log := f.log()
	for end := time.Now().Add(5 * time.Second); !strings.Contains(log, "bye stopped") && time.Now().Before(end); log = f.log() {
		time.Sleep(5 * time.Millisecond)
	}
	for _, want := range []string{"claude 4242", "open bot:p1 /run/herdr.sock", "stop\n", "bye stopped"} {
		if !strings.Contains(log, want) {
			t.Errorf("the helper did not see %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "bad") {
		t.Errorf("the helper saw a frame or file outside the contract:\n%s", log)
	}
	if secret := regexp.MustCompile(`[0-9a-f]{64}`).FindString(strings.ReplaceAll(strings.Join(f.seen, "\n"), mac.sum(), "") + logged.String()); secret != "" {
		t.Error("the call's token is in a command or in the log")
	}
}

func TestTheHelperIsInstalledOnceAndReplacedWhenItDiffers(t *testing.T) {
	_, _, mac, f := newMac(t, fakePlan{})
	ctx := context.Background()
	helper, err := mac.ensure(ctx, "mac")
	if err != nil {
		t.Fatal(err)
	}
	installs := func() (n int) {
		for _, s := range f.seen {
			if s == mac.installScript() {
				n++
			}
		}
		return n
	}
	if _, err := mac.ensure(ctx, "mac"); err != nil || installs() != 1 {
		t.Fatalf("%v, installed %d times", err, installs())
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho tampered\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(filepath.Dir(helper), "agm-call-0000000000000000")
	if err := os.WriteFile(old, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := mac.ensure(ctx, "mac"); err != nil || installs() != 2 {
		t.Fatalf("%v, installed %d times", err, installs())
	}
	if raw, _ := os.ReadFile(helper); !bytes.Equal(raw, mac.Helper) {
		t.Error("a changed helper was run")
	}
	left, _ := os.ReadDir(filepath.Dir(helper))
	if len(left) != 1 {
		t.Errorf("files left beside the helper: %v", left)
	}
	if fi, err := os.Stat(helper); err != nil || fi.Mode().Perm() != 0o700 {
		t.Error("the helper is not private", err)
	}
}

func TestEachReasonAMacCannotTakeACallIsNamedBeforeAnythingIsTyped(t *testing.T) {
	for name, c := range map[string]struct {
		plan fakePlan
		edit func(m *Mac, f *fakeMac)
		want string
	}{
		"host offline":        {edit: func(_ *Mac, f *fakeMac) { f.up = false }, want: RefuseMacOffline},
		"BlackHole missing":   {plan: fakePlan{Check: with(okChecks, "blackhole", "missing")}, want: RefuseMacBlackHole},
		"macOS too old":       {plan: fakePlan{Check: with(okChecks, "process_tap", "missing")}, want: RefuseMacOld},
		"microphone denied":   {plan: fakePlan{Ready: with(okChecks, "microphone", "missing")}, want: RefuseMacMicrophone},
		"system audio denied": {plan: fakePlan{Ready: with(okChecks, "audio_capture", "missing")}, want: RefuseMacCapture},
		"another app records": {plan: fakePlan{Fail: "input_busy"}, want: RefuseMacInputBusy},
		"input not switched":  {plan: fakePlan{Fail: "input_refused"}, want: RefuseMacInput},
		"Claude is gone":      {plan: fakePlan{Fail: "claude_not_found"}, want: RefuseNotRunning},
		"another helper runs": {plan: fakePlan{Fail: "call_running"}, want: RefuseEnding},
		"audio did not start": {plan: fakePlan{Fail: "feed_failed"}, want: EndAudioFailed},
		"an unknown code":     {plan: fakePlan{Fail: "surprise"}, want: RefuseMacStart},
		"another version":     {plan: fakePlan{V: 2}, want: RefuseMacStart},
		"token refused":       {plan: fakePlan{Refuse: true}, want: RefuseMacStart},
		"helper never starts": {edit: func(m *Mac, f *fakeMac) { f.noType, m.Timing.Socket = true, 100*time.Millisecond }, want: RefuseMacStart},
		"an Intel Mac": {edit: func(_ *Mac, f *fakeMac) {
			_ = os.WriteFile(filepath.Join(f.home, "stub/sysctl"), []byte("#!/bin/sh\necho 'unknown oid' >&2; exit 1\n"), 0o700)
		}, want: RefuseMacIntel},
		"not a Mac": {edit: func(_ *Mac, f *fakeMac) {
			_ = os.WriteFile(filepath.Join(f.home, "stub/uname"), []byte("#!/bin/sh\necho Linux\n"), 0o700)
		}, want: RefuseNotSupported},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b, mac, f := newMac(t, c.plan)
			if c.edit != nil {
				c.edit(mac, f)
			}
			_, l := startMac(t, s)
			if end := finalOf(t, l); end.Reason != c.want {
				t.Errorf("%+v", end)
			}
			if keys := b.sent(); len(keys) != 0 {
				t.Errorf("keys were pressed: %v", keys)
			}
			f.nothingLeft(mac)
		})
	}
}

func TestWhatEndsACallOnTheMacIsNamedAndClaudeIsHungUp(t *testing.T) {
	for name, c := range map[string]struct {
		plan fakePlan
		want string
	}{
		"someone chose another microphone": {fakePlan{Bye: "input_changed"}, EndMacInput},
		"BlackHole went away":              {fakePlan{Bye: "device_lost"}, EndMacDevice},
		"no sound from the helper":         {fakePlan{Mute: true}, EndMacLink},
		"a frame outside the contract":     {fakePlan{Garbage: "\x07\x00\x00\x01\x00\x00\x00\x00x"}, EndMacLink},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b, mac, f := newMac(t, c.plan)
			_, l := startMac(t, s)
			if end := finalOf(t, l); end.Reason != c.want || end.Stuck {
				t.Errorf("%+v", end)
			}
			if b.shown() {
				t.Error("Claude is still on the call")
			}
			for end := time.Now().Add(5 * time.Second); !mac.Recover(context.Background()) && time.Now().Before(end); {
				time.Sleep(20 * time.Millisecond)
			}
			f.nothingLeft(mac)
		})
	}
}

func TestAHangUpWhileTheMacIsStillStartingEndsAtOnce(t *testing.T) {
	for name, step := range map[string]func(m *Mac) string{
		"the helper is looked for": (*Mac).lookScript,
		"the helper is installed":  (*Mac).installScript,
		"the call is prepared":     func(*Mac) string { return macBeginScript },
		"the pane opens":           func(*Mac) string { return "pane" },
		"the tunnel opens":         func(*Mac) string { return "tunnel" },
		"the helper starts":        func(*Mac) string { return "type" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b, mac, f := newMac(t, fakePlan{Slow: 60000})
			mac.Timing.Socket = time.Minute
			at, once := step(mac), sync.Once{}
			f.during = func(now string) {
				if now == at {
					once.Do(func() {
						s.HangUp("b1")
						time.Sleep(50 * time.Millisecond)
					})
				}
			}
			c, l := startMac(t, s)
			if end := finalOf(t, l); end.Reason != EndHangup {
				t.Errorf("%+v", end)
			}
			<-c.done
			if len(b.sent()) != 0 || strings.Contains(f.log(), "claude") {
				t.Errorf("the call went on: keys %v, helper %s", b.sent(), f.log())
			}
			f.nothingLeft(mac)
			f.during = nil
			f.canCallAgain(s, mac)
		})
	}
}

func TestAHangUpDoesNotWaitForAnEarlierCallBeingSettled(t *testing.T) {
	s, _, mac, _ := newMac(t, fakePlan{})
	if err := mac.record(&macRecord{Host: "mac", Owner: Owner{BotID: "b1", RunID: "r1"}}); err != nil {
		t.Fatal(err)
	}
	busy, free, settled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	mac.HangUp = func(context.Context, Owner) bool { close(busy); <-free; return false }
	go func() { defer close(settled); mac.Recover(context.Background()) }()
	<-busy
	defer func() { close(free); <-settled }()
	c, l := startMac(t, s)
	c.End(EndHangup, "")
	if end := finalOf(t, l); end.Reason != EndHangup {
		t.Errorf("%+v", end)
	}
	<-c.done
	if _, live := s.ActiveCall(); live {
		t.Error("the call is still reserved")
	}
}

func (f *fakeMac) canCallAgain(s *Service, mac *Mac) {
	f.t.Helper()
	for end := time.Now().Add(5 * time.Second); !mac.Recover(context.Background()); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			f.t.Fatal("never settled")
		}
	}
	f.nothingLeft(mac)
	f.plan(fakePlan{V: 1, Check: okChecks, Ready: okChecks})
	c, l := startMac(f.t, s)
	onTheMac(f.t, l)
	c.End(EndHangup, "")
	finalOf(f.t, l)
	<-c.done
	f.nothingLeft(mac)
}

func TestACallEndedWhileTheMacSwitchesItsMicrophoneReleasesEverything(t *testing.T) {
	for name, fail := range map[string]string{"the switch works": "", "the switch fails": "input_busy"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b, mac, f := newMac(t, fakePlan{Opening: 500, Fail: fail})
			c, l := startMac(t, s)
			for end := time.Now().Add(10 * time.Second); !strings.Contains(f.log(), "open "); time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the helper was never asked to switch")
				}
			}
			c.End(EndHangup, "")
			if end := finalOf(t, l); end.Reason != EndHangup || len(b.sent()) != 0 {
				t.Errorf("%+v, keys %v", end, b.sent())
			}
			<-c.done
			f.canCallAgain(s, mac)
		})
	}
}

type noWrites struct{ net.Conn }

func (noWrites) Write([]byte) (int, error) { return 0, syscall.EPIPE }

func TestTheHelpersGoodbyeCountsWhenWritingFailsFirst(t *testing.T) {
	for name, act := range map[string]func(d *macDevice){
		"a microphone frame": func(d *macDevice) { _ = d.WriteMic(make([]byte, FrameBytes)) },
		"the stop message":   func(d *macDevice) { d.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, mac, f := newMac(t, fakePlan{})
			ours, helper := net.Pipe()
			defer func() { _ = helper.Close() }()
			tunnel, err := f.Tunnel(context.Background(), "mac", "x")
			if err != nil {
				t.Fatal(err)
			}
			d := &macDevice{m: mac, w: &macWire{conn: noWrites{ours}}, rec: &macRecord{Host: "mac"}, tunnel: tunnel, in: newRing(), done: make(chan struct{}), stuck: make(chan struct{})}
			go d.read()
			sent := make(chan error, 1)
			time.AfterFunc(50*time.Millisecond, func() {
				sent <- (&macWire{conn: helper}).control(map[string]any{"type": "bye", "reason": "input_changed", "input": InputOther})
			})
			act(d)
			if err := <-sent; err != nil {
				t.Fatal(err)
			}
			<-d.done
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.fault != EndMacInput || !d.bye || d.input != InputOther {
				t.Errorf("fault %q, confirmed %v, input %q", d.fault, d.bye, d.input)
			}
		})
	}
}

func TestAnotherMicrophoneChosenWhileConnectingReleasesEverything(t *testing.T) {
	s, b, mac, f := newMac(t, fakePlan{Bye: "input_changed"})
	s.Timing.Start = 10 * time.Second
	enter := b.onEnter
	b.onEnter = func(b *fakeBots) { b.line = "… Call · connecting…"; f.record(true) }
	c, l := startMac(t, s)
	if end := finalOf(t, l); end.Reason != EndMacInput {
		t.Errorf("%+v", end)
	}
	<-c.done
	if keys := b.sent(); !slices.Equal(keys, []string{"Enter", "ctrl+x h"}) || b.shown() {
		t.Errorf("Claude's call stays open, keys %v", keys)
	}
	f.nothingLeft(mac)
	b.set(func(b *fakeBots) { b.onEnter = enter })
	f.canCallAgain(s, mac)
}

func TestClaudeStillRecordingIsReportedAndSettledLater(t *testing.T) {
	s, b, mac, f := newMac(t, fakePlan{Restore: restoreRecording})
	b.noHangUp = true
	c, l := startMac(t, s)
	onTheMac(t, l)
	c.End(EndHangup, "")
	if end := finalOf(t, l); end.Reason != EndHangup || !end.Stuck {
		t.Fatalf("%+v", end)
	}
	if len(f.closed) != 0 {
		t.Error("the helper was killed while Claude still records")
	}
	if mac.Recover(context.Background()) {
		t.Error("settled although Claude still shows the call")
	}
	_, l = startMac(t, s)
	if end := finalOf(t, l); end.Reason != RefuseEnding {
		t.Errorf("a new call started over the old one: %+v", end)
	}
	b.set(func(b *fakeBots) { b.noHangUp, b.line = false, "" })
	f.record(false)
	if mac.Recover(context.Background()) {
		t.Error("settled although the helper says Claude still records")
	}
	f.plan(fakePlan{V: 1, Check: okChecks, Ready: okChecks})
	if !mac.Recover(context.Background()) {
		t.Error("not settled after Claude stopped")
	}
	f.nothingLeft(mac)
}

func TestACallLeftByAnotherDaemonIsSettledWhenTheMacIsBack(t *testing.T) {
	s, b, mac, f := newMac(t, fakePlan{})
	c, l := startMac(t, s)
	onTheMac(t, l)
	raw, err := os.ReadFile(mac.recordPath("mac"))
	if err != nil {
		t.Fatal(err)
	}
	c.End(EndHangup, "")
	finalOf(t, l)
	var rec macRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Workspace == "" || rec.Owner != (Owner{BotID: "b1", RunID: "r1"}) {
		t.Fatalf("%+v %v", rec, err)
	}
	if err := errors.Join(os.WriteFile(mac.recordPath("mac"), raw, 0o600), os.MkdirAll(rec.Dir, 0o700)); err != nil {
		t.Fatal(err)
	}
	b.set(func(b *fakeBots) { b.line, b.keys = "✔ Call · listening", nil })
	next := &Mac{Dir: mac.Dir, Host: f, Helper: mac.Helper, HangUp: s.HangUpLeftover, Timing: mac.Timing}
	f.setUp(false)
	if next.Recover(context.Background()) || len(b.sent()) != 0 {
		t.Error("settled while the Mac is offline")
	}
	f.setUp(true)
	for end := time.Now().Add(5 * time.Second); !next.Recover(context.Background()); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never settled")
		}
	}
	if keys := b.sent(); len(keys) == 0 || keys[0] != "ctrl+x h" || !strings.Contains(f.log(), "restore") {
		t.Errorf("keys %v, helper %s", keys, f.log())
	}
	f.nothingLeft(next)
}

func TestARecordOfARemovedMacIsDropped(t *testing.T) {
	_, _, mac, f := newMac(t, fakePlan{})
	if err := mac.record(&macRecord{Host: "mac", Owner: Owner{BotID: "b1", RunID: "r1"}, Dir: "/"}); err != nil {
		t.Fatal(err)
	}
	f.known, f.up = false, false
	if !mac.Recover(context.Background()) {
		t.Error("a Mac that is no longer configured blocks later calls")
	}
}

func TestOnlyACallDirectoryIsEverRemoved(t *testing.T) {
	_, _, mac, f := newMac(t, fakePlan{})
	for _, dir := range []string{"", "/", f.home, filepath.Join(f.home, "call.1"), filepath.Join(f.root(), "bin")} {
		if err := mac.clear(context.Background(), &macRecord{Host: "mac", Dir: dir}); err != nil {
			t.Error(err)
		}
	}
	if len(f.seen) != 0 {
		t.Errorf("ran %v", f.seen)
	}
}

func TestThePhoneIsToldWhenTheOldMicrophoneCouldNotBeRestored(t *testing.T) {
	for given, want := range map[string]string{"": "", "original": "", InputOther: InputOther, InputNone: InputNone, "anything else": ""} {
		s, _, mac, f := newMac(t, fakePlan{Input: given})
		c, l := startMac(t, s)
		onTheMac(t, l)
		c.End(EndHangup, "")
		if end := finalOf(t, l); end.Reason != EndHangup || end.Input != want {
			t.Errorf("helper said %q: %+v", given, end)
		}
		<-c.done
		f.nothingLeft(mac)
	}
}

func TestTheTunnelOfACallIsRecordedAndEndedWhenTheCallWasLeft(t *testing.T) {
	s, _, mac, f := newMac(t, fakePlan{})
	c, l := startMac(t, s)
	onTheMac(t, l)
	raw, err := os.ReadFile(mac.recordPath("mac"))
	if err != nil {
		t.Fatal(err)
	}
	var rec macRecord
	if err := json.Unmarshal(raw, &rec); err != nil || !strings.HasPrefix(rec.Tunnel, "tunnel:") || !strings.HasSuffix(rec.Tunnel, "/a.sock") {
		t.Fatalf("the tunnel is not in the record: %+v %v", rec, err)
	}
	c.End(EndHangup, "")
	finalOf(t, l)
	<-c.done
	f.mu.Lock()
	f.ended = nil
	f.mu.Unlock()
	if err := os.WriteFile(mac.recordPath("mac"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f.setUp(false)
	if mac.Recover(context.Background()) {
		t.Error("settled although the Mac is away")
	}
	f.mu.Lock()
	ended := slices.Clone(f.ended)
	f.mu.Unlock()
	if len(ended) == 0 || ended[0] != rec.Tunnel {
		t.Errorf("the left tunnel was not ended while the Mac is away: %v", ended)
	}
	f.setUp(true)
	if !mac.Recover(context.Background()) {
		t.Error("not settled")
	}
	f.nothingLeft(mac)
}

func TestHelperPanesLeftWithoutARecordAreSweptBeforeACallAndAfterIt(t *testing.T) {
	s, _, mac, f := newMac(t, fakePlan{})
	f.mu.Lock()
	f.panes["left1"], f.stray = nil, []string{"left1"}
	f.mu.Unlock()
	c, l := startMac(t, s)
	onTheMac(t, l)
	f.mu.Lock()
	swept, closed := f.swept, slices.Clone(f.closed)
	f.panes["left2"], f.stray = nil, []string{"left2"}
	f.mu.Unlock()
	if swept != 1 || !slices.Contains(closed, "left1") {
		t.Errorf("the pane left before the call was not swept: %d %v", swept, closed)
	}
	c.End(EndHangup, "")
	finalOf(t, l)
	<-c.done
	f.mu.Lock()
	swept, closed = f.swept, slices.Clone(f.closed)
	f.mu.Unlock()
	if swept != 2 || !slices.Contains(closed, "left2") {
		t.Errorf("the pane left during the call was not swept at its end: %d %v", swept, closed)
	}
	f.nothingLeft(mac)
}
