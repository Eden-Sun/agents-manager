package voicecall

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const footer = "  ⏸ manual mode on · ? for shortcuts\n"

func callScreen(line string) string {
	return "❯ /voice call\n  ⎿  Started a call with Claude.\n────\n❯\n────\n" + footer + "  " + line + "\n"
}

func TestReadCall(t *testing.T) {
	keys := " · ctrl+x m to mute · ctrl+x h to hang up"
	for _, c := range []struct {
		name, screen string
		want         screenCall
	}{
		{"connecting", callScreen("… Call · connecting…" + keys), screenCall{true, false, StateConnecting}},
		{"listening", callScreen("✔ Call · listening" + keys), screenCall{true, false, StateListening}},
		{"thinking", callScreen("✔ Call · thinking" + keys), screenCall{true, false, StateThinking}},
		{"muted while speaking", callScreen("◯ Call muted · speaking" + keys), screenCall{true, true, StateSpeaking}},
		{"new word", callScreen("✔ Call · dreaming" + keys), screenCall{true, false, StateUnknown}},
		{"no call", callScreen(""), screenCall{}},
		{"quoted higher up", "✔ Call · listening" + keys + "\na\nb\nc\nd\n", screenCall{}},
		{"inside a sentence", callScreen("the line ✔ Call · listening"), screenCall{}},
	} {
		if got := readCall(c.screen); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	if got := endedText(callScreen("∷ Call ended. The microphone or speaker is gone.")); got != "Call ended. The microphone or speaker is gone." {
		t.Errorf("ended text %q", got)
	}
	for _, text := range []string{"Call ended after a long silence.", "Call ended because the conversation got too long. Run /voice call to start a new one.", "Claude's safeguards ended the call. Run /voice call to start a new one."} {
		if got := endedText(callScreen("∷ " + text)); got != text {
			t.Errorf("ended text %q", got)
		}
	}
	if got := startAnswer("❯ /voice call\n  ⎿  Voice calls are not available.\n❯\n"); got != "Voice calls are not available." {
		t.Errorf("answer %q", got)
	}
}

func TestLimiterAndRing(t *testing.T) {
	var l limiter
	now := time.Now()
	n := 0
	for l.allow(now) {
		n++
	}
	if n != rateBurst {
		t.Fatalf("burst %d", n)
	}
	for i := range 30 * 60 * 50 {
		if !l.allow(now.Add(time.Duration(i+1) * frameTime)) {
			t.Fatalf("a steady 50 frames a second was refused at %d", i)
		}
	}
	r := newRing()
	for i := range bufferDepth + 3 {
		r.push([]byte{byte(i)})
	}
	if f, ok := r.pop(); !ok || f[0] != 3 {
		t.Fatalf("oldest kept frame %v", f)
	}
}

type fakeBots struct {
	mu       sync.Mutex
	run      string
	running  bool
	blocked  bool
	composer string
	line     string
	typed    string
	keys     []string
	locked   bool
	onEnter  func(b *fakeBots)
	noHangUp bool
	mode     string
	after    string
	tools    ToolState
	reads    []string
}

func newBots() *fakeBots {
	return &fakeBots{run: "r1", running: true, composer: "empty", onEnter: func(b *fakeBots) { b.line = "✔ Call · listening" }}
}

func (b *fakeBots) set(edit func(b *fakeBots)) { b.mu.Lock(); defer b.mu.Unlock(); edit(b) }

func (b *fakeBots) sent() []string { b.mu.Lock(); defer b.mu.Unlock(); return slices.Clone(b.keys) }

func (b *fakeBots) Bot(context.Context, string) (Bot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Bot{RunID: b.run, Running: b.running, Blocked: b.blocked, Tools: b.tools}, nil
}

func (b *fakeBots) Lock(context.Context, string) (func(), error) {
	b.set(func(b *fakeBots) { b.locked = true })
	return func() { b.set(func(b *fakeBots) { b.locked = false }) }, nil
}

func (b *fakeBots) Composer(context.Context, string, string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.composer, nil
}

func (b *fakeBots) Screen(_ context.Context, _, run string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run != b.run {
		return "", ErrOtherRun
	}
	if len(b.reads) > 0 {
		next := b.reads[0]
		b.reads = b.reads[1:]
		if next == "" {
			return "", errors.New("unreadable")
		}
		return next, nil
	}
	mode := footer
	if b.mode != "" {
		mode = b.mode + "\n"
	}
	return "❯ " + b.typed + "\n" + mode + "  " + b.line + "\n", nil
}

func (b *fakeBots) SendText(_ context.Context, _, run, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run != b.run || !b.locked {
		return ErrOtherRun
	}
	b.typed += text + b.after
	return nil
}

func (b *fakeBots) SendKeys(_ context.Context, _, run string, keys ...string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run != b.run || !b.locked {
		return ErrOtherRun
	}
	key := strings.Join(keys, " ")
	b.keys = append(b.keys, key)
	switch key {
	case "ctrl+u":
		b.typed = ""
	case "Enter":
		b.typed = ""
		b.onEnter(b)
	case "ctrl+x h":
		if !b.noHangUp {
			b.line = ""
		}
	case "ctrl+x m":
		b.line = strings.Replace(b.line, "◯ Call muted", "✔ Call", 1)
	}
	return nil
}

type fakeDevice struct {
	mu     sync.Mutex
	heard  int
	loud   int
	seqs   []uint16
	unused bool
	closed bool
	done   chan struct{}
}

func (d *fakeDevice) WriteMic(f []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.heard++
	if f[0] != 0 || f[1] != 0 {
		d.loud++
		d.seqs = append(d.seqs, binary.BigEndian.Uint16(f[:2]))
	}
	return nil
}

func (d *fakeDevice) takeSeqs() []uint16 {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := slices.Clone(d.seqs)
	d.seqs = nil
	return out
}

func (d *fakeDevice) loudCount() int { d.mu.Lock(); defer d.mu.Unlock(); return d.loud }

func (d *fakeDevice) ReadSpeaker(f []byte) error {
	select {
	case <-d.done:
		return errors.New("closed")
	case <-time.After(frameTime):
		f[0] = 7
		return nil
	}
}

func (d *fakeDevice) InUse(context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.unused, nil
}

func (d *fakeDevice) Done() <-chan struct{} { return d.done }

func (d *fakeDevice) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.closed = true
		close(d.done)
	}
}

