package voicecall

import (
	"context"
	"encoding/binary"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	cueAt    = 5
	cueLevel = 1000
	cueMixed = 750
	cueLow   = 250
)

func sample(f []byte, i int) int { return int(int16(binary.LittleEndian.Uint16(f[2*i:]))) }

func put(f []byte, i, v int) { binary.LittleEndian.PutUint16(f[2*i:], uint16(int16(v))) }

type cuedTalk struct {
	fakeTalk
	cued   chan time.Duration
	userAt func() time.Time
}

func (c *cuedTalk) Cued(_ string, from, to time.Time, userAt func() time.Time) {
	c.userAt = userAt
	c.cued <- to.Sub(from)
}

func cueFrames(n int) func() [][]byte {
	return func() [][]byte {
		out := make([][]byte, n)
		for i := range out {
			out[i] = make([]byte, FrameBytes)
			put(out[i], cueAt, cueLevel)
		}
		return out
	}
}

func userFrame(seq, level int) []byte {
	f := make([]byte, FrameBytes)
	put(f, 0, seq)
	put(f, 1, level)
	return f
}

func greeter(b *fakeBots, frames int) (*Service, *fakeAudio, *cuedTalk) {
	s, a := newService(b)
	talk := &cuedTalk{cued: make(chan time.Duration, 4)}
	s.Talk, s.Greeting = talk, cueFrames(frames)
	return s, a, talk
}

func decided(t *testing.T, l *Link) string {
	t.Helper()
	var got string
	waitState(t, l, func(v View) bool {
		got = v.Greeting
		return v.Greeting == GreetSent || v.Greeting == GreetSkipped
	})
	return got
}

func written(d *fakeDevice) [][]byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.written)
}

func cues(d *fakeDevice) (n int) {
	for _, f := range written(d) {
		if v := sample(f, cueAt); v == cueMixed || v == cueLow {
			n++
		}
	}
	return n
}

func say(c *Call, l *Link, levels ...int) {
	for i, level := range levels {
		c.Mic(l, userFrame(i+1, level), time.Now())
		time.Sleep(frameTime)
	}
}

func delivered(d *fakeDevice) (seqs []int, levels []int) {
	for _, f := range written(d) {
		if seq := sample(f, 0); seq != 0 {
			seqs, levels = append(seqs, seq), append(levels, sample(f, 1))
		}
	}
	return seqs, levels
}

func waitCue(t *testing.T, d *fakeDevice) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); cues(d) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no cue")
		}
	}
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

func TestAConnectedCallIsGreetedOnceAndNotAgainOnResume(t *testing.T) {
	s, a, talk := greeter(newBots(), 5)
	s.Timing.Hold = time.Minute
	c, l := dial(t, s)
	waitState(t, l, func(v View) bool { return v.State == StateListening && v.Greeting == GreetPending })
	if got := decided(t, l); got != GreetSent {
		t.Fatal(got)
	}
	if d := <-talk.cued; d < 4*frameTime || d > time.Second {
		t.Fatal(d)
	}
	time.Sleep(200 * time.Millisecond)
	if n := cues(a.dev); n != 5 {
		t.Fatalf("%d cue frames", n)
	}
	c.Hold(l)
	_, again, no := s.Resume("b1", c.ID, false)
	if no != nil {
		t.Fatal(no)
	}
	time.Sleep(greetLead + 100*time.Millisecond)
	if n := cues(a.dev); n != 5 {
		t.Fatalf("%d cue frames after resume", n)
	}
	if first := (<-again.Events).(View); first.Greeting != GreetSent {
		t.Fatal(first)
	}
	steps := c.Steps()
	for _, name := range []string{"cue_start_ms", "cue_end_ms"} {
		if !slices.Contains(steps, any(name)) {
			t.Fatal(name, steps)
		}
	}
}

