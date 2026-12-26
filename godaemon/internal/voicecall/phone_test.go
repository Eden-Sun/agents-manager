package voicecall

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakePhoneHost struct {
	mu       sync.Mutex
	bot      *PhoneBot
	login    *Refusal
	on       *Refusal
	onAfter  bool
	voice    error
	during   func()
	waiting  string
	offErr   error
	startErr error
	log      []string
	held     map[string]bool
	canStart bool
	n        int
	jobs     uint32
	noMode   bool
	recorded bool
}

func newPhoneHost() *fakePhoneHost {
	return &fakePhoneHost{bot: &PhoneBot{Supported: true, RunID: "r0", RunState: "running", Session: "s1"}, held: map[string]bool{}}
}

func (h *fakePhoneHost) set(edit func()) { h.mu.Lock(); defer h.mu.Unlock(); edit() }
func (h *fakePhoneHost) note(s string)   { h.log = append(h.log, s) }

func (h *fakePhoneHost) PhoneBot(_ context.Context, _, _ string) (*PhoneBot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.bot == nil {
		return nil, nil
	}
	b := *h.bot
	return &b, nil
}

func (h *fakePhoneHost) CheckLogin(context.Context, string) *Refusal {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.note("check")
	return h.login
}

func (h *fakePhoneHost) OwnMode(context.Context, string, string) (string, *Refusal) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.noMode {
		return "", &Refusal{Reason: RefuseModeUnreadable}
	}
	return ModePlan, nil
}

func (h *fakePhoneHost) SwitchOn(_ context.Context, _, from string, jobs uint32, launching func(string) error) *Refusal {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.note("on " + from)
	h.jobs = jobs
	if h.on != nil && !h.onAfter {
		return h.on
	}
	if err := launching("p1"); err != nil {
		return &Refusal{EndRefused, err.Error()}
	}
	if h.on != nil {
		h.bot = &PhoneBot{Supported: true, LastRun: "p1", LastState: "exited"}
		return h.on
	}
	h.bot = &PhoneBot{Supported: true, RunID: "p1", RunState: "running", Session: "s1"}
	return nil
}

func (h *fakePhoneHost) OnVoiceLogin(context.Context, string, string) error {
	if h.during != nil {
		h.during()
	}
	return h.voice
}

func (h *fakePhoneHost) SwitchOff(_ context.Context, _, run, session string, force bool) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting != "" && !force {
		return h.waiting, nil
	}
	h.note("off " + run + " " + session)
	if h.offErr != nil {
		return "", h.offErr
	}
	h.normal()
	return "", nil
}

func (h *fakePhoneHost) normal() {
	h.n++
	h.bot = &PhoneBot{Supported: true, RunID: "n" + string(rune('0'+h.n)), RunState: "running", Session: "s1"}
}

func (h *fakePhoneHost) StartNormal(_ context.Context, _, session string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.note("start " + session)
	if h.startErr != nil {
		return h.startErr
	}
	h.normal()
	return nil
}

func (h *fakePhoneHost) Hold(id string, held, canStart bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held[id], h.canStart = held, canStart
}
func (h *fakePhoneHost) ModeRecorded(_ context.Context, _, run string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.recorded && run == "p1", nil
}
func (h *fakePhoneHost) Flush(string)   { h.mu.Lock(); defer h.mu.Unlock(); h.note("flush") }
func (h *fakePhoneHost) Stopped(string) { h.mu.Lock(); defer h.mu.Unlock(); h.note("stopped") }
func (h *fakePhoneHost) Changed(string) {}

func (h *fakePhoneHost) did() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.log, ", ")
}

func newPhone(t *testing.T, h *fakePhoneHost) *Phone {
	t.Helper()
	p := NewPhone(t.TempDir(), h)
	p.Poll = 0
	return p
}

func mode(p *Phone) string { s, _ := p.View("b1", nil)["mode"].(string); return s }