type fakeAudio struct {
	dev *fakeDevice
	err error
}

func (a *fakeAudio) Ready() bool { return !errors.Is(a.err, ErrAudioMissing) }

type fakeSwitch struct {
	b      *fakeBots
	no     *Refusal
	jobs   uint32
	mu     sync.Mutex
	exited []string
}

func (p *fakeSwitch) Enter(_ context.Context, _ string, jobs uint32) (string, *Refusal) {
	p.jobs = jobs
	if p.no != nil {
		return "", p.no
	}
	p.b.mu.Lock()
	defer p.b.mu.Unlock()
	return p.b.run, nil
}

func (p *fakeSwitch) Exit(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exited = append(p.exited, id)
}

func (p *fakeSwitch) left() []string { p.mu.Lock(); defer p.mu.Unlock(); return slices.Clone(p.exited) }

func (a *fakeAudio) Open(context.Context, Owner) (Device, error) {
	if a.err != nil {
		return nil, a.err
	}
	a.dev = &fakeDevice{done: make(chan struct{})}
	return a.dev, nil
}

func newService(b *fakeBots) (*Service, *fakeAudio) {
	a := &fakeAudio{}
	return &Service{Bots: b, Phone: &fakeSwitch{b: b}, Audio: a, NewID: func() string { return "call-1" }, Timing: Timing{
		Poll: 5 * time.Millisecond, Echo: 100 * time.Millisecond, Ready: 50 * time.Millisecond, Settle: time.Millisecond, Start: 300 * time.Millisecond,
		Rejoin: 150 * time.Millisecond, Limit: time.Minute, Warn: time.Second, HangUp: 100 * time.Millisecond, Mode: 150 * time.Millisecond, LostChecks: 2,
	}}, a
}