func TestTheGreetingIsSkipped(t *testing.T) {
	for name, c := range map[string]struct {
		screen func(b *fakeBots)
		before func(t *testing.T, c *Call, l *Link, d *fakeDevice)
	}{
		"muted on the phone":    {before: func(_ *testing.T, c *Call, l *Link, _ *fakeDevice) { c.Mute(context.Background(), l, true) }},
		"muted on the screen":   {screen: func(b *fakeBots) { b.line = "◯ Call muted · listening" }},
		"claude already speaks": {screen: func(b *fakeBots) { b.line = "✔ Call · speaking" }},
		"claude already heard": {before: func(_ *testing.T, _ *Call, _ *Link, d *fakeDevice) {
			d.mu.Lock()
			d.voice = true
			d.mu.Unlock()
		}},
		"the user already talked": {before: func(_ *testing.T, c *Call, l *Link, _ *fakeDevice) { say(c, l, 8000, 8000, 8000) }},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBots()
			if c.screen != nil {
				b.onEnter = c.screen
			}
			s, a, talk := greeter(b, 5)
			call, l := dial(t, s)
			waitState(t, l, func(v View) bool { return v.State != StateConnecting })
			if c.before != nil {
				c.before(t, call, l, a.dev)
			}
			if name != "muted on the screen" && name != "claude already speaks" {
				if got := decided(t, l); got != GreetSkipped {
					t.Fatal(got)
				}
			}
			time.Sleep(greetLead + 100*time.Millisecond)
			if cues(a.dev) != 0 || len(talk.cued) != 0 {
				t.Fatal("the cue was sent")
			}
		})
	}
}

func TestAHeldCallIsNotGreeted(t *testing.T) {
	s, a, talk := greeter(newBots(), 5)
	s.Timing.Hold = time.Minute
	c, l := dial(t, s)
	waitState(t, l, func(v View) bool { return v.State == StateListening })
	c.Hold(l)
	time.Sleep(greetLead + 100*time.Millisecond)
	if cues(a.dev) != 0 || len(talk.cued) != 0 {
		t.Fatal("the cue was sent")
	}
	_, again, no := s.Resume("b1", c.ID, false)
	if no != nil {
		t.Fatal(no)
	}
	if first := (<-again.Events).(View); first.Greeting != GreetSkipped {
		t.Fatal(first)
	}
}

func TestWithoutACueOrInAMeetingNothingChanges(t *testing.T) {
	for name, greeting := range map[string]func() [][]byte{"no greeting": nil, "no cue file": func() [][]byte { return nil }} {
		t.Run(name, func(t *testing.T) {
			s, a := newService(newBots())
			s.Greeting = greeting
			_, l := dial(t, s)
			waitState(t, l, func(v View) bool { return v.State == StateListening && v.Greeting == "" })
			time.Sleep(greetLead + 100*time.Millisecond)
			if cues(a.dev) != 0 {
				t.Fatal("something was injected")
			}
		})
	}
	s, a, talk := greeter(newBots(), 5)
	slot, _ := s.ReserveMeeting()
	defer slot.Release()
	c, l, no := slot.Start(t.Context(), "b1", MeetingCall{})
	if no != nil {
		t.Fatal(no)
	}
	defer func() { c.End(EndHangup, ""); <-c.done }()
	waitState(t, l, func(v View) bool { return v.State == StateListening && v.Greeting == "" })
	time.Sleep(greetLead + 100*time.Millisecond)
	if cues(a.dev) != 0 || len(talk.cued) != 0 {
		t.Fatal("a meeting was greeted")
	}
}

func TestUserAudioArrivesWholeWhateverItSoundsLike(t *testing.T) {
	for name, c := range map[string]struct {
		levels []int
		stops  bool
	}{
		"quiet speech":                  {levels: []int{300, 800, 1100, 1199, 800, 300, 1100, 1199}},
		"a single click":                {levels: []int{100, 30000, 100, 100, 100, 100}},
		"two clicks apart":              {levels: []int{9000, 100, 100, 100, 100, 100, 100, 9000, 100, 100, 100, 100, 100, 100, 9000}},
		"a gradual onset":               {levels: []int{200, 500, 800, 1100, 1400, 2000, 4000, 8000}, stops: true},
		"a quiet consonant, then vowel": {levels: []int{700, 700, 700, 700, 700, 9000, 9000, 9000, 9000}, stops: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, a, talk := greeter(newBots(), 100)
			call, l := dial(t, s)
			waitState(t, l, func(v View) bool { return v.State == StateListening })
			for end := time.Now().Add(3 * time.Second); cues(a.dev) == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("no cue")
				}
			}
			say(call, l, c.levels...)
			time.Sleep(100 * time.Millisecond)
			seqs, levels := delivered(a.dev)
			var want []int
			for i := range c.levels {
				want = append(want, i+1)
			}
			if !slices.Equal(seqs, want) || !slices.Equal(levels, c.levels) {
				t.Fatal(seqs, levels)
			}
			frames := written(a.dev)
			for _, f := range frames {
				if sample(f, 0) == 1 && sample(f, cueAt) == 0 {
					t.Fatal("the first frame was sent outside the cue")
				}
			}
			stopped := cues(a.dev)
			time.Sleep(100 * time.Millisecond)
			if went := cues(a.dev) > stopped; went == c.stops {
				t.Fatalf("cue still playing: %v", went)
			}
			if c.stops && len(talk.cued) != 0 {
				t.Fatal("a cue the user talked over was reported")
			}
		})
	}
}

