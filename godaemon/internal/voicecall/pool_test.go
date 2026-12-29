package voicecall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

type multiBots struct {
	mu   sync.Mutex
	bots map[string]*fakeBots
	err  map[string]error
}

func newMultiBots(ids ...string) *multiBots {
	m := &multiBots{bots: map[string]*fakeBots{}, err: map[string]error{}}
	for _, id := range ids {
		m.bots[id] = newBots()
	}
	return m
}

func (m *multiBots) get(id string) (*fakeBots, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.err[id]; e != nil {
		return nil, e
	}
	b := m.bots[id]
	if b == nil {
		return nil, errors.New("unknown bot")
	}
	return b, nil
}

func (m *multiBots) Bot(ctx context.Context, id string) (Bot, error) {
	b, err := m.get(id)
	if err != nil {
		return Bot{}, err
	}
	return b.Bot(ctx, id)
}

func (m *multiBots) Lock(ctx context.Context, id string) (func(), error) {
	b, err := m.get(id)
	if err != nil {
		return nil, err
	}
	return b.Lock(ctx, id)
}

func (m *multiBots) Process(ctx context.Context, id, runID string) (Process, error) {
	b, err := m.get(id)
	if err != nil {
		return Process{}, err
	}
	return b.Process(ctx, id, runID)
}

func (m *multiBots) Composer(ctx context.Context, id, runID string) (string, error) {
	b, err := m.get(id)
	if err != nil {
		return "", err
	}
	return b.Composer(ctx, id, runID)
}

func (m *multiBots) Screen(ctx context.Context, id, runID string) (string, error) {
	b, err := m.get(id)
	if err != nil {
		return "", err
	}
	return b.Screen(ctx, id, runID)
}

func (m *multiBots) SendText(ctx context.Context, id, runID, text string) error {
	b, err := m.get(id)
	if err != nil {
		return err
	}
	return b.SendText(ctx, id, runID, text)
}

func (m *multiBots) SendKeys(ctx context.Context, id, runID string, keys ...string) error {
	b, err := m.get(id)
	if err != nil {
		return err
	}
	return b.SendKeys(ctx, id, runID, keys...)
}

type multiAudio struct{}

func (multiAudio) Ready(string) bool { return true }

func (multiAudio) Open(context.Context, Owner, int) (Device, error) {
	return &fakeDevice{done: make(chan struct{})}, nil
}

func fastPool(bots Bots, hosts map[string]string) (*Pool, *sync.Mutex) {
	var mu sync.Mutex
	seq := 0
	t := DefaultTiming()
	t.Poll = 5 * time.Millisecond
	t.Dial = 5 * time.Millisecond
	t.Hidden = 30 * time.Millisecond
	t.Echo = 200 * time.Millisecond
	t.Ready = 200 * time.Millisecond
	t.Settle = 5 * time.Millisecond
	t.Talk = 10 * time.Millisecond
	t.Start = time.Second
	t.Rejoin = 200 * time.Millisecond
	t.Hold = 200 * time.Millisecond
	t.HangUp = 200 * time.Millisecond
	t.Retry = 20 * time.Millisecond
	t.RetryFor = time.Second
	p := &Pool{
		Bots:   bots,
		Audio:  multiAudio{},
		Timing: t,
		Local:  "host-a",
		NewID: func() string {
			mu.Lock()
			defer mu.Unlock()
			seq++
			return "call-" + string(rune('0'+seq))
		},
		HostOf: func(_ context.Context, botID string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			h, ok := hosts[botID]
			if !ok {
				return "", errors.New("unknown host")
			}
			return h, nil
		},
	}
	return p, &mu
}

func waitForState(t *testing.T, link *Link, want string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw, ok := <-link.Events:
			if !ok {
				t.Fatalf("events closed before %s, final=%+v", want, link.Final())
			}
			if v, ok := raw.(View); ok && v.Type == "state" && v.State == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", want)
		}
	}
}

