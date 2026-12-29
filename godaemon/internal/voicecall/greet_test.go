package voicecall

import (
	"context"
	"encoding/binary"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	cueAt    = 5
	cueLevel = 1000
	cueMixed = cueLevel * cueGain / cueFull
)

func sample(f []byte, i int) int { return int(int16(binary.LittleEndian.Uint16(f[2*i:]))) }

func put(f []byte, i, v int) { binary.LittleEndian.PutUint16(f[2*i:], uint16(int16(v))) }

type cuedTalk struct {
	fakeTalk
	cued chan time.Duration
}

func (c *cuedTalk) Cued(_ string, from, to time.Time) { c.cued <- to.Sub(from) }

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
		if sample(f, cueAt) == cueMixed {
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
				if sample(f, 0) == 1 && sample(f, cueAt) != cueMixed {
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

func TestMixingKeepsTheUserAndDoesNotWrap(t *testing.T) {
	user, cue := userFrame(100, 32000), userFrame(0, 32000)
	got := mixCue(user, cue)
	if sample(got, 0) != 100 || sample(got, 1) != 32767 || sample(user, 1) != 32000 {
		t.Fatal(sample(got, 0), sample(got, 1), sample(user, 1))
	}
}