func TestACueThatNeverPlayedIsNobodysLine(t *testing.T) {
	s, a, talk := greeter(newBots(), 50)
	c, l := dial(t, s)
	waitState(t, l, func(v View) bool { return v.State == StateListening })
	say(c, l, 8000, 8000, 8000)
	if got := decided(t, l); got != GreetSkipped {
		t.Fatal(got)
	}
	time.Sleep(greetLead + 100*time.Millisecond)
	c.End(EndHangup, "")
	<-c.done
	if cues(a.dev) != 0 || len(talk.cued) != 0 {
		t.Fatal("the cue was sent or reported")
	}
}

func TestAHoldDuringTheLeadEndsTheGreetingForGood(t *testing.T) {
	s, a, talk := greeter(newBots(), 5)
	s.Timing.Hold = time.Minute
	c, l := dial(t, s)
	waitState(t, l, func(v View) bool { return v.State == StateListening })
	c.Hold(l)
	_, again, no := s.Resume("b1", c.ID, false)
	if no != nil {
		t.Fatal(no)
	}
	c.Alive(again)
	time.Sleep(greetLead + 200*time.Millisecond)
	if cues(a.dev) != 0 || len(talk.cued) != 0 {
		t.Fatal("the cue was sent")
	}
}

func TestSomethingElseStopsACueAlreadyPlaying(t *testing.T) {
	for name, stop := range map[string]func(b *fakeBots, c *Call, l *Link, d *fakeDevice){
		"redial":     func(_ *fakeBots, c *Call, _ *Link, _ *fakeDevice) { c.setRedialling(true, NoticeRedial) },
		"phone mute": func(_ *fakeBots, c *Call, l *Link, _ *fakeDevice) { c.Mute(context.Background(), l, true) },
		"terminal mute": func(b *fakeBots, _ *Call, _ *Link, _ *fakeDevice) {
			b.set(func(b *fakeBots) { b.line = "◯ Call muted · listening" })
		},
		"claude speaking": func(b *fakeBots, _ *Call, _ *Link, _ *fakeDevice) {
			b.set(func(b *fakeBots) { b.line = "✔ Call · speaking" })
		},
		"claude heard": func(_ *fakeBots, _ *Call, _ *Link, d *fakeDevice) {
			d.mu.Lock()
			d.voice = true
			d.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBots()
			s, a, _ := greeter(b, 200)
			c, l := dial(t, s)
			waitState(t, l, func(v View) bool { return v.State == StateListening })
			for end := time.Now().Add(3 * time.Second); cues(a.dev) == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("no cue")
				}
			}
			stop(b, c, l, a.dev)
			time.Sleep(100 * time.Millisecond)
			stopped := cues(a.dev)
			time.Sleep(100 * time.Millisecond)
			if cues(a.dev) != stopped || stopped >= 100 {
				t.Fatal("the cue went on", stopped, cues(a.dev))
			}
		})
	}
}

func TestTheConnectLineCarriesTheFirstBotSound(t *testing.T) {
	s, a, _ := greeter(newBots(), 3)
	c, l := dial(t, s)
	decided(t, l)
	a.dev.mu.Lock()
	a.dev.voice = true
	a.dev.mu.Unlock()
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		var names []string
		for _, v := range c.Steps() {
			if name, ok := v.(string); ok {
				names = append(names, name)
			}
		}
		if strings.Contains(strings.Join(names, " "), "first_bot_sound_ms") {
			return
		}
		if time.Now().After(end) {
			t.Fatal(names)
		}
	}
}

func wave(level int, period int) []byte {
	f := make([]byte, FrameBytes)
	for i := range FrameBytes / 2 {
		envelope := 0.3 + 0.7*math.Abs(math.Sin(float64(i)/97))
		put(f, i, int(float64(level)*envelope*math.Sin(2*math.Pi*float64(i)/float64(period))))
	}
	return f
}