func TestPoolTwoHostsConcurrentCallsAndSameHostRefused(t *testing.T) {
	bots := newMultiBots("bot-a", "bot-a2", "bot-b")
	hosts := map[string]string{"bot-a": "host-a", "bot-a2": "host-a", "bot-b": "host-b"}
	p, _ := fastPool(bots, hosts)

	cA, lA, no := p.Start(context.Background(), "bot-a")
	if no != nil {
		t.Fatalf("host-a start refused: %+v", no)
	}
	waitForState(t, lA, StateListening)

	if _, _, busy := p.Start(context.Background(), "bot-a2"); busy == nil || busy.Reason != RefuseBusy {
		t.Fatalf("same host second call = %+v, want call_busy", busy)
	}

	cB, lB, no := p.Start(context.Background(), "bot-b")
	if no != nil {
		t.Fatalf("host-b start refused: %+v", no)
	}
	waitForState(t, lB, StateListening)

	if !p.IsActive("bot-a") || !p.IsActive("bot-b") || p.IsActive("bot-a2") {
		t.Fatalf("IsActive mismatch: a=%v b=%v a2=%v", p.IsActive("bot-a"), p.IsActive("bot-b"), p.IsActive("bot-a2"))
	}
	active := p.ActiveCalls()
	if !slices.Contains(active, "bot-a") || !slices.Contains(active, "bot-b") {
		t.Fatalf("ActiveCalls = %v", active)
	}

	cA.End(EndHangup, "")
	<-cA.done
	if id, ok := p.ActiveCall(); !ok || id != "bot-b" {
		t.Fatalf("ActiveCall after ending host-a = (%q, %v), want (bot-b, true)", id, ok)
	}

	p.Shutdown(time.Second)
	<-cB.done
	if _, ok := p.ActiveCall(); ok {
		t.Fatal("ActiveCall still true after shutdown")
	}
}

func TestPoolMeetingHostAAndCallHostBAndShutdownEndsBoth(t *testing.T) {
	bots := newMultiBots("bot-a", "bot-a2", "bot-b")
	hosts := map[string]string{"bot-a": "host-a", "bot-a2": "host-a", "bot-b": "host-b"}
	p, _ := fastPool(bots, hosts)

	slot, ok := p.ReserveMeetingFor(context.Background(), "bot-a")
	if !ok {
		t.Fatal("ReserveMeetingFor host-a failed")
	}
	defer slot.Release()

	if _, _, busy := p.Start(context.Background(), "bot-a2"); busy == nil || busy.Reason != RefuseBusy {
		t.Fatalf("phone call on reserved host-a = %+v, want call_busy", busy)
	}

	cB, lB, no := p.Start(context.Background(), "bot-b")
	if no != nil {
		t.Fatalf("phone call on host-b refused: %+v", no)
	}
	waitForState(t, lB, StateListening)

	cM, lM, no := slot.Start(context.Background(), "bot-a", MeetingCall{Name: "assistant"})
	if no != nil {
		t.Fatalf("meeting call on host-a refused: %+v", no)
	}
	waitForState(t, lM, StateListening)

	p.Shutdown(time.Second)
	<-cB.done
	<-cM.done
	if cB.view.State == "" || cM.view.State == "" {
		t.Fatal("calls did not run")
	}
}

func TestPoolBotMovesHostDuringCallResumeAndHangUp(t *testing.T) {
	bots := newMultiBots("bot-a")
	hosts := map[string]string{"bot-a": "host-a"}
	p, mu := fastPool(bots, hosts)

	c, l, no := p.Start(context.Background(), "bot-a")
	if no != nil {
		t.Fatalf("start refused: %+v", no)
	}
	waitForState(t, l, StateListening)

	mu.Lock()
	hosts["bot-a"] = "host-b"
	mu.Unlock()

	c.Detach(l)
	c2, l2, no := p.Resume("bot-a", c.ID, false)
	if no != nil || c2 != c || l2 == nil {
		t.Fatalf("resume after host move failed: c=%v l=%v no=%+v", c2, l2, no)
	}
	c.Detach(l2)

	p.HangUp("bot-a")
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("HangUp after host move did not end call")
	}
}