func waitState(t *testing.T, l *Link, ok func(View) bool) {
	t.Helper()
	limit := time.After(3 * time.Second)
	for {
		select {
		case e := <-l.Events:
			if v, is := e.(View); is && ok(v) {
				return
			}
		case <-l.Closed:
			t.Fatalf("ended early: %+v", l.Final())
		case <-limit:
			t.Fatal("state never came")
		}
	}
}

func waitEnd(t *testing.T, l *Link) Ended {
	t.Helper()
	select {
	case <-l.Closed:
		return l.Final()
	case <-time.After(3 * time.Second):
		t.Fatal("the call did not end")
		return Ended{}
	}
}

func listening(v View) bool { return v.State == StateListening }

func begin(t *testing.T, b *fakeBots) (*Service, *fakeAudio, *Call, *Link) {
	t.Helper()
	s, a := newService(b)
	c, l, no := s.Start(context.Background(), "b1", 0)
	if no != nil {
		t.Fatalf("refused: %+v", no)
	}
	waitState(t, l, listening)
	return s, a, c, l
}

func TestHangUpEndsTheCallAndFreesTheSlot(t *testing.T) {
	b := newBots()
	s, a, c, l := begin(t, b)
	if _, _, no := s.Start(context.Background(), "b2", 0); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("second call: %+v", no)
	}
	c.EndFrom(l, EndHangup)
	if end := waitEnd(t, l); end.Reason != EndHangup {
		t.Fatalf("%+v", end)
	}
	if got := b.sent(); !slices.Equal(got, []string{"Enter", "ctrl+x h"}) {
		t.Fatalf("keys %v", got)
	}
	if !a.dev.closed {
		t.Fatal("audio left open")
	}
	<-c.done
	if left := s.Phone.(*fakeSwitch).left(); !slices.Equal(left, []string{"b1"}) {
		t.Fatalf("the bot was not sent back: %v", left)
	}
	if _, _, no := s.Resume("b1", "call-1"); no == nil || no.Reason != RefuseGone {
		t.Fatalf("resume after the end: %+v", no)
	}
	<-c.done
	if _, _, no := s.Start(context.Background(), "b1", 0); no != nil {
		t.Fatalf("slot not freed: %+v", no)
	}
}

func TestStartRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(b *fakeBots)
		want string
		keys int
	}{
		{"draft", func(b *fakeBots) { b.composer = "draft" }, RefuseDraft, 0},
		{"dialog", func(b *fakeBots) { b.composer = "dialog" }, RefuseDialog, 0},
		{"blocked", func(b *fakeBots) { b.blocked = true }, RefuseDialog, 0},
		{"unreadable", func(b *fakeBots) { b.composer = "unready" }, EndRefused, 0},
		{"a call typed in the terminal", func(b *fakeBots) { b.line = "✔ Call · listening" }, RefuseBusy, 0},
		{"bypass mode", func(b *fakeBots) { b.mode = "  ⏵⏵ bypass permissions on (shift+tab to cycle)" }, RefuseMode, 0},
		{"auto mode", func(b *fakeBots) { b.mode = "  ⏵⏵ auto mode on (shift+tab to cycle) · ← for agents" }, RefuseMode, 0},
		{"no mode row", func(b *fakeBots) { b.mode = "  loading" }, RefuseMode, 0},
		{"accept edits", func(b *fakeBots) { b.mode = "  ⏵⏵ accept edits on (shift+tab to cycle)" }, RefuseMode, 0},
		{"bypass while connecting", func(b *fakeBots) {
			b.onEnter = func(b *fakeBots) {
				b.line, b.mode = "… Call · connecting…", "  ⏵⏵ bypass permissions on (shift+tab to cycle)"
			}
		}, RefuseMode, 2},
		{"never appears", func(b *fakeBots) { b.onEnter = func(*fakeBots) {} }, EndRefused, 1},
	} {
		b := newBots()
		c.edit(b)
		s, _ := newService(b)
		_, l, no := s.Start(context.Background(), "b1", 0)
		if no != nil {
			t.Fatalf("%s: %+v", c.name, no)
		}
		if end := waitEnd(t, l); end.Reason != c.want {
			t.Errorf("%s: %+v, want %s", c.name, end, c.want)
		}
		if got := b.sent(); len(got) != c.keys {
			t.Errorf("%s: keys %v", c.name, got)
		}
	}
	s, a := newService(newBots())
	a.err = ErrAudioMissing
	if _, _, no := s.Start(context.Background(), "b1", 0); no == nil || no.Reason != RefuseNoAudio {
		t.Errorf("no packages: %+v", no)
	}
	s, a = newService(newBots())
	s.Phone.(*fakeSwitch).no = &Refusal{RefuseBackgroundJobs, "3"}
	_, l, _ := s.Start(context.Background(), "b1", 2)
	if end := waitEnd(t, l); s.Phone.(*fakeSwitch).jobs != 2 || end.Reason != RefuseBackgroundJobs || end.Detail != "3" || a.dev != nil {
		t.Errorf("a refused switch: %+v", end)
	}
	if left := s.Phone.(*fakeSwitch).left(); len(left) != 0 {
		t.Errorf("a switch that never happened was undone: %v", left)
	}
}