func TestMixingNeverClipsOrAltersTheUsersPartOfTheWave(t *testing.T) {
	for _, level := range []int{0, 300, 13000, 31000, 32767} {
		for _, gain := range []float64{cueGain, cueDuck} {
			user, cue := wave(level, 160), wave(30000, 109)
			got := mixCue(user, cue, gain)
			room := min(gain, float64(fullPeak-framePeak(user))/float64(framePeak(cue)))
			for i := range FrameBytes / 2 {
				if added := sample(got, i) - sample(user, i); added != int(float64(sample(cue, i))*room) {
					t.Fatalf("level %d gain %v sample %d: user %d cue %d out %d", level, gain, i, sample(user, i), sample(cue, i), sample(got, i))
				}
			}
		}
	}
	opposed := mixCue(userFrame(300, -400), userFrame(-400, 300), cueDuck)
	if sample(opposed, 0) != 200 || sample(opposed, 1) != -325 {
		t.Fatal(sample(opposed, 0), sample(opposed, 1))
	}
}

func TestTheCueDucksAtTheFirstPlausibleSpeech(t *testing.T) {
	s, a, talk := greeter(newBots(), 30)
	c, l := dial(t, s)
	waitState(t, l, func(v View) bool { return v.State == StateListening })
	waitCue(t, a.dev)
	say(c, l, 700)
	if got := decided(t, l); got != GreetSent {
		t.Fatal(got)
	}
	time.Sleep(700 * time.Millisecond)
	low := 0
	for _, f := range written(a.dev) {
		if sample(f, cueAt) == cueLow {
			low++
		}
	}
	if low == 0 || cues(a.dev) != 30 || len(talk.cued) != 0 {
		t.Fatal(low, cues(a.dev), len(talk.cued))
	}
}

func TestOnlyACueSomeoneWasReadingCounts(t *testing.T) {
	s, a, talk := greeter(newBots(), 5)
	c, l := dial(t, s)
	waitState(t, l, func(v View) bool { return v.State == StateListening })
	a.dev.mu.Lock()
	a.dev.deafMic = true
	a.dev.mu.Unlock()
	if got := decided(t, l); got != GreetSkipped {
		t.Fatal(got)
	}
	c.End(EndHangup, "")
	<-c.done
	if len(talk.cued) != 0 {
		t.Fatal("reported")
	}
}

func TestACueCutShortIsNobodysLine(t *testing.T) {
	for name, stop := range map[string]func(c *Call, l *Link){
		"mute":   func(c *Call, l *Link) { c.Mute(context.Background(), l, true) },
		"hold":   func(c *Call, l *Link) { c.Hold(l) },
		"redial": func(c *Call, _ *Link) { c.setRedialling(true, NoticeRedial) },
	} {
		t.Run(name, func(t *testing.T) {
			s, a, talk := greeter(newBots(), 100)
			s.Timing.Hold = time.Minute
			c, l := dial(t, s)
			waitState(t, l, func(v View) bool { return v.State == StateListening })
			waitCue(t, a.dev)
			stop(c, l)
			c.End(EndHangup, "")
			<-c.done
			if len(talk.cued) != 0 {
				t.Fatal("reported")
			}
		})
	}
}

type slowAudio struct {
	*fakeAudio
	open chan struct{}
}

func (a slowAudio) Open(ctx context.Context, o Owner, pid int) (Device, error) {
	<-a.open
	return a.fakeAudio.Open(ctx, o, pid)
}

