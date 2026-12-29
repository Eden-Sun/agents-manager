package voicecall

import (
	"context"
	"encoding/binary"
	"slices"
	"strings"
	"testing"
	"time"
)

const cueTag = 0xC0C0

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
			binary.BigEndian.PutUint16(out[i], cueTag)
		}
		return out
	}
}

func userFrame(seq uint16, level int16) []byte {
	f := make([]byte, FrameBytes)
	binary.BigEndian.PutUint16(f, seq)
	binary.LittleEndian.PutUint16(f[2:], uint16(level))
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

func cues(d *fakeDevice) (n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.seqs {
		if s == cueTag {
			n++
		}
	}
	return n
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
	if d := <-talk.cued; d != 5*frameTime {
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
		"the user already talks": {before: func(_ *testing.T, c *Call, l *Link, _ *fakeDevice) { c.Mic(l, userFrame(1, 8000), time.Now()) }},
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

func TestTalkingStopsTheCueAndLosesNoWord(t *testing.T) {
	s, a, _ := greeter(newBots(), 200)
	c, l := dial(t, s)
	if got := decided(t, l); got != GreetSent {
		t.Fatal(got)
	}
	time.Sleep(60 * time.Millisecond)
	c.Mic(l, userFrame(0, 100), time.Now())
	time.Sleep(60 * time.Millisecond)
	before := cues(a.dev)
	time.Sleep(60 * time.Millisecond)
	if cues(a.dev) <= before {
		t.Fatal("quiet sound stopped the cue")
	}
	want := []uint16{1, 2, 3, 4, 5}
	for _, seq := range want {
		c.Mic(l, userFrame(seq, 8000), time.Now())
		time.Sleep(frameTime)
	}
	stopped := cues(a.dev)
	time.Sleep(200 * time.Millisecond)
	if cues(a.dev) > stopped || stopped >= 200 {
		t.Fatalf("the cue went on: %d then %d", stopped, cues(a.dev))
	}
	var got []uint16
	for _, seq := range a.dev.takeSeqs() {
		if seq != cueTag && seq != 0 {
			got = append(got, seq)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatal(got)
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