func TestAnotherRunGetsNoKeys(t *testing.T) {
	b := newBots()
	_, _, _, l := begin(t, b)
	b.set(func(b *fakeBots) { b.run = "r2" })
	if end := waitEnd(t, l); end.Reason != EndBotStopped {
		t.Fatalf("%+v", end)
	}
	if got := b.sent(); !slices.Equal(got, []string{"Enter"}) {
		t.Fatalf("keys reached the new run: %v", got)
	}
}

func TestRejoinKeepsTheCallAndSilencesTheMicrophone(t *testing.T) {
	b := newBots()
	s, a, c, l := begin(t, b)
	loud := make([]byte, FrameBytes)
	loud[0] = 1
	c.Mic(l, loud, time.Now())
	for range 100 {
		if a.dev.loudCount() == 1 {
			break
		}
		time.Sleep(frameTime)
	}
	c.Mic(l, loud, time.Now())
	c.Detach(l)
	time.Sleep(3 * frameTime)
	c.Mic(l, loud, time.Now())
	if n := a.dev.loudCount(); n > 2 {
		t.Fatalf("phone audio reached the microphone after the phone left: %d", n)
	}
	if _, _, no := s.Resume("b2", "call-1"); no == nil {
		t.Fatal("another bot's ticket joined the call")
	}
	_, l2, no := s.Resume("b1", "call-1")
	if no != nil {
		t.Fatalf("%+v", no)
	}
	waitState(t, l2, listening)
	time.Sleep(200 * time.Millisecond)
	_, l3, _ := s.Resume("b1", "call-1")
	if end := waitEnd(t, l2); end.Reason != EndReplaced {
		t.Fatalf("%+v", end)
	}
	c.EndFrom(l2, EndHangup)
	c.Detach(l3)
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		t.Fatal("a phone that never came back kept the call")
	}
	if got := b.sent(); got[len(got)-1] != "ctrl+x h" {
		t.Fatalf("keys %v", got)
	}
}

func TestMuteAttentionAndLimits(t *testing.T) {
	b := newBots()
	s, a := newService(b)
	s.Timing.Limit, s.Timing.Warn = 700*time.Millisecond, 400*time.Millisecond
	c, l, _ := s.Start(context.Background(), "b1", 0)
	waitState(t, l, listening)
	loud := make([]byte, FrameBytes)
	loud[0] = 1
	c.Mute(context.Background(), l, true)
	c.Mic(l, loud, time.Now())
	waitState(t, l, func(v View) bool { return v.Muted })
	time.Sleep(3 * frameTime)
	if a.dev.loudCount() != 0 {
		t.Fatal("muted audio reached the microphone")
	}
	b.set(func(b *fakeBots) { b.line, b.blocked = "◯ Call muted · speaking", true })
	waitState(t, l, func(v View) bool { return v.State == StateSpeaking && v.Attention && v.Muted })
	c.Mute(context.Background(), l, false)
	waitState(t, l, func(v View) bool { return !v.Muted })
	if got := b.sent(); got[len(got)-1] != "ctrl+x m" {
		t.Fatalf("keys %v", got)
	}
	for {
		if n, ok := (<-l.Events).(Notice); ok {
			if n.Code != "ending_soon" {
				t.Fatalf("%+v", n)
			}
			break
		}
	}
	if end := waitEnd(t, l); end.Reason != EndTimeout {
		t.Fatalf("%+v", end)
	}
	if c.Mic(l, loud[:10], time.Now()) != true {
		t.Fatal("a frame after the end is ignored, not judged")
	}
}