func TestWhatHappensBeforeTheCueExistsStillCounts(t *testing.T) {
	events := map[string]func(t *testing.T, s *Service, c *Call, l *Link) *Link{
		"nothing": func(_ *testing.T, _ *Service, _ *Call, l *Link) *Link { return l },
		"hold": func(t *testing.T, s *Service, c *Call, l *Link) *Link {
			c.Hold(l)
			_, again, no := s.Resume("b1", c.ID, false)
			if no != nil {
				t.Fatal(no)
			}
			c.Alive(again)
			return again
		},
		"disconnect and reconnect": func(t *testing.T, s *Service, c *Call, l *Link) *Link {
			c.Detach(l)
			_, again, no := s.Resume("b1", c.ID, false)
			if no != nil {
				t.Fatal(no)
			}
			return again
		},
		"speech": func(_ *testing.T, _ *Service, c *Call, l *Link) *Link { say(c, l, 8000, 8000, 8000); return l },
		"mute and unmute": func(_ *testing.T, _ *Service, c *Call, l *Link) *Link {
			c.Mute(context.Background(), l, true)
			c.Mute(context.Background(), l, false)
			return l
		},
	}
	for _, slow := range []string{"device", "cue"} {
		for name, happen := range events {
			t.Run(slow+" "+name, func(t *testing.T) {
				s, a, talk := greeter(newBots(), 5)
				s.Timing.Hold = time.Minute
				gate, reached := make(chan struct{}), make(chan struct{})
				if slow == "device" {
					s.Audio = slowAudio{a, gate}
					close(reached)
				} else {
					s.Greeting = func() [][]byte { close(reached); <-gate; return cueFrames(5)() }
				}
				c, l := dial(t, s)
				<-reached
				l = happen(t, s, c, l)
				close(gate)
				want := GreetSkipped
				if name == "nothing" {
					want = GreetSent
				}
				if got := decided(t, l); got != want {
					t.Fatal(got)
				}
				time.Sleep(greetLead + 100*time.Millisecond)
				if (cues(a.dev) != 0) != (name == "nothing") || (len(talk.cued) != 0) != (name == "nothing") {
					t.Fatal(cues(a.dev), len(talk.cued))
				}
			})
		}
	}
}

func TestAReplacingCallHasItsOwnGreetingAndTheHeldOneNeverGreetsAgain(t *testing.T) {
	for name, midCue := range map[string]bool{"held before the cue": false, "held during the cue": true} {
		for _, bot := range []string{"b1", "b2"} {
			t.Run(name+", replaced by "+bot, func(t *testing.T) {
				s, a, talk := greeter(newBots(), 40)
				s.Timing.Hold = time.Minute
				sequentialIDs(s, "call-1", "call-2")
				old, l := dial(t, s)
				waitState(t, l, func(v View) bool { return v.State == StateListening })
				oldDev := a.dev
				if midCue {
					waitCue(t, oldDev)
				}
				old.Detach(l)
				_, l2, no := s.Start(t.Context(), bot)
				if no != nil {
					t.Fatal(no)
				}
				<-old.done
				played := cues(oldDev)
				if got := decided(t, l2); got != GreetSent {
					t.Fatal(got)
				}
				select {
				case <-talk.cued:
				case <-time.After(3 * time.Second):
					t.Fatal("the new call's cue was not reported")
				}
				if cues(a.dev) != 40 || cues(oldDev) != played || played >= 40 || (!midCue && played != 0) || len(talk.cued) != 0 {
					t.Fatal(cues(a.dev), played, cues(oldDev), len(talk.cued))
				}
			})
		}
	}
}

func TestTheCueLengthReachesThePageAndTheUsersFirstSoundAfterItIsKept(t *testing.T) {
	for _, frames := range []int{5, 100} {
		s, _, talk := greeter(newBots(), frames)
		c, l := dial(t, s)
		var ms int64
		waitState(t, l, func(v View) bool { ms = v.GreetingMS; return v.State == StateListening })
		if ms != int64(frames)*20 {
			t.Fatalf("greeting_ms %d for %d frames", ms, frames)
		}
		if got := decided(t, l); got != GreetSent {
			t.Fatal(got)
		}
		<-talk.cued
		if !talk.userAt().IsZero() {
			t.Fatal("nobody spoke")
		}
		before := time.Now()
		say(c, l, 0, userMaybePeak, userMaybePeak)
		if at := talk.userAt(); at.Before(before) || at.After(before.Add(3*frameTime)) {
			t.Fatal(at.Sub(before))
		}
	}
}

func TestSoundJustBeforeTheCueCountsForItsLine(t *testing.T) {
	s, a, talk := greeter(newBots(), 5)
	s.Audio = slowAudio{a, make(chan struct{})}
	c, l := dial(t, s)
	before := time.Now()
	say(c, l, userMaybePeak)
	time.Sleep(duckHold)
	close(s.Audio.(slowAudio).open)
	if got := decided(t, l); got != GreetSent {
		t.Fatal(got)
	}
	<-talk.cued
	if at := talk.userAt(); at.Before(before) || at.After(before.Add(frameTime)) {
		t.Fatal(at)
	}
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

func (l *logBuffer) line() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(line, "voice call connect") && strings.Contains(line, "cue_frames=20 ") {
			return line
		}
	}
	return ""
}

