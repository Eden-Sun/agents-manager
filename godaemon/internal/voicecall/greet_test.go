package voicecall

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type lineTalk struct {
	mu    sync.Mutex
	lines []string
}

func (t *lineTalk) Started(context.Context, string, string, string, time.Time) {}
func (t *lineTalk) Ended(string, time.Time)                                    {}

func (t *lineTalk) Lined(_, text string, _ time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, text)
}

func (t *lineTalk) got() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.lines...)
}

func lineFrame(seq int) []byte {
	f := make([]byte, FrameBytes)
	binary.LittleEndian.PutUint16(f, uint16(seq))
	binary.LittleEndian.PutUint16(f[2:], 5000)
	return f
}

func lineFrames(n int) func() [][]byte {
	return func() [][]byte {
		out := make([][]byte, n)
		for i := range out {
			out[i] = lineFrame(i)
		}
		return out
	}
}

type heardPhone struct {
	mu     sync.Mutex
	line   []int
	others int
}

func (p *heardPhone) listen(c *Call) {
	for {
		select {
		case <-c.done:
			return
		case <-c.SpeakerReady():
		}
		for {
			f, line, ok := c.SpeakerTagged()
			if !ok {
				break
			}
			p.mu.Lock()
			if line {
				p.line = append(p.line, int(binary.LittleEndian.Uint16(f)))
			} else {
				p.others++
			}
			p.mu.Unlock()
		}
	}
}

func (p *heardPhone) played() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.line...)
}

func opening(b *fakeBots, frames int) (*Service, *fakeAudio, *lineTalk) {
	s, a := newService(b)
	talk := &lineTalk{}
	s.Talk, s.Greeting = talk, lineFrames(frames)
	s.Timing.Hold = 2 * time.Second
	return s, a, talk
}

func dial(t *testing.T, s *Service) (*Call, *Link) {
	t.Helper()
	c, l, no := s.Start(context.Background(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	t.Cleanup(func() { c.End(EndHangup, ""); <-c.done })
	return c, l
}

func ringing(t *testing.T, s *Service) (*Call, *Link, *heardPhone) {
	t.Helper()
	c, l := dial(t, s)
	phone := &heardPhone{}
	go phone.listen(c)
	return c, l, phone
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func greeting(c *Call) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.view.Greeting
}

type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *logBuffer) line(call string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(line, "voice call connect") && strings.Contains(line, "call="+call+" ") {
			return line
		}
	}
	return ""
}

func logged(t *testing.T) *logBuffer {
	t.Helper()
	out := &logBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return out
}

func TestTheOpeningLineIsPlayedToThePhoneOnceAndRecordedOnce(t *testing.T) {
	b := newBots()
	s, _, talk := opening(b, 6)
	c, l, phone := ringing(t, s)
	eventually(t, "not played", func() bool { return len(phone.played()) == 6 })
	for i, seq := range phone.played() {
		if i != seq {
			t.Fatal(phone.played())
		}
	}
	if greeting(c) != GreetSent {
		t.Fatal(greeting(c))
	}
	if got := talk.got(); len(got) != 1 || got[0] != "主人你好，有什麼可以幫你的嗎？" {
		t.Fatal(got)
	}
	c.Hold(l)
	if _, no := c.reattach(time.Now(), true); no != nil {
		t.Fatal(no)
	}
	time.Sleep(100 * time.Millisecond)
	if len(phone.played()) != 6 || len(talk.got()) != 1 || greeting(c) != GreetSent {
		t.Fatal("played or recorded again", phone.played(), talk.got())
	}
}

func TestTheUsersSoundNeitherStopsTheLineNorIsChanged(t *testing.T) {
	b := newBots()
	s, a, _ := opening(b, 20)
	c, l, phone := ringing(t, s)
	eventually(t, "not started", func() bool { return len(phone.played()) > 0 })
	loud := lineFrame(999)
	for range 5 {
		c.Mic(l, loud, time.Now())
	}
	eventually(t, "the user's frames did not arrive", func() bool {
		a.dev.mu.Lock()
		defer a.dev.mu.Unlock()
		return slices.ContainsFunc(a.dev.written, func(f []byte) bool { return bytes.Equal(f, loud) })
	})
	c.Mute(context.Background(), l, true)
	eventually(t, "cut short", func() bool { return len(phone.played()) == 20 })
	a.dev.mu.Lock()
	defer a.dev.mu.Unlock()
	for _, f := range a.dev.written {
		if !bytes.Equal(f, loud) && !bytes.Equal(f, make([]byte, FrameBytes)) {
			t.Fatal("something else went into the bot's microphone")
		}
	}
}

type slowTalk struct{ took chan string }

func (s *slowTalk) Started(context.Context, string, string, string, time.Time) {}

func (s *slowTalk) Lined(string, string, time.Time) { time.Sleep(time.Second); s.took <- "line" }