func settled(t *testing.T, p *Phone, h *fakePhoneHost) {
	t.Helper()
	if _, err := os.Stat(p.path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record is still there: %v", err)
	}
	if mode(p) != PhoneOff || h.held["b1"] {
		t.Fatalf("still in phone mode: %s, held %v", mode(p), h.held)
	}
}

func enter(t *testing.T, p *Phone) {
	t.Helper()
	if run, no := p.Enter(context.Background(), "b1", 0); no != nil || run != "p1" || mode(p) != PhoneOn {
		t.Fatalf("%s %+v %s", run, no, mode(p))
	}
}

func TestTheJobsTheUserAgreedToStopReachTheSwitchOnce(t *testing.T) {
	h := newPhoneHost()
	h.on = &Refusal{RefuseBackgroundJobs, "4"}
	p := newPhone(t, h)
	if _, no := p.Enter(context.Background(), "b1", 3); no == nil || no.Reason != RefuseBackgroundJobs || no.Detail != "4" || h.jobs != 3 || mode(p) != PhoneOff {
		t.Fatalf("%+v, told %d, %s", no, h.jobs, mode(p))
	}
	if _, no := p.Enter(context.Background(), "b1", 0); no == nil || h.jobs != 0 {
		t.Fatalf("the next dial kept the answer: %+v %d", no, h.jobs)
	}
}

func TestTheBotsOwnModeIsKeptForItsReturn(t *testing.T) {
	h := newPhoneHost()
	p := newPhone(t, h)
	h.noMode = true
	if _, no := p.Enter(context.Background(), "b1", 0); no == nil || no.Reason != RefuseModeUnreadable || h.did() != "check, flush" || mode(p) != PhoneOff {
		t.Fatalf("%+v %s", no, h.did())
	}
	h.noMode = false
	ctx := context.Background()
	own := func(p *Phone, bot, session, want string) {
		t.Helper()
		if got := p.OwnMode(ctx, bot, session); got != want {
			t.Fatalf("%s %s: %q, want %q", bot, session, got, want)
		}
	}
	own(p, "b1", "s1", "")
	enter(t, p)
	own(p, "b1", "s1", ModePlan)
	own(p, "b2", "other", "")
	p.Exit("b1")
	h.set(func() { h.bot = &PhoneBot{LastRun: "p1", LastState: "stopped", Session: "cleared"} })
	p.tick(ctx)
	settled(t, p, h)
	next := &Phone{Dir: p.Dir, Host: h, mode: PhoneOff, wake: make(chan struct{}, 1)}
	next.Load()
	for range 2 {
		own(next, "b1", "s1", ModePlan)
		own(next, "b1", "cleared", ModePlan)
	}
	h.set(func() { h.recorded = true })
	own(next, "b1", "s1", "")
	h.set(func() { h.recorded = false })
	own(next, "b1", "s1", "")
	own(next, "b1", "cleared", ModePlan)
	if st, err := os.Stat(next.Dir + "/" + ownModesFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	if err := os.WriteFile(next.Dir+"/"+ownModesFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	own(next, "b1", "cleared", "")
	h.set(func() { h.bot = &PhoneBot{Supported: true, RunID: "r0", RunState: "running", Session: "s1"} })
	if _, no := next.Enter(ctx, "b1", 0); no == nil || mode(next) == PhoneOn {
		t.Fatalf("a call began without a place to keep the mode: %+v", no)
	}
}

func TestPhoneModeGoesOnAndBack(t *testing.T) {
	h := newPhoneHost()
	p := newPhone(t, h)
	enter(t, p)
	if !h.held["b1"] {
		t.Fatal("queued work is not held")
	}
	if _, no := p.Enter(context.Background(), "b2", 0); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("a second bot: %+v", no)
	}
	p.tick(context.Background())
	if h.did() != "check, on r0" {
		t.Fatalf("the bot was moved during the call: %s", h.did())
	}
	p.Exit("b1")
	h.set(func() { h.waiting = WaitPermission })
	p.tick(context.Background())
	if v := p.View("b1", nil); v["mode"] != PhoneOn || v["waiting"] != WaitPermission || !h.held["b1"] {
		t.Fatalf("%v", v)
	}
	if run, no := p.Enter(context.Background(), "b1", 0); no != nil || run != "p1" {
		t.Fatalf("a second call: %s %+v", run, no)
	}
	p.Exit("b1")
	h.set(func() { h.waiting = "" })
	p.tick(context.Background())
	settled(t, p, h)
	p.tick(context.Background())
	if h.did() != "check, on r0, off p1 s1, flush" {
		t.Fatal(h.did())
	}
}

func TestPhoneModeRefusesBeforeAnythingStops(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(h *fakePhoneHost)
		want string
	}{
		{"unsupported", func(h *fakePhoneHost) { h.bot.Supported = false }, RefuseNotSupported},
		{"gone", func(h *fakePhoneHost) { h.bot = nil }, RefuseNotSupported},
		{"stopped", func(h *fakePhoneHost) { h.bot.RunID = "" }, RefuseNotRunning},
		{"no conversation", func(h *fakePhoneHost) { h.bot.Session = "" }, RefuseNoConversation},
		{"login not used", func(h *fakePhoneHost) { h.login = &Refusal{Reason: RefuseLoginUnusable} }, RefuseLoginUnusable},
		{"working", func(h *fakePhoneHost) { h.on = &Refusal{Reason: RefuseWorking} }, RefuseWorking},
	} {
		h := newPhoneHost()
		c.edit(h)
		p := newPhone(t, h)
		if _, no := p.Enter(context.Background(), "b1", 0); no == nil || no.Reason != c.want {
			t.Errorf("%s: %+v", c.name, no)
		}
		settled(t, p, h)
		p.tick(context.Background())
		if got := h.did(); strings.Contains(got, "off") || strings.Contains(got, "start") {
			t.Errorf("%s: %s", c.name, got)
		}
	}
}