type hookedAudio struct {
	*fakeAudio
	wrote func()
}

func (a hookedAudio) Open(ctx context.Context, o Owner, pid int) (Device, error) {
	if _, err := a.fakeAudio.Open(ctx, o, pid); err != nil {
		return nil, err
	}
	return hookedDevice{a.dev, a.wrote}, nil
}

type hookedDevice struct {
	*fakeDevice
	wrote func()
}

func (d hookedDevice) WriteMicProven(f []byte) (bool, error) {
	if v := sample(f, cueAt); v == cueMixed || v == cueLow {
		d.wrote()
	}
	return d.fakeDevice.WriteMicProven(f)
}

func TestTheConnectLineSaysWhyACueWasNotClean(t *testing.T) {
	for name, c := range map[string]struct {
		deaf   bool
		during []int
		want   string
	}{
		"clean":                                {want: "cue_proven=20 cue_overlap=0"},
		"the last frame ducked and heard on":   {during: []int{19, 20}, want: "cue_proven=20 cue_overlap=1"},
		"heard only while the last is written": {during: []int{20}, want: "cue_proven=20 cue_overlap=1"},
		"not proven":                           {deaf: true, want: "cue_proven=0 cue_overlap=0"},
	} {
		t.Run(name, func(t *testing.T) {
			logged := &logBuffer{}
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
			defer slog.SetDefault(old)
			s, a, _ := greeter(newBots(), 20)
			var call *Call
			var l *Link
			ready, written := make(chan struct{}), 0
			s.Audio = hookedAudio{a, func() {
				<-ready
				written++
				if slices.Contains(c.during, written) {
					for range 3 {
						call.Mic(l, userFrame(1, userMaybePeak), time.Now())
					}
				}
			}}
			call, l = dial(t, s)
			close(ready)
			waitState(t, l, func(v View) bool { return v.State == StateListening })
			a.dev.mu.Lock()
			a.dev.deafMic = c.deaf
			a.dev.mu.Unlock()
			for end := time.Now().Add(3 * time.Second); cues(a.dev) < 20; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the cue did not finish")
				}
			}
			time.Sleep(5 * frameTime)
			call.End(EndHangup, "")
			<-call.done
			for end := time.Now().Add(3 * time.Second); logged.line() == ""; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("no connect line")
				}
			}
			if got := logged.line(); !strings.HasSuffix(got, c.want) {
				t.Fatal(got)
			}
		})
	}
}

func connectLine(t *testing.T, frames int, deaf bool, edit func(b *fakeBots, a *fakeAudio, c *Call, l *Link)) string {
	t.Helper()
	logged := &logBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	b := newBots()
	b.page = "User (voice): 請跟使用者打個招呼。\n"
	s, a, _ := greeter(b, frames)
	s.NewID = func() string { return t.Name() }
	call, l := dial(t, s)
	waitState(t, l, func(v View) bool { return v.State == StateListening })
	edit(b, a, call, l)
	find := func() string {
		logged.mu.Lock()
		defer logged.mu.Unlock()
		for _, line := range strings.Split(logged.b.String(), "\n") {
			if strings.Contains(line, "voice call connect") && strings.Contains(line, "call="+t.Name()+" ") {
				return line
			}
		}
		return ""
	}
	for end := time.Now().Add(3 * time.Second); find() == ""; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			call.End(EndHangup, "")
			break
		}
	}
	for find() == "" {
		time.Sleep(time.Millisecond)
	}
	return find()
}

func answer(a *fakeAudio) {
	a.dev.mu.Lock()
	a.dev.voice = true
	a.dev.mu.Unlock()
}

func TestTheConnectLineCarriesTheCueCaptionAndSpeaking(t *testing.T) {
	got := connectLine(t, 3, false, func(b *fakeBots, a *fakeAudio, c *Call, l *Link) {
		decided(t, l)
		time.Sleep(10 * frameTime)
		b.set(func(b *fakeBots) {
			b.page += "\n⏺ hello\n\nUser (voice): 請跟使用者打個招呼。\n"
			b.line = "✔ Call · speaking"
		})
		waitState(t, l, func(v View) bool { return v.State == StateSpeaking })
		time.Sleep(20 * time.Millisecond)
		answer(a)
	})
	for _, want := range []string{"cue_caption_ms=", "speaking_ms=", "first_bot_sound_ms="} {
		if !strings.Contains(got, want) {
			t.Fatal(want, got)
		}
	}
	if strings.Contains(got, "招呼") {
		t.Fatal("text in the log")
	}
}

