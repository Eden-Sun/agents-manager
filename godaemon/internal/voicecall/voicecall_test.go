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
		{"connecting", callScreen("… Call · connecting…" + keys), screenCall{shown: true, muted: false, state: StateConnecting}},
		{"listening", callScreen("✔ Call · listening" + keys), screenCall{shown: true, muted: false, state: StateListening}},
		{"thinking", callScreen("✔ Call · thinking" + keys), screenCall{shown: true, muted: false, state: StateThinking}},
		{"muted while speaking", callScreen("◯ Call muted · speaking" + keys), screenCall{shown: true, muted: true, state: StateSpeaking}},
		{"new word", callScreen("✔ Call · dreaming" + keys), screenCall{shown: true, muted: false, state: StateUnknown}},
		{"no call", callScreen(""), screenCall{}},
		{"quoted higher up", "✔ Call · listening" + keys + "\na\nb\nc\nd\n", screenCall{}},
		{"inside a sentence", callScreen("the line ✔ Call · listening"), screenCall{}},
	} {
		got := readCall(c.screen)
		if got.shown != (got.text != "") {
			t.Errorf("%s: text %q", c.name, got.text)
		}
		if got.text = ""; got != c.want {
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
	if got := startAnswer("❯ /voice call\n  ⎿  Voice calls are not available.\n❯\n"); got != (startEcho{1, "Voice calls are not available."}) {
		t.Errorf("answer %+v", got)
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
	page     string
	typed    string
	keys     []string
	locked   bool
	onEnter  func(b *fakeBots)
	noHangUp bool
	onHangUp func()
	mode     string
	after    string
	tools    ToolState
	reads    []string
	foreign  bool
	proc     Process
	procErr  error
	onRead   func()
	onText   func()
}

func newBots() *fakeBots {
	return &fakeBots{run: "r1", running: true, composer: "empty", proc: Process{PID: 4242, Audio: true}, onEnter: func(b *fakeBots) { b.line = "✔ Call · listening" }}
}

func (b *fakeBots) set(edit func(b *fakeBots)) { b.mu.Lock(); defer b.mu.Unlock(); edit(b) }

func (b *fakeBots) shown() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.line != "" }

func (b *fakeBots) sent() []string { b.mu.Lock(); defer b.mu.Unlock(); return slices.Clone(b.keys) }

func (b *fakeBots) Bot(context.Context, string) (Bot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Bot{Supported: !b.foreign, RunID: b.run, Running: b.running, Blocked: b.blocked, Tools: b.tools}, nil
}

func (b *fakeBots) Process(_ context.Context, _, run string) (Process, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run != b.run {
		return Process{}, ErrOtherRun
	}
	return b.proc, b.procErr
}

func (b *fakeBots) Lock(context.Context, string) (func(), error) {
	b.set(func(b *fakeBots) { b.locked = true })
	return func() { b.set(func(b *fakeBots) { b.locked = false }) }, nil
}

func (b *fakeBots) Composer(context.Context, string, string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.onRead != nil {
		b.onRead()
	}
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
	return b.page + "────\n❯ " + b.typed + "\n" + mode + "  " + b.line + "\n", nil
}

func (b *fakeBots) SendText(_ context.Context, _, run, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run != b.run || !b.locked {
		return ErrOtherRun
	}
	b.typed += text + b.after
	if b.onText != nil {
		b.onText()
	}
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
			if b.onHangUp != nil {
				b.onHangUp()
			}
		}
	case "ctrl+x m":
		b.line = strings.Replace(b.line, "◯ Call muted", "✔ Call", 1)
	}
	return nil
}

type fakeDevice struct {
	deafMic bool
	written [][]byte
	mu      sync.Mutex
	heard   int
	loud    int
	seqs    []uint16
	unused  bool
	closed  bool
	voice   bool
	done    chan struct{}
}

func (d *fakeDevice) WriteMicProven(f []byte) (bool, error) {
	err := d.WriteMic(f)
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.deafMic, err
}

func (d *fakeDevice) WriteMic(f []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.heard++
	d.written = append(d.written, slices.Clone(f))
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
		d.mu.Lock()
		if d.voice {
			f[1] = 16
		}
		d.mu.Unlock()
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
	pid int
}

func (a *fakeAudio) Ready(string) bool { return !errors.Is(a.err, ErrAudioMissing) }

func (a *fakeAudio) Open(_ context.Context, _ Owner, pid int) (Device, error) {
	if a.err != nil {
		return nil, a.err
	}
	a.pid = pid
	a.dev = &fakeDevice{done: make(chan struct{})}
	return a.dev, nil
}