func (s *slowTalk) Ended(string, time.Time) { s.took <- "end" }

func TestListeningFirstSeenByAPollAfterTheLimitPlaysNoLine(t *testing.T) {
	out := logged(t)
	b := newBots()
	b.onEnter = func(b *fakeBots) { b.line = "✔ Call · thinking" }
	s, _, talk := opening(b, 6)
	s.NewID = func() string { return t.Name() }
	s.Timing.Poll, s.Timing.Line = 600*time.Millisecond, 300*time.Millisecond
	c, _, phone := ringing(t, s)
	eventually(t, "not connected", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return !c.timing.listenedAt.IsZero()
	})
	b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
	eventually(t, "not skipped", func() bool { return greeting(c) != GreetPending })
	time.Sleep(100 * time.Millisecond)
	if greeting(c) != GreetSkipped || len(phone.played()) != 0 || len(talk.got()) != 0 {
		t.Fatal(greeting(c), phone.played(), talk.got())
	}
	c.End(EndHangup, "")
	<-c.done
	if n := strings.Count(out.text(), "voice call connect"); n != 1 {
		t.Fatal("connect lines", n, out.text())
	}
}

func TestEveryUserFrameReachesTheBotInOrderWhileTheLinePlaysAndTheRecorderIsSlow(t *testing.T) {
	b := newBots()
	s, a, _ := opening(b, 40)
	talk := &slowTalk{took: make(chan string, 2)}
	s.Talk = talk
	c, l, phone := ringing(t, s)
	eventually(t, "not started", func() bool { return len(phone.played()) > 0 })
	var want [][]byte
	for i := range 75 {
		want = append(want, lineFrame(1000+i))
		c.Mic(l, want[i], time.Now())
		time.Sleep(frameTime)
	}
	arrived := func() (out [][]byte) {
		a.dev.mu.Lock()
		defer a.dev.mu.Unlock()
		for _, f := range a.dev.written {
			if !bytes.Equal(f, make([]byte, FrameBytes)) {
				out = append(out, f)
			}
		}
		return out
	}
	eventually(t, "not all arrived", func() bool { return len(arrived()) >= len(want) })
	if !slices.EqualFunc(arrived(), want, bytes.Equal) {
		t.Fatal("the microphone's frames were changed, dropped or reordered")
	}
	if len(phone.played()) != 40 {
		t.Fatal("frames of the line", len(phone.played()))
	}
	c.End(EndHangup, "")
	<-c.done
	if first, second := <-talk.took, <-talk.took; first != "line" || second != "end" {
		t.Fatal(first, second)
	}
}

func TestARedialStopsTheLine(t *testing.T) {
	b := newBots()
	s, _, talk := opening(b, 200)
	c, _, phone := ringing(t, s)
	eventually(t, "not started", func() bool { return len(phone.played()) > 2 })
	c.setRedialling(true, NoticeRedial)
	c.setRedialling(false, NoticeRedialed)
	time.Sleep(60 * time.Millisecond)
	after := len(phone.played())
	time.Sleep(100 * time.Millisecond)
	if len(phone.played()) != after || after >= 100 || greeting(c) != GreetSkipped || len(talk.got()) != 0 {
		t.Fatal("it went on", after, len(phone.played()), greeting(c))
	}
}

func TestSomethingStopsTheLineForGood(t *testing.T) {
	for name, stop := range map[string]func(a *fakeAudio, c *Call, l *Link){
		"the bot's sound": func(a *fakeAudio, _ *Call, _ *Link) {
			a.dev.mu.Lock()
			a.dev.voice = true
			a.dev.mu.Unlock()
		},
		"hold":             func(_ *fakeAudio, c *Call, l *Link) { c.Hold(l) },
		"hang-up":          func(_ *fakeAudio, c *Call, l *Link) { c.EndFrom(l, EndHangup) },
		"the page is gone": func(_ *fakeAudio, c *Call, l *Link) { c.Detach(l) },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBots()
			s, a, talk := opening(b, 200)
			c, l, phone := ringing(t, s)
			eventually(t, "not started", func() bool { return len(phone.played()) > 2 })
			stop(a, c, l)
			time.Sleep(60 * time.Millisecond)
			after := len(phone.played())
			time.Sleep(100 * time.Millisecond)
			if len(phone.played()) != after || after >= 100 {
				t.Fatal("it went on", after, len(phone.played()))
			}
			if len(talk.got()) != 0 {
				t.Fatal("a line that was not really sent is in the record", talk.got())
			}
			if greeting(c) != GreetSkipped {
				t.Fatal(greeting(c))
			}
		})
	}
}