func TestAnEarlierCueOnTheScreenIsNotThisCallsCaption(t *testing.T) {
	got := connectLine(t, 3, false, func(_ *fakeBots, a *fakeAudio, _ *Call, l *Link) {
		decided(t, l)
		answer(a)
	})
	if strings.Contains(got, "cue_caption_ms") || !strings.Contains(got, "first_bot_sound_ms=") {
		t.Fatal(got)
	}
}

func TestTheConnectLineWithoutACueOrWithACancelledOne(t *testing.T) {
	for name, c := range map[string]struct {
		frames int
		screen string
	}{"no cue file": {frames: 0}, "cancelled": {frames: 3, screen: "◯ Call muted · listening"}} {
		t.Run(name, func(t *testing.T) {
			got := connectLine(t, c.frames, false, func(b *fakeBots, _ *fakeAudio, _ *Call, _ *Link) {
				if c.screen != "" {
					b.set(func(b *fakeBots) { b.line = c.screen })
				}
			})
			if strings.Contains(got, "cue_caption_ms") || strings.Contains(got, "cue_start_ms") || !strings.Contains(got, "listening_ms=") {
				t.Fatal(got)
			}
		})
	}
}

type countingBots struct {
	*fakeBots
	screens, composers *atomic.Int64
}

func (b countingBots) Screen(ctx context.Context, id, run string) (string, error) {
	b.screens.Add(1)
	return b.fakeBots.Screen(ctx, id, run)
}

func (b countingBots) Composer(ctx context.Context, id, run string) (string, error) {
	b.composers.Add(1)
	return b.fakeBots.Composer(ctx, id, run)
}

func TestOnlyTheDialAfterTypingPollsFaster(t *testing.T) {
	for name, meeting := range map[string]bool{"phone call": false, "meeting": true} {
		t.Run(name, func(t *testing.T) {
			b := newBots()
			b.onEnter = func(b *fakeBots) { b.line = "✔ Call · connecting" }
			counted := countingBots{b, &atomic.Int64{}, &atomic.Int64{}}
			s, _ := newService(b)
			s.Bots = counted
			s.Timing.Dial, s.Timing.Connect, s.Timing.Poll, s.Timing.Start = 100*time.Millisecond, 10*time.Millisecond, 200*time.Millisecond, 5*time.Second
			s.Timing.Talk = time.Hour
			var l *Link
			var c *Call
			if meeting {
				slot, ok := s.ReserveMeeting()
				if !ok {
					t.Fatal("no slot")
				}
				defer slot.Release()
				c, l, _ = slot.Start(t.Context(), "b1", MeetingCall{Name: "x"})
			} else {
				c, l = dial(t, s)
			}
			for len(b.sent()) == 0 {
				time.Sleep(time.Millisecond)
			}
			before := counted.screens.Load()
			time.Sleep(500 * time.Millisecond)
			dialling := counted.screens.Load() - before
			if meeting && dialling > 16 || !meeting && dialling < 25 {
				t.Fatal("screen reads while connecting", dialling)
			}
			b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
			waitState(t, l, func(v View) bool { return v.State == StateListening })
			if meeting {
				c.End(EndHangup, "")
				<-c.done
				return
			}
			time.Sleep(100 * time.Millisecond)
			before = counted.screens.Load()
			time.Sleep(600 * time.Millisecond)
			if got := counted.screens.Load() - before; got > 4 {
				t.Fatal("screen reads once connected", got)
			}
		})
	}
}

func TestTheComposerIsNotReadFasterThanBefore(t *testing.T) {
	b := newBots()
	b.onEnter = func(*fakeBots) {}
	counted := countingBots{b, &atomic.Int64{}, &atomic.Int64{}}
	s, _ := newService(b)
	s.Bots = counted
	s.Timing.Dial, s.Timing.Connect, s.Timing.Start = 100*time.Millisecond, 10*time.Millisecond, 600*time.Millisecond
	_, l := dial(t, s)
	waitEnd(t, l)
	if got := counted.composers.Load(); got > 10 {
		t.Fatal("composer reads", got)
	}
}