func newService(b *fakeBots) (*Service, *fakeAudio) {
	a := &fakeAudio{}
	return &Service{Bots: b, Audio: a, NewID: func() string { return "call-1" }, Timing: Timing{
		Poll: 5 * time.Millisecond, Dial: 5 * time.Millisecond, Hidden: 10 * time.Millisecond, Echo: 100 * time.Millisecond, Ready: 50 * time.Millisecond, Settle: time.Millisecond, Talk: 5 * time.Millisecond, Start: 300 * time.Millisecond, Line: time.Second,
		Rejoin: 150 * time.Millisecond, Hold: 150 * time.Millisecond, Reconnect: time.Minute, Limit: time.Minute, Warn: time.Second, HangUp: 100 * time.Millisecond, LostChecks: 2,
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
	c, l, no := s.Start(context.Background(), "b1")
	if no != nil {
		t.Fatalf("refused: %+v", no)
	}
	waitState(t, l, listening)
	return s, a, c, l
}

func TestHangUpEndsTheCallAndFreesTheSlot(t *testing.T) {
	b := newBots()
	s, a, c, l := begin(t, b)
	if _, _, no := s.Start(context.Background(), "b2"); no == nil || no.Reason != RefuseBusy {
		t.Fatalf("second call: %+v", no)
	}
	if bot, live := s.ActiveCall(); !live || bot != "b1" {
		t.Fatalf("live call: %q %v", bot, live)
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
	if a.pid != 4242 {
		t.Fatalf("the audio was opened for process %d", a.pid)
	}
	if bot, live := s.ActiveCall(); live {
		t.Fatalf("still live after the hangup: %q", bot)
	}
	if _, _, no := s.Resume("b1", "call-1", false); no == nil || no.Reason != RefuseGone {
		t.Fatalf("resume after the end: %+v", no)
	}
	<-c.done
	if _, _, no := s.Start(context.Background(), "b1"); no != nil {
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
		{"never appears", func(b *fakeBots) { b.onEnter = func(*fakeBots) {} }, EndNoAnswer, 1},
		{"started before the audio setting", func(b *fakeBots) { b.proc.Audio = false }, RefuseRestart, 0},
		{"no Claude Code in the pane", func(b *fakeBots) { b.procErr = errors.New("none") }, EndRefused, 0},
		{"another kind of bot", func(b *fakeBots) { b.foreign = true }, RefuseNotSupported, 0},
		{"stopped", func(b *fakeBots) { b.running = false }, RefuseNotRunning, 0},
	} {
		b := newBots()
		c.edit(b)
		s, _ := newService(b)
		_, l, no := s.Start(context.Background(), "b1")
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
	if _, _, no := s.Start(context.Background(), "b1"); no == nil || no.Reason != RefuseNoAudio {
		t.Errorf("no packages: %+v", no)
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
	if _, _, no := s.Resume("b2", "call-1", false); no == nil {
		t.Fatal("another bot's ticket joined the call")
	}
	_, l2, no := s.Resume("b1", "call-1", false)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	waitState(t, l2, listening)
	c.Alive(l2)
	time.Sleep(200 * time.Millisecond)
	if _, _, no := s.Resume("b1", "call-1", false); no == nil || no.Reason != RefuseAttached {
		t.Fatalf("a second tab must not take over an attached call: %+v", no)
	}
	c.EndFrom(l2, EndHangup)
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
	c, l, _ := s.Start(context.Background(), "b1")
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
	if _, _, no := s.Start(context.Background(), "b1"); no == nil {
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
		c, l, no := s.Start(context.Background(), "b1")
		if no != nil {
			t.Fatal(no)
		}
		waitState(t, l, listening)
		c.Detach(l)
		if _, l, no = s.Resume("b1", c.ID, false); no != nil {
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
		want string
	}{
		{"Enter did nothing", func(b *fakeBots) { b.onEnter = func(b *fakeBots) { b.typed = startCommand } }, "", []string{"Enter", "ctrl+u"}, EndNoAnswer},
		{"someone added to it", func(b *fakeBots) { b.after = " and more" }, startCommand + " and more", nil, EndRefused},
		{"replaced after Enter", func(b *fakeBots) { b.onEnter = func(b *fakeBots) { b.typed = "my own words" } }, "my own words", []string{"Enter"}, EndNoAnswer},
	} {
		b := newBots()
		c.edit(b)
		s, _ := newService(b)
		call, l, no := s.Start(context.Background(), "b1")
		if no != nil {
			t.Fatal(no)
		}
		if end := waitEnd(t, l); end.Reason != c.want {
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

func TestAnyPermissionModeMayCallAndKeepsItsMode(t *testing.T) {
	for _, name := range []string{"manual mode", "auto mode", "bypass permissions", "accept edits", "plan mode", "don't ask"} {
		b := newBots()
		b.mode = "  ⏵⏵ " + name + " on (shift+tab to cycle)"
		s, _, _, l := begin(t, b)
		b.set(func(b *fakeBots) { b.mode = "  ⏵⏵ auto mode on (shift+tab to cycle)" })
		time.Sleep(10 * s.Timing.Poll)
		b.set(func(b *fakeBots) { b.line = "✔ Call · thinking" })
		waitState(t, l, func(v View) bool { return v.State == StateThinking })
		s.HangUp("b1")
		if end := waitEnd(t, l); end.Reason != EndHangup {
			t.Errorf("%s: %+v", name, end)
		}
		if got := b.sent(); !slices.Equal(got, []string{"Enter", "ctrl+x h"}) {
			t.Errorf("%s: keys %v", name, got)
		}
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "claude-2.1.358", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheRealScreensOfClaudeCode(t *testing.T) {
	for name, want := range map[string]screenCall{
		"connecting.txt":     {shown: true, state: StateConnecting, text: "… Call · connecting…"},
		"listening.txt":      {shown: true, state: StateListening, text: "✔ Call · listening"},
		"midturn.txt":        {shown: true, state: StateListening, text: "✔ Call · listening"},
		"midturn-before.txt": {},
		"ended.txt":          {},
	} {
		if got := readCall(fixture(t, name)); got != want {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := startAnswer(fixture(t, "midturn.txt")); got != (startEcho{1, startedText}) {
		t.Errorf("answer %+v", got)
	}
}

func TestACallTypedDuringATurnIsAcceptedByItsFooter(t *testing.T) {
	b := newBots()
	before, after := fixture(t, "midturn-before.txt"), fixture(t, "midturn.txt")
	stale := strings.Replace(before, startedText, "Couldn't add voice calls to your login. Run /voice call to retry.", 1)
	b.reads = []string{stale}
	b.onEnter = func(b *fakeBots) {
		b.reads = []string{stale, stale, strings.Replace(after, "✔ Call · listening", "… Call · connecting…", 1), after}
	}
	s, _ := newService(b)
	_, l, no := s.Start(context.Background(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	s.HangUp("b1")
	waitEnd(t, l)
}

func TestTheUserHearsWhyACallDidNotConnect(t *testing.T) {
	for _, c := range []struct {
		name   string
		enter  func(b *fakeBots)
		reason string
		detail string
		keys   []string
	}{
		{"it says why", func(b *fakeBots) {
			b.reads = slices.Repeat([]string{"❯ /voice call\n  ⎿  Couldn't add voice calls to your login. Run /voice call to retry.\n❯ \n"}, 200)
		}, EndRefused, "Couldn't add voice calls to your login. Run /voice call to retry.", []string{"Enter"}},
		{"it stays at connecting", func(b *fakeBots) { b.line = "… Call · connecting…" }, EndNoAnswer, "… Call · connecting…", []string{"Enter", "ctrl+x h"}},
		{"it asks on the bot's screen", func(b *fakeBots) { b.composer = "dialog" }, EndScreenAsks, "", []string{"Enter"}},
		{"a screen nobody knows", func(b *fakeBots) { b.composer = "unready" }, EndScreenAsks, "", []string{"Enter"}},
		{"the bot waits for a permission", func(b *fakeBots) { b.blocked = true }, EndScreenAsks, "", []string{"Enter"}},
	} {
		b := newBots()
		b.onEnter = c.enter
		s, a := newService(b)
		call, l, _ := s.Start(context.Background(), "b1")
		end := waitEnd(t, l)
		<-call.done
		if end.Reason != c.reason || end.Detail != c.detail {
			t.Errorf("%s: %+v", c.name, end)
		}
		if got := b.sent(); !slices.Equal(got, c.keys) {
			t.Errorf("%s: keys %v", c.name, got)
		}
		if !a.dev.closed {
			t.Errorf("%s: the audio was left open", c.name)
		}
	}
}

func TestTheNextCallWaitsUntilTheLastOneIsSeenToEnd(t *testing.T) {
	b := newBots()
	b.noHangUp = true
	s, a, c, l := begin(t, b)
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
	<-c.done
	if !a.dev.closed {
		t.Fatal("the audio was left open")
	}
	_, l, _ = s.Start(context.Background(), "b2")
	if end := waitEnd(t, l); end.Reason != RefuseEnding || a.dev == nil || !a.dev.closed {
		t.Fatalf("the audio went to another bot while the last call still shows: %+v", end)
	}
	b.set(func(b *fakeBots) { b.noHangUp = false })
	_, l, _ = s.Start(context.Background(), "b2")
	if end := waitEnd(t, l); end.Reason != RefuseEnding {
		t.Fatalf("%+v", end)
	}
	for s.current != nil {
		time.Sleep(time.Millisecond)
	}
	_, l, no := s.Start(context.Background(), "b2")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	s.Shutdown(3 * time.Second)

	b = newBots()
	b.noHangUp = true
	s, _, c, l = begin(t, b)
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
	<-c.done
	b.set(func(b *fakeBots) { b.run = "r2"; b.line = "" })
	_, l, _ = s.Start(context.Background(), "b2")
	waitState(t, l, listening)
	s.Shutdown(3 * time.Second)
}

type fakeTalk struct {
	mu   sync.Mutex
	seen []string
}

func (f *fakeTalk) Started(_ context.Context, botID, runID, callID string, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, "started "+botID+" "+runID+" "+callID)
}

func (f *fakeTalk) Ended(callID string, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, "ended "+callID)
}

func (f *fakeTalk) events() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.seen) }

func TestEveryEndOfAnAnsweredCallClosesItsTalk(t *testing.T) {
	for name, end := range map[string]func(b *fakeBots, s *Service, c *Call){
		"hang up":        func(_ *fakeBots, s *Service, _ *Call) { s.HangUp("b1") },
		"bot restarted":  func(b *fakeBots, _ *Service, _ *Call) { b.set(func(b *fakeBots) { b.run = "r2" }) },
		"program closes": func(_ *fakeBots, s *Service, _ *Call) { s.Shutdown(3 * time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			b, talk := newBots(), &fakeTalk{}
			s, _ := newService(b)
			s.Talk = talk
			c, l, no := s.Start(context.Background(), "b1")
			if no != nil {
				t.Fatalf("refused: %+v", no)
			}
			waitState(t, l, listening)
			end(b, s, c)
			waitEnd(t, l)
			<-c.done
			if got := talk.events(); !slices.Equal(got, []string{"started b1 r1 call-1", "ended call-1"}) {
				t.Fatalf("%q", got)
			}
		})
	}
}

func TestAHangUpBeforeEnterNeverDialsTheCall(t *testing.T) {
	for name, hook := range map[string]func(b *fakeBots, hangUp func()){
		"the audio is ready":    func(b *fakeBots, hangUp func()) { b.onRead = hangUp },
		"the command was typed": func(b *fakeBots, hangUp func()) { b.onText = hangUp },
	} {
		b := newBots()
		s, a := newService(b)
		hook(b, func() { s.HangUp("b1") })
		c, l, no := s.Start(context.Background(), "b1")
		if no != nil {
			t.Fatal(no)
		}
		if end := waitEnd(t, l); end.Reason != EndHangup {
			t.Errorf("%s: %+v", name, end)
		}
		<-c.done
		if keys := b.sent(); slices.Contains(keys, "Enter") {
			t.Errorf("%s: the call was dialled after the hang-up: %v", name, keys)
		}
		b.set(func(b *fakeBots) {
			if b.typed != "" || b.line != "" {
				t.Errorf("%s: left on the screen: %q %q", name, b.typed, b.line)
			}
		})
		if _, live := s.ActiveCall(); live || !a.dev.closed {
			t.Errorf("%s: the call is still reserved or its audio open", name)
		}
	}
}

func TestACallEndedBeforeItsFooterShowsIsStillHungUp(t *testing.T) {
	for name, c := range map[string]struct {
		end  func(s *Service, a *fakeAudio)
		want string
	}{
		"hang-up":         {func(s *Service, _ *fakeAudio) { s.HangUp("b1") }, EndHangup},
		"the audio ended": {func(_ *Service, a *fakeAudio) { a.dev.Close() }, EndAudioFailed},
	} {
		b := newBots()
		s, a := newService(b)
		s.Timing.HangUp = 2 * time.Second
		shown := make(chan struct{})
		b.onEnter = func(b *fakeBots) {
			c.end(s, a)
			time.AfterFunc(60*time.Millisecond, func() {
				b.set(func(b *fakeBots) { b.line = "… Call · connecting…" })
				close(shown)
			})
		}
		early := false
		b.onHangUp = func() {
			a.dev.mu.Lock()
			early = a.dev.closed && c.want == EndHangup
			a.dev.mu.Unlock()
		}
		call, l, no := s.Start(context.Background(), "b1")
		if no != nil {
			t.Fatal(no)
		}
		if end := waitEnd(t, l); end.Reason != c.want {
			t.Errorf("%s: %+v", name, end)
		}
		<-call.done
		<-shown
		if b.shown() || !slices.Equal(b.sent(), []string{"Enter", "ctrl+x h"}) {
			t.Errorf("%s: Claude's call stays open, keys %v", name, b.sent())
		}
		if early {
			t.Errorf("%s: the audio was given back before Claude's call was hung up", name)
		}
	}
}