func TestBadFrameIsRefused(t *testing.T) {
	_, _, c, l := begin(t, newBots())
	if c.Mic(l, make([]byte, FrameBytes+2), time.Now()) || c.Mic(l, nil, time.Now()) {
		t.Fatal("a frame of the wrong size was taken")
	}
	c.EndFrom(l, EndBadAudio)
	waitEnd(t, l)
}

func TestStallBurstKeepsCallAndDeliversOnlyNewestFrames(t *testing.T) {
	_, a, c, l := begin(t, newBots())
	now := time.Now()
	makeFrame := func(seq uint16) []byte {
		f := make([]byte, FrameBytes)
		binary.BigEndian.PutUint16(f[:2], seq)
		return f
	}
	if !c.Mic(l, makeFrame(1), now) {
		t.Fatal("initial frame refused")
	}
	for _, tc := range []struct {
		name   string
		stall  time.Duration
		frames int
		base   uint16
	}{
		{"3s stall", 3 * time.Second, 150, 100},
		{"10s stall", 10 * time.Second, 500, 1000},
	} {
		now = now.Add(tc.stall)
		a.dev.takeSeqs()
		for i := range tc.frames {
			seq := tc.base + uint16(i+1)
			if !c.Mic(l, makeFrame(seq), now) {
				t.Fatalf("%s: backlog frame %d refused", tc.name, i+1)
			}
		}
		during := a.dev.takeSeqs()
		lastSeq := tc.base + uint16(tc.frames)
		minNewest := lastSeq - uint16(bufferDepth)
		var after []uint16
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			after = append(after, a.dev.takeSeqs()...)
			if len(after) > 0 && after[len(after)-1] == lastSeq {
				break
			}
			time.Sleep(frameTime)
		}
		if len(after) == 0 || after[len(after)-1] != lastSeq {
			t.Fatalf("%s: newest frame %d did not reach device, got %v (during %v)", tc.name, lastSeq, after, during)
		}
		if len(during)+len(after) > bufferDepth+2 {
			t.Fatalf("%s: too many frames reached device: during=%d after=%d", tc.name, len(during), len(after))
		}
		for _, seq := range after {
			if seq <= minNewest {
				t.Fatalf("%s: stale frame %d reached device after burst (minNewest=%d, got=%v)", tc.name, seq, minNewest, after)
			}
		}
		select {
		case <-l.Closed:
			t.Fatalf("%s: call ended unexpectedly: %+v", tc.name, l.Final())
		default:
		}
	}
	refused := false
	for range rateBurst + 50 {
		if !c.Mic(l, makeFrame(9999), now) {
			refused = true
			break
		}
	}
	if !refused {
		t.Fatal("sustained flood above burst was not refused")
	}
	c.EndFrom(l, EndBadAudio)
	if end := waitEnd(t, l); end.Reason != EndBadAudio {
		t.Fatalf("end = %+v, want bad_audio", end)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestBadAudioLogsCauseWithoutAudioContent(t *testing.T) {
	var buf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	_, _, c, l := begin(t, newBots())
	now := time.Now()
	bad := []byte("SECRET_AUDIO_BYTE")
	if c.Mic(l, bad, now) {
		t.Fatal("wrong-size frame was accepted")
	}
	valid := make([]byte, FrameBytes)
	flooded := false
	for range rateBurst + 1 {
		if !c.Mic(l, valid, now) {
			flooded = true
			break
		}
	}
	if !flooded {
		t.Fatal("flood was not refused")
	}
	c.EndFrom(l, EndBadAudio)
	waitEnd(t, l)

	logs := buf.String()
	if !strings.Contains(logs, "wrong_frame_size") || !strings.Contains(logs, "bytes=17") {
		t.Fatalf("missing wrong_frame_size with size in logs: %s", logs)
	}
	if !strings.Contains(logs, "too_many_frames") {
		t.Fatalf("missing too_many_frames in logs: %s", logs)
	}
	if strings.Contains(logs, "SECRET_AUDIO_BYTE") {
		t.Fatalf("audio payload leaked into logs: %s", logs)
	}
}

func TestCallThatDisappears(t *testing.T) {
	b := newBots()
	_, a, _, l := begin(t, b)
	b.set(func(b *fakeBots) { b.line = "" })
	waitState(t, l, func(v View) bool { return v.State == StateUnknown })
	b.set(func(b *fakeBots) { b.line = "✔ Call · thinking" })
	waitState(t, l, func(v View) bool { return v.State == StateThinking })
	a.dev.mu.Lock()
	a.dev.unused = true
	a.dev.mu.Unlock()
	b.set(func(b *fakeBots) { b.line = "∷ Call ended. Network lost." })
	if end := waitEnd(t, l); end.Reason != EndCallLost || end.Detail != "Call ended. Network lost." {
		t.Fatalf("%+v", end)
	}
	if got := b.sent(); !slices.Equal(got, []string{"Enter"}) {
		t.Fatalf("keys sent with no call on screen: %v", got)
	}
}

func TestAudioFailureAndShutdownHangUp(t *testing.T) {
	b := newBots()
	_, a, _, l := begin(t, b)
	a.dev.Close()
	if end := waitEnd(t, l); end.Reason != EndAudioFailed {
		t.Fatalf("%+v", end)
	}
	if got := b.sent(); got[len(got)-1] != "ctrl+x h" {
		t.Fatalf("keys %v", got)
	}
	b = newBots()
	s, _, _, l := begin(t, b)
	s.Shutdown(3 * time.Second)
	if end := waitEnd(t, l); end.Reason != EndDaemon {
		t.Fatalf("%+v", end)
	}
	if _, _, no := s.Start(context.Background(), "b1", 0); no == nil {
		t.Fatal("a call began while the daemon was stopping")
	}
}

func TestLeftoverHangUp(t *testing.T) {
	b := newBots()
	b.line = "✔ Call · listening"
	s, _ := newService(b)
	if !s.HangUpLeftover(context.Background(), Owner{BotID: "b1", RunID: "r0"}) || len(b.sent()) != 0 {
		t.Fatal("another run was touched")
	}
	if s.HangUpLeftover(context.Background(), Owner{BotID: "b1", RunID: "r1"}) {
		t.Fatal("not confirmed yet")
	}
	if !s.HangUpLeftover(context.Background(), Owner{BotID: "b1", RunID: "r1"}) || !slices.Equal(b.sent(), []string{"ctrl+x h"}) {
		t.Fatalf("keys %v", b.sent())
	}
}

func TestTheCallSaysWhenToolsAreBlocked(t *testing.T) {
	for _, state := range []ToolState{ToolsUnknown, ToolsAllowed, ToolsBlocked} {
		b := newBots()
		b.tools = state
		s, _ := newService(b)
		c, l, no := s.Start(context.Background(), "b1", 0)
		if no != nil {
			t.Fatal(no)
		}
		waitState(t, l, listening)
		c.Detach(l)
		if _, l, no = s.Resume("b1", c.ID); no != nil {
			t.Fatal(no)
		}
		told := false
		for range 2 {
			select {
			case e := <-l.Events:
				told = told || e == Notice{Type: "notice", Code: "tools_blocked"}
			case <-time.After(100 * time.Millisecond):
			}
		}
		if told != (state == ToolsBlocked) {
			t.Errorf("state %d: told %v", state, told)
		}
		s.Shutdown(5 * time.Second)
	}
}

func TestReadToolState(t *testing.T) {
	dir := t.TempDir()
	for body, want := range map[string]ToolState{
		"": ToolsUnknown, "{": ToolsUnknown, `{"voiceRequestsWhileLocked":true}`: ToolsAllowed,
		`{"voiceRequestsWhileLocked":false}`: ToolsBlocked, `{"theme":"auto"}`: ToolsBlocked,
	} {
		if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := ReadToolState(dir); got != want {
			t.Errorf("%q: %d", body, got)
		}
	}
	if ReadToolState(filepath.Join(dir, "none")) != ToolsUnknown {
		t.Error("a missing file is not a known state")
	}
}

func TestTheTypedCommandIsClearedWhenItIsNotAccepted(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(b *fakeBots)
		left string
		keys []string
	}{
		{"Enter did nothing", func(b *fakeBots) { b.onEnter = func(b *fakeBots) { b.typed = startCommand } }, "", []string{"Enter", "ctrl+u"}},
		{"someone added to it", func(b *fakeBots) { b.after = " and more" }, startCommand + " and more", nil},
		{"replaced after Enter", func(b *fakeBots) { b.onEnter = func(b *fakeBots) { b.typed = "my own words" } }, "my own words", []string{"Enter"}},
	} {
		b := newBots()
		c.edit(b)
		s, _ := newService(b)
		call, l, no := s.Start(context.Background(), "b1", 0)
		if no != nil {
			t.Fatal(no)
		}
		if end := waitEnd(t, l); end.Reason != EndRefused {
			t.Errorf("%s: %+v", c.name, end)
		}
		<-call.done
		b.mu.Lock()
		if b.typed != c.left {
			t.Errorf("%s: the composer holds %q", c.name, b.typed)
		}
		b.mu.Unlock()
		if got := b.sent(); !slices.Equal(got, c.keys) {
			t.Errorf("%s: keys %v", c.name, got)
		}
	}
}