type speaksAfterListening struct {
	*fakeBots
	listened *atomic.Int64
}

func (b speaksAfterListening) Screen(ctx context.Context, id, run string) (string, error) {
	screen, err := b.fakeBots.Screen(ctx, id, run)
	if strings.Contains(screen, "Call · listening") && b.listened.Add(1) > 1 {
		screen = strings.Replace(screen, "Call · listening", "Call · speaking", 1)
	}
	return screen, err
}

func TestSpeakingAtTheLastLookBeforeTheCueIsInTheLine(t *testing.T) {
	logged := &logBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	b := newBots()
	s, _, _ := greeter(b, 3)
	s.Bots = speaksAfterListening{b, &atomic.Int64{}}
	s.NewID = func() string { return t.Name() }
	_, l := dial(t, s)
	if got := decided(t, l); got == GreetSent {
		t.Fatal(got)
	}
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		logged.mu.Lock()
		text := logged.b.String()
		logged.mu.Unlock()
		if i := strings.Index(text, "call="+t.Name()+" "); i >= 0 {
			if line, _, _ := strings.Cut(text[i:], "\n"); !strings.Contains(line, "speaking_ms=") {
				t.Fatal(line)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatal("no line")
		}
	}
}

func TestALaterIdenticalSentenceIsNotTheCue(t *testing.T) {
	const said = "\n⏺ hello\n\nUser (voice): 請跟使用者打個招呼。\n"
	for name, c := range map[string]struct {
		frames int
		end    func(b *fakeBots, a *fakeAudio, c *Call, l *Link)
	}{
		"logged": {frames: 3, end: func(_ *fakeBots, a *fakeAudio, _ *Call, _ *Link) { answer(a) }},
		"cancelled": {frames: 200, end: func(b *fakeBots, _ *fakeAudio, _ *Call, _ *Link) {
			b.set(func(b *fakeBots) { b.line = "✔ Call · speaking" })
		}},
		"spoken over": {frames: 200, end: func(_ *fakeBots, _ *fakeAudio, c *Call, l *Link) {
			say(c, l, userVoicePeak, userVoicePeak, userVoicePeak)
			c.mu.Lock()
			proven, dropped := c.gate.proven, c.gate.dropped
			c.mu.Unlock()
			if proven == 0 || !dropped {
				t.Error("the user did not interrupt the cue", proven, dropped)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBots()
			s, a, _ := greeter(b, c.frames)
			call, l := dial(t, s)
			decided(t, l)
			time.Sleep(3 * frameTime)
			c.end(b, a, call, l)
			time.Sleep(100 * time.Millisecond)
			b.set(func(b *fakeBots) { b.page += said })
			time.Sleep(100 * time.Millisecond)
			call.End(EndHangup, "")
			<-call.done
			if call.trace.marked(stepCueCaption) {
				t.Fatal("counted as the cue")
			}
		})
	}
}

type unreadyOnce struct {
	*fakeBots
	after *atomic.Int64
}

func (b unreadyOnce) Composer(ctx context.Context, id, run string) (string, error) {
	if len(b.sent()) == 0 {
		return b.fakeBots.Composer(ctx, id, run)
	}
	if b.after.Add(1) == 1 {
		return "unready", nil
	}
	return "empty", nil
}

func TestOnlyAFreshComposerReadCanFindItHidden(t *testing.T) {
	b := newBots()
	b.onEnter = func(*fakeBots) {}
	s, _ := newService(b)
	after := &atomic.Int64{}
	s.Bots = unreadyOnce{b, after}
	s.Timing.Dial, s.Timing.Connect, s.Timing.Hidden, s.Timing.Start = 200*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond, 5*time.Second
	_, l := dial(t, s)
	for end := time.Now().Add(3 * time.Second); after.Load() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the composer was not read again")
		}
	}
	b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
	waitState(t, l, listening)
}

func TestALineOnTheScreenBeforeTheCueStartsIsNotItsCaption(t *testing.T) {
	const said = "User (voice): 請跟使用者打個招呼。"
	w := watchCue("")
	if w.heard(said, false) || w.heard(said, true) {
		t.Fatal("an earlier line was taken for the cue")
	}
	if !w.heard(said+"\n\n⏺ hello\n\n"+said, true) {
		t.Fatal("the cue's own line was missed")
	}
}