func TestNoLineWithoutSoundInAMeetingOrOutsideListening(t *testing.T) {
	for name, setup := range map[string]func(b *fakeBots, s *Service){
		"no file":      func(_ *fakeBots, s *Service) { s.Greeting = lineFrames(0) },
		"switched off": func(_ *fakeBots, s *Service) { s.Greeting = func() [][]byte { return nil } },
		"thinking": func(b *fakeBots, s *Service) {
			s.Timing.Line = 50 * time.Millisecond
			b.onEnter = func(b *fakeBots) { b.line = "✔ Call · thinking" }
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBots()
			s, _, talk := opening(b, 6)
			setup(b, s)
			c, _, phone := ringing(t, s)
			eventually(t, "not connected", func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				return !c.timing.listenedAt.IsZero()
			})
			time.Sleep(100 * time.Millisecond)
			want := ""
			if name == "thinking" {
				want = GreetSkipped
			}
			if len(phone.played()) != 0 || len(talk.got()) != 0 || greeting(c) != want {
				t.Fatal(phone.played(), talk.got(), greeting(c))
			}
		})
	}
	t.Run("meeting", func(t *testing.T) {
		b := newBots()
		s, _, talk := opening(b, 6)
		slot, ok := s.ReserveMeeting()
		if !ok {
			t.Fatal("no slot")
		}
		defer slot.Release()
		c, _, no := slot.Start(t.Context(), "b1", MeetingCall{Name: "x"})
		if no != nil {
			t.Fatal(no)
		}
		phone := &heardPhone{}
		go phone.listen(c)
		time.Sleep(200 * time.Millisecond)
		c.End(EndHangup, "")
		<-c.done
		if len(phone.played()) != 0 || len(talk.got()) != 0 {
			t.Fatal(phone.played())
		}
	})
}

func TestTheConnectLineTimesTheOpeningLine(t *testing.T) {
	out := logged(t)
	b := newBots()
	s, a, _ := opening(b, 6)
	s.NewID = func() string { return t.Name() }
	c, l, phone := ringing(t, s)
	ms := func(v int64) *int64 { return &v }
	c.Phone(c.trace.start, 0, ms(900), ms(10), ms(40))
	eventually(t, "not played", func() bool { return len(phone.played()) == 6 })
	a.dev.mu.Lock()
	a.dev.voice = true
	a.dev.mu.Unlock()
	eventually(t, "no connect line", func() bool { return out.line(t.Name()) != "" })
	got := out.line(t.Name())
	for _, want := range []string{"line_start_ms=", "line_end_ms=", "tap_to_line_ms=", "tap_to_sound_ms=", "first_bot_sound_ms="} {
		if !strings.Contains(got, want) {
			t.Fatal(want, got)
		}
	}
	if strings.Contains(got, "cue_") || strings.Contains(got, "主人") {
		t.Fatal(got)
	}
	_ = l
}

func TestTheConnectLineIsWrittenSoonWhenTheBotSpeaksBeforeTheLine(t *testing.T) {
	out := logged(t)
	b := newBots()
	b.onEnter = func(b *fakeBots) { b.line = "✔ Call · thinking" }
	s, a, _ := opening(b, 6)
	s.NewID = func() string { return t.Name() }
	s.Timing.Line = 5 * time.Second
	c, _, phone := ringing(t, s)
	eventually(t, "not connected", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return !c.timing.listenedAt.IsZero()
	})
	a.dev.mu.Lock()
	a.dev.voice = true
	a.dev.mu.Unlock()
	eventually(t, "no connect line", func() bool { return out.line(t.Name()) != "" })
	if got := out.line(t.Name()); !strings.Contains(got, "first_bot_sound_ms=") || strings.Contains(got, "line_start_ms=") || len(phone.played()) != 0 {
		t.Fatal(got, phone.played())
	}
}

func TestTheLineStartsWhenListeningComesShortlyAfterTheDial(t *testing.T) {
	for name, c := range map[string]struct {
		after time.Duration
		want  int
	}{"shortly": {0, 6}, "too late": {200 * time.Millisecond, 0}} {
		t.Run(name, func(t *testing.T) {
			b := newBots()
			b.onEnter = func(b *fakeBots) { b.line = "✔ Call · thinking" }
			s, _, _ := opening(b, 6)
			s.Timing.Line = 150 * time.Millisecond
			if name == "shortly" {
				s.Timing.Line = 3 * time.Second
			}
			call, _, phone := ringing(t, s)
			eventually(t, "not connected", func() bool {
				call.mu.Lock()
				defer call.mu.Unlock()
				return !call.timing.listenedAt.IsZero()
			})
			time.Sleep(c.after)
			b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
			time.Sleep(200 * time.Millisecond)
			b.set(func(b *fakeBots) { b.line = "✔ Call · thinking" })
			time.Sleep(20 * time.Millisecond)
			b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
			time.Sleep(200 * time.Millisecond)
			if got := len(phone.played()); got != c.want {
				t.Fatal("frames of the line", got)
			}
		})
	}
}