func TestPoolRecoveryTwoHostsOneUnreachableAndLegacyPending(t *testing.T) {
	bots := newMultiBots("bot-a", "bot-b")
	bots.bots["bot-a"].set(func(b *fakeBots) { b.line = "✔ Call · listening" })
	bots.err["bot-b"] = errors.New("host-b unreachable")
	hosts := map[string]string{"bot-a": "host-a", "bot-b": "host-b"}
	p, _ := fastPool(bots, hosts)

	dataDir := t.TempDir()
	audio := NewALSA(dataDir)
	if err := os.MkdirAll(audio.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyRaw, _ := json.Marshal(doubted{Owner: Owner{BotID: "bot-a", RunID: "r1"}, Until: time.Now().Add(time.Minute)})
	if err := os.WriteFile(audio.path(pendingFile), legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	hostBRaw, _ := json.Marshal(doubted{Owner: Owner{BotID: "bot-b", RunID: "r1"}, Host: "host-b", Until: time.Now().Add(time.Minute)})
	if err := os.WriteFile(audio.path(pendingHostFile("host-b")), hostBRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	recoverFn := p.PrepareRecovery(audio)
	recoverFn(context.Background())

	if bots.bots["bot-a"].shown() {
		t.Fatal("reachable host-a legacy pending call was not hung up")
	}
	if _, err := os.Stat(audio.path(pendingFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy pending.json still exists: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := os.Stat(audio.path(pendingHostFile("host-a")))
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("host-a pending file still exists after settle: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(audio.path(pendingHostFile("host-b"))); err != nil {
		t.Fatalf("unreachable host-b pending file was wrongly removed: %v", err)
	}
	p.Shutdown(time.Second)
}

type fakeMultiMacHost struct {
	mu       sync.Mutex
	up       map[string]bool
	restored []string
}

func (f *fakeMultiMacHost) Known(host string) (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	up, ok := f.up[host]
	return up, ok
}

func (f *fakeMultiMacHost) Exec(_ context.Context, host, script string, _ []byte) (int, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.up[host] {
		return 1, "", errors.New("offline")
	}
	f.restored = append(f.restored, host)
	return 0, "", nil
}

func (f *fakeMultiMacHost) OpenPane(context.Context, string) (string, string, error) {
	return "", "", errors.New("unused")
}

func (f *fakeMultiMacHost) Type(context.Context, string, string, string) error { return nil }
func (f *fakeMultiMacHost) ClosePane(context.Context, string, string) error    { return nil }
func (f *fakeMultiMacHost) Tunnel(context.Context, string, string) (MacTunnel, error) {
	return nil, errors.New("unused")
}
func (f *fakeMultiMacHost) BotPane(context.Context, Owner) (string, string, error) {
	return "", "", nil
}
func (f *fakeMultiMacHost) EndTunnel(string)                         {}
func (f *fakeMultiMacHost) SweepPanes(context.Context, string) error { return nil }

func TestMacPerHostRecoveryTwoHostsOneUnreachableAndLegacyRecord(t *testing.T) {
	dir := t.TempDir()
	host := &fakeMultiMacHost{up: map[string]bool{"mac-a": true, "mac-b": false}}
	m := &Mac{
		Dir:    dir,
		Host:   host,
		HangUp: func(context.Context, Owner) bool { return true },
		Timing: DefaultMacTiming(),
	}
	recA, _ := json.Marshal(macRecord{Owner: Owner{BotID: "ba", RunID: "r1"}, Host: "mac-a", Helper: "/tmp/h", Dir: filepath.Join(dir, "voice-call", "call.a")})
	if err := os.WriteFile(filepath.Join(dir, macRecordFile), recA, 0o600); err != nil {
		t.Fatal(err)
	}
	recB, _ := json.Marshal(macRecord{Owner: Owner{BotID: "bb", RunID: "r1"}, Host: "mac-b", Helper: "/tmp/h", Dir: filepath.Join(dir, "voice-call", "call.b")})
	if err := os.WriteFile(m.recordPath("mac-b"), recB, 0o600); err != nil {
		t.Fatal(err)
	}

	if m.Recover(context.Background()) {
		t.Fatal("Recover returned true while mac-b was offline")
	}
	if _, err := os.Stat(filepath.Join(dir, macRecordFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy mac-call.json for reachable mac-a still exists: %v", err)
	}
	if _, err := os.Stat(m.recordPath("mac-b")); err != nil {
		t.Fatalf("offline mac-b record was wrongly removed: %v", err)
	}

	host.mu.Lock()
	host.up["mac-b"] = true
	host.mu.Unlock()
	if !m.Recover(context.Background()) {
		t.Fatal("Recover did not settle after mac-b came online")
	}
	if files := m.recordFiles(); len(files) != 0 {
		t.Fatalf("records left after full recovery: %v", files)
	}
}

type countingAudio struct {
	mu    sync.Mutex
	opens int
}

func (*countingAudio) Ready(string) bool { return true }

func (a *countingAudio) Open(context.Context, Owner, int) (Device, error) {
	a.mu.Lock()
	a.opens++
	a.mu.Unlock()
	return &fakeDevice{done: make(chan struct{})}, nil
}

func (a *countingAudio) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.opens
}

func TestPoolMeetingWaitsForStartupRecovery(t *testing.T) {
	bots := newMultiBots("bot-a", "bot-old")
	bots.bots["bot-old"].set(func(b *fakeBots) { b.line = "✔ Call · listening" })
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	gateBots := &blockingBots{Bots: bots, onBot: func(id string) {
		if id == "bot-old" {
			once.Do(func() { close(entered) })
			<-release
		}
	}}
	hosts := map[string]string{"bot-a": "host-a", "bot-old": "host-a"}
	p, _ := fastPool(gateBots, hosts)
	audioSpy := &countingAudio{}
	p.Audio = audioSpy

	dataDir := t.TempDir()
	alsa := NewALSA(dataDir)
	if err := os.MkdirAll(alsa.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(doubted{Owner: Owner{BotID: "bot-old", RunID: "r1"}, Host: "host-a", Until: time.Now().Add(time.Minute)})
	if err := os.WriteFile(alsa.path(pendingHostFile("host-a")), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	recoverFn := p.PrepareRecovery(alsa)
	doneRec := make(chan struct{})
	go func() {
		defer close(doneRec)
		recoverFn(context.Background())
	}()
	<-entered

	shortCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if slot, ok := p.ReserveMeetingFor(shortCtx, "bot-a"); ok || slot != nil {
		t.Fatal("reservation succeeded while startup recovery was still running")
	}
	if audioSpy.count() != 0 {
		t.Fatalf("audio opened %d times before recovery finished", audioSpy.count())
	}

	gotSlot := make(chan *MeetingReservation, 1)
	go func() {
		slot, ok := p.ReserveMeetingFor(context.Background(), "bot-a")
		if ok {
			gotSlot <- slot
		} else {
			gotSlot <- nil
		}
	}()
	time.Sleep(30 * time.Millisecond)
	select {
	case s := <-gotSlot:
		t.Fatalf("reservation returned before recovery finished: %v", s)
	default:
	}

	close(release)
	<-doneRec
	slot := <-gotSlot
	if slot == nil {
		t.Fatal("reservation failed after recovery finished")
	}
	defer slot.Release()

	c, l, no := slot.Start(context.Background(), "bot-a", MeetingCall{Name: "assistant"})
	if no != nil {
		t.Fatalf("meeting start after recovery refused: %+v", no)
	}
	waitForState(t, l, StateListening)
	if audioSpy.count() == 0 {
		t.Fatal("audio was not opened after recovery finished")
	}
	c.End(EndHangup, "")
	<-c.done
	p.Shutdown(time.Second)
}

type blockingBots struct {
	Bots
	onBot func(id string)
}

func (b *blockingBots) Bot(ctx context.Context, id string) (Bot, error) {
	if b.onBot != nil {
		b.onBot(id)
	}
	return b.Bots.Bot(ctx, id)
}

func TestPoolRefusesDuplicateCallAndMeetingWhenBotMovesHost(t *testing.T) {
	bots := newMultiBots("bot-a")
	hosts := map[string]string{"bot-a": "host-a"}
	p, mu := fastPool(bots, hosts)

	c1, l1, no := p.Start(context.Background(), "bot-a")
	if no != nil {
		t.Fatalf("initial start refused: %+v", no)
	}
	waitForState(t, l1, StateListening)

	mu.Lock()
	hosts["bot-a"] = "host-b"
	mu.Unlock()

	if _, _, busy := p.Start(context.Background(), "bot-a"); busy == nil || busy.Reason != RefuseBusy {
		t.Fatalf("second Start after host move = %+v, want call_busy", busy)
	}
	if slot, ok := p.ReserveMeetingFor(context.Background(), "bot-a"); ok || slot != nil {
		t.Fatal("ReserveMeetingFor succeeded while bot was on a call on another host")
	}

	c1.End(EndHangup, "")
	<-c1.done

	const workers = 8
	var wg sync.WaitGroup
	var wonMu sync.Mutex
	var winners []*Call
	startGate := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			mu.Lock()
			if idx%2 == 0 {
				hosts["bot-a"] = "host-a"
			} else {
				hosts["bot-a"] = "host-b"
			}
			mu.Unlock()
			c, _, r := p.Start(context.Background(), "bot-a")
			if r == nil && c != nil {
				wonMu.Lock()
				winners = append(winners, c)
				wonMu.Unlock()
			}
		}(i)
	}
	close(startGate)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("concurrent Start for same bot produced %d calls, want 1", len(winners))
	}
	p.Shutdown(time.Second)
	<-winners[0].done
}