func TestALateEchoIsStillCleared(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	b.locked = true
	c := &Call{ID: "c", BotID: "b1", runID: "r1", s: s}
	time.AfterFunc(20*time.Millisecond, func() { b.set(func(b *fakeBots) { b.typed = startCommand }) })
	c.clearStart(time.Second)
	if got := b.sent(); !slices.Equal(got, []string{"ctrl+u"}) {
		t.Fatalf("keys %v", got)
	}
}

func TestTheCallPageIsToldWhenTheModeChanges(t *testing.T) {
	b := newBots()
	s, _, _, l := begin(t, b)
	b.set(func(b *fakeBots) { b.mode = "  ⏵⏵ auto mode on (shift+tab to cycle)" })
	waitState(t, l, func(v View) bool { return v.Mode == ModeAuto && v.State == StateListening })
	b.set(func(b *fakeBots) { b.mode = "  ⏵⏵ accept edits on (shift+tab to cycle)" })
	waitState(t, l, func(v View) bool { return v.Mode == ModeEdits })
	b.set(func(b *fakeBots) { b.mode = "  ⏸ manual mode on" })
	waitState(t, l, func(v View) bool { return v.Mode == ModeManual })
	s.HangUp("b1")
	waitEnd(t, l)
}

func TestTheCallStaysUpOnlyInManualAutoOrAcceptEditsMode(t *testing.T) {
	row := func(name string) func(*fakeBots) {
		return func(b *fakeBots) { b.mode = "  ⏵⏵ " + name + " on (shift+tab to cycle)" }
	}
	const question = " Bash command\n Do you want to proceed?\n ❯ 1. Yes\n   2. No"
	open := func(screen string) bool { return strings.Contains(screen, "Do you want to proceed?") }
	for _, c := range []struct {
		name  string
		first string
		edit  func(*fakeBots)
		ends  bool
		grace bool
	}{
		{"auto", "", row("auto mode"), false, false},
		{"bypass", "", row("bypass permissions"), true, false},
		{"bypass after auto", "auto mode", row("bypass permissions"), true, false},
		{"don't ask", "", row("don't ask"), true, false},
		{"a mode we do not know", "", row("super auto mode"), true, false},
		{"accept edits", "", row("accept edits"), false, false},
		{"bypass after accept edits", "accept edits", row("bypass permissions"), true, false},
		{"stays in plan after accept edits", "accept edits", row("plan mode"), true, true},
		{"stays in plan after auto", "auto mode", row("plan mode"), true, true},
		{"no mode row and no question", "", func(b *fakeBots) { b.mode = "  loading" }, true, true},
		{"typed words are not a mode", "", func(b *fakeBots) { b.mode, b.typed = "  loading", "manual mode on" }, true, true},
		{"a question in manual", "", func(b *fakeBots) { b.mode = question }, false, false},
		{"a question in auto", "auto mode", func(b *fakeBots) { b.mode = question }, false, false},
		{"a question in accept edits", "accept edits", func(b *fakeBots) { b.mode = question }, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBots()
			s, _, _, l := begin(t, b)
			s.Asks = open
			if c.first != "" {
				b.set(row(c.first))
				time.Sleep(30 * time.Millisecond)
			}
			b.set(c.edit)
			from := time.Now()
			if !c.ends {
				time.Sleep(2 * s.Timing.Mode)
				b.set(func(b *fakeBots) { b.line = "✔ Call · thinking" })
				waitState(t, l, func(v View) bool { return v.State == StateThinking })
				s.HangUp("b1")
				if end := waitEnd(t, l); end.Reason != EndHangup {
					t.Fatalf("%+v", end)
				}
				return
			}
			end, took := waitEnd(t, l), time.Since(from)
			if end.Reason != RefuseMode || (took >= s.Timing.Mode-40*time.Millisecond) != c.grace {
				t.Fatalf("%+v after %s", end, took)
			}
			if got := b.sent(); got[len(got)-1] != "ctrl+x h" {
				t.Fatalf("keys %v", got)
			}
		})
	}
}