func TestAFailedSwitchGoesBackToTheOriginalSession(t *testing.T) {
	for name, edit := range map[string]func(h *fakePhoneHost){
		"did not start":   func(h *fakePhoneHost) { h.on, h.onAfter = &Refusal{EndRefused, "boom"}, true },
		"wrong login":     func(h *fakePhoneHost) { h.voice = errors.New("not the voice login") },
		"stopped, no run": func(h *fakePhoneHost) { h.on = &Refusal{EndRefused, "boom"}; h.bot.RunState = "running" },
	} {
		h := newPhoneHost()
		edit(h)
		p := newPhone(t, h)
		if name == "stopped, no run" {
			calls := 0
			p.Host = hookHost{h, func() {
				if calls++; calls == 2 {
					h.set(func() { h.bot = &PhoneBot{Supported: true, LastRun: "r0", LastState: "exited"} })
				}
			}}
		}
		if _, no := p.Enter(context.Background(), "b1", 0); no == nil || no.Reason != EndSwitchFailed || no.Detail == "" {
			t.Fatalf("%s: %+v", name, no)
		}
		p.tick(context.Background())
		settled(t, p, h)
		if got := h.did(); !strings.Contains(got, "s1") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

type hookHost struct {
	*fakePhoneHost
	before func()
}

func (h hookHost) PhoneBot(ctx context.Context, id, run string) (*PhoneBot, error) {
	h.before()
	return h.fakePhoneHost.PhoneBot(ctx, id, run)
}

func TestPhoneModeEndsHoweverTheBotStopped(t *testing.T) {
	for _, c := range []struct {
		name string
		bot  *PhoneBot
		want string
	}{
		{"the CLI crashed", &PhoneBot{LastRun: "p1", LastState: "exited"}, "start s1, flush"},
		{"the user stopped it", &PhoneBot{LastRun: "p1", LastState: "stopped"}, "flush, stopped"},
		{"the user restarted it", &PhoneBot{RunID: "x", RunState: "running", Session: "s1"}, "flush"},
		{"deleted", nil, "flush"},
	} {
		h := newPhoneHost()
		p := newPhone(t, h)
		enter(t, p)
		p.Exit("b1")
		h.set(func() { h.bot, h.log = c.bot, nil })
		p.tick(context.Background())
		settled(t, p, h)
		if h.did() != c.want {
			t.Errorf("%s: %s", c.name, h.did())
		}
	}
}

func TestADaemonRestartAtAnyStepReturnsTheBot(t *testing.T) {
	for _, c := range []struct {
		name string
		bot  *PhoneBot
		run  bool
		want string
	}{
		{"before the stop", &PhoneBot{RunID: "r0", RunState: "running", Session: "s1"}, false, "flush"},
		{"between stop and start", &PhoneBot{LastRun: "r0", LastState: "exited"}, false, "start s1, flush"},
		{"in phone mode", &PhoneBot{RunID: "p1", RunState: "running", Session: "s1"}, true, "off p1 s1, flush"},
		{"phone run died", &PhoneBot{LastRun: "p1", LastState: "exited"}, true, "start s1, flush"},
		{"recovered as a normal run", &PhoneBot{RunID: "x", RunState: "running", Session: "s1"}, true, "flush"},
	} {
		h := newPhoneHost()
		p := newPhone(t, h)
		p.st = &phoneState{BotID: "b1", FromRun: "r0", Session: "s1", Switched: c.run}
		if c.run {
			p.st.Run = "p1"
		}
		if err := p.saveLocked(); err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(p.path()); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%v %v", st, err)
		}
		next := &Phone{Dir: p.Dir, Host: h, mode: PhoneOff, wake: make(chan struct{}, 1)}
		next.Load()
		if mode(next) != PhoneReturning || !h.held["b1"] {
			t.Fatalf("%s: %s", c.name, mode(next))
		}
		if _, no := next.Enter(context.Background(), "b1", 0); no == nil || no.Reason != RefuseSwitching {
			t.Fatalf("%s: a call began before the return: %+v", c.name, no)
		}
		h.set(func() { h.bot = &PhoneBot{Settling: true} })
		next.tick(context.Background())
		if h.did() != "" {
			t.Fatalf("%s: raced the restart recovery: %s", c.name, h.did())
		}
		h.set(func() { h.bot = c.bot })
		next.tick(context.Background())
		settled(t, next, h)
		if h.did() != c.want {
			t.Errorf("%s: %s", c.name, h.did())
		}
	}
}

func TestAnUnreadableRecordIsReportedNotGuessed(t *testing.T) {
	for _, body := range []string{"", "{", `{"bot_id":"b1"}`, "[]"} {
		h := newPhoneHost()
		p := newPhone(t, h)
		if err := os.MkdirAll(p.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.path(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		p.Load()
		p.tick(context.Background())
		if v := p.View("b9", nil); v["ready"] != false || v["reason"] != RefuseStateUnreadable || v["detail"] == nil {
			t.Fatalf("%q: %v", body, v)
		}
		if _, no := p.Enter(context.Background(), "b1", 0); no == nil || no.Reason != RefuseStateUnreadable {
			t.Fatalf("%q: %+v", body, no)
		}
		if _, err := os.Stat(p.path()); err != nil || h.did() != "" || len(h.held) != 0 {
			t.Fatalf("%q: %v %s", body, err, h.did())
		}
	}
}

func TestAStuckReturnIsShownAndCanBeRetried(t *testing.T) {
	h := newPhoneHost()
	p := newPhone(t, h)
	enter(t, p)
	p.Exit("b1")
	h.set(func() { h.offErr = errors.New("herdr is gone") })
	for range len(phoneRetries) {
		p.mu.Lock()
		p.retryAt = time.Time{}
		p.mu.Unlock()
		p.tick(context.Background())
	}
	v := p.View("b1", nil)
	if v["mode"] != PhoneStuck || v["detail"] != "herdr is gone" || !h.held["b1"] || !h.canStart {
		t.Fatalf("%v", v)
	}
	before := h.did()
	p.tick(context.Background())
	if h.did() != before {
		t.Fatalf("kept trying: %s", h.did())
	}
	h.set(func() { h.offErr, h.waiting = nil, WaitPermission })
	if !p.Leave("b1") || p.Leave("b2") {
		t.Fatal("leave")
	}
	p.tick(context.Background())
	settled(t, p, h)
	if p.Leave("b1") {
		t.Fatal("there was nothing to leave")
	}
}

func TestLeaveDuringACallReturnsOnlyAfterItEnded(t *testing.T) {
	h := newPhoneHost()
	p := newPhone(t, h)
	enter(t, p)
	p.Leave("b1")
	p.tick(context.Background())
	if strings.Contains(h.did(), "off") {
		t.Fatal("the bot was restarted under the call")
	}
	if _, no := p.Enter(context.Background(), "b1", 0); no == nil || no.Reason != RefuseSwitching {
		t.Fatalf("%+v", no)
	}
	p.Exit("b1")
	p.tick(context.Background())
	settled(t, p, h)
}

func TestLeavingDuringTheSwitchNeverShowsPhoneModeOn(t *testing.T) {
	h := newPhoneHost()
	p := newPhone(t, h)
	h.during = func() {
		if !p.Leave("b1") || mode(p) != PhoneReturning {
			t.Errorf("leaving during the switch: %s", mode(p))
		}
	}
	if _, no := p.Enter(context.Background(), "b1", 0); no == nil || no.Reason != RefuseSwitching || mode(p) != PhoneReturning {
		t.Fatalf("%+v, mode %s", no, mode(p))
	}
	h.set(func() { h.waiting = WaitWork })
	p.tick(context.Background())
	settled(t, p, h)
	if h.did() != "check, on r0, off p1 s1, flush" {
		t.Fatal(h.did())
	}
}

func TestOnlyAStopByTheUserLeavesTheBotDown(t *testing.T) {
	stopped := &PhoneBot{LastRun: "p1", LastState: "stopped"}
	for _, c := range []struct {
		name string
		off  error
		bot  *PhoneBot
		want string
	}{
		{"the user stopped it while the return was starting", ErrRunChanged, stopped, "off p1 s1, flush, stopped"},
		{"the return stopped it and failed", errors.New("boom"), stopped, "off p1 s1, start s1, flush"},
	} {
		h := newPhoneHost()
		p := newPhone(t, h)
		enter(t, p)
		p.Exit("b1")
		h.set(func() { h.offErr, h.log = c.off, nil })
		p.Host = afterOff{h, func() { h.bot = c.bot }}
		p.tick(context.Background())
		p.mu.Lock()
		p.retryAt = time.Time{}
		p.mu.Unlock()
		p.tick(context.Background())
		settled(t, p, h)
		if h.did() != c.want {
			t.Errorf("%s: %s", c.name, h.did())
		}
	}
	h := newPhoneHost()
	p := newPhone(t, h)
	enter(t, p)
	p.markLeaving("b1")
	h.set(func() { h.bot, h.log = stopped, nil })
	next := &Phone{Dir: p.Dir, Host: h, mode: PhoneOff, wake: make(chan struct{}, 1)}
	next.Load()
	next.tick(context.Background())
	settled(t, next, h)
	if h.did() != "start s1, flush" {
		t.Fatalf("a return cut off by a daemon stop: %s", h.did())
	}
}

type afterOff struct {
	*fakePhoneHost
	then func()
}

func (h afterOff) SwitchOff(ctx context.Context, id, run, session string, force bool) (string, error) {
	waiting, err := h.fakePhoneHost.SwitchOff(ctx, id, run, session, force)
	h.set(h.then)
	return waiting, err
}