func TestAnsweringAQuestionWithAnotherModeKeepsTheCall(t *testing.T) {
	for _, mode := range []string{ModeAuto, ModeEdits} {
		t.Run(mode, func(t *testing.T) {
			b := newBots()
			s, _, _, l := begin(t, b)
			s.Asks = func(screen string) bool { return strings.Contains(screen, "Do you want to proceed?") }
			b.set(func(b *fakeBots) { b.mode = " Do you want to proceed?\n ❯ 1. Yes\n   2. No" })
			time.Sleep(2 * s.Timing.Mode)
			b.set(func(b *fakeBots) {
				b.mode = "  ⏵⏵ " + map[string]string{ModeAuto: "auto mode", ModeEdits: "accept edits"}[mode] + " on (shift+tab to cycle)"
			})
			waitState(t, l, func(v View) bool { return v.Mode == mode })
			time.Sleep(2 * s.Timing.Mode)
			s.HangUp("b1")
			if end := waitEnd(t, l); end.Reason != EndHangup {
				t.Fatalf("%+v", end)
			}
		})
	}
}

func TestShiftTabThroughTheModesOnlyCountsPlanAndUnreadable(t *testing.T) {
	c := &Call{mode: ModeManual, s: &Service{Timing: Timing{Mode: time.Hour}}}
	at := func(name string) string {
		return "❯ \n  ⏵⏵ " + name + " on (shift+tab to cycle)\n  ✔ Call · listening\n"
	}
	if c.modeLeft(at("accept edits")) || !c.modeAway.IsZero() {
		t.Fatal("accept edits started the limit")
	}
	if c.modeLeft(at("plan mode")) || c.modeAway.IsZero() {
		t.Fatal("plan ended at once or started no limit")
	}
	c.modeAway = c.modeAway.Add(-40 * time.Minute)
	if c.modeLeft("") || c.modeLeft(at("plan mode")) {
		t.Fatal("ended early")
	}
	c.modeAway = c.modeAway.Add(-21 * time.Minute)
	if !c.modeLeft("") {
		t.Fatal("the limit started again when the mode became unreadable")
	}
	if c.modeLeft(at("auto mode")) || !c.modeAway.IsZero() {
		t.Fatal("auto mode did not settle it")
	}
	if c.modeLeft(at("manual mode")) || c.modeLeft(at("accept edits")) || !c.modeAway.IsZero() || c.mode != ModeEdits {
		t.Fatal("a second round")
	}
	if c.modeLeft(at("bypass permissions")) || c.modeLeft("") || !c.modeLeft(at("bypass permissions")) {
		t.Fatal("an unreadable screen forgave bypass mode")
	}
}
