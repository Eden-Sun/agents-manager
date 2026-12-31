package voicecall

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func noise(r *rand.Rand, i int) int {
	if r.Float64() < 0.15 {
		return 200 + r.IntN(301)
	}
	return 100 + i%7*4
}

func unevenNoise(r *rand.Rand, _ int) int { return 100 + r.IntN(401) }

func quietRoom(r *rand.Rand, _ int) int { return 10 + r.IntN(20) }

func quietSpeech(i int) int {
	return []int{120, 260, 420, 500, 480, 510, 460, 380, 300, 220, 90, 40}[i%12]
}

type sounds func(r *rand.Rand, i int) int

func withSpeech(room sounds, from, to int) sounds {
	return func(r *rand.Rand, i int) int {
		if i < from || i >= to {
			return room(r, i)
		}
		return room(r, i) + quietSpeech(i)
	}
}

func dropAfter(seed uint64, sound sounds, frames int) string {
	r := rand.New(rand.NewPCG(seed, 1))
	c := &Call{s: &Service{}}
	c.gate.load(hintFrames(40)())
	now := time.Now().Add(-190 * frameTime)
	tick := func(i int) {
		now = now.Add(frameTime)
		c.userVoiceLocked(userFrame(0, sound(r, i)), now)
	}
	for i := -150; i < 0; i++ {
		tick(i + 150)
	}
	c.gate.start(now)
	for i := range 40 {
		tick(i + 150)
		c.gate.mix(make([]byte, FrameBytes), now)
		c.cueWritten(true)
	}
	for i := range frames {
		tick(i + 190)
	}
	return c.drop.why
}

func TestRoomNoiseKeepsTheDropAndQuietSpeechEndsOrPreventsIt(t *testing.T) {
	const after = 150
	for name, c := range map[string]struct {
		sound   sounds
		want    []string
		allowed int
	}{
		"some quiet speech, then a pause":    {withSpeech(quietRoom, 10, 100), []string{"", dropUnclear}, 0},
		"a quiet room":                       {quietRoom, []string{dropOpen}, 0},
		"hum and rustle":                     {noise, []string{dropOpen}, 3},
		"uneven noise of 100 to 500":         {unevenNoise, []string{dropOpen}, 3},
		"quiet speech after the hint":        {withSpeech(quietRoom, 220, 260), []string{dropUser}, 0},
		"quiet speech after it, over noise":  {withSpeech(noise, 220, 260), []string{dropUser}, 0},
		"quiet speech during the hint":       {withSpeech(quietRoom, 155, 185), []string{""}, 0},
		"the same over noise":                {withSpeech(noise, 155, 185), []string{""}, 0},
		"quiet speech just before the hint":  {withSpeech(quietRoom, 80, 120), []string{"", dropUnclear}, 0},
		"the same before it, over noise":     {withSpeech(noise, 80, 120), []string{"", dropUnclear}, 0},
		"quiet speech all the time":          {withSpeech(quietRoom, 0, 1000), []string{"", dropUnclear, dropUser}, 0},
		"quiet speech up to the hint, quiet": {withSpeech(quietRoom, 0, 150), []string{"", dropUnclear}, 0},
	} {
		wrong, last := 0, ""
		for seed := range uint64(60) {
			if got := dropAfter(seed, c.sound, after); !slices.Contains(c.want, got) {
				wrong, last = wrong+1, got
			}
		}
		if wrong > c.allowed {
			t.Errorf("%s: wrong in %d of 60, last %q", name, wrong, last)
		}
	}
}

func TestWithoutARoomLevelNothingIsDropped(t *testing.T) {
	c := &Call{s: &Service{}}
	c.gate.load(hintFrames(1)())
	for range roomLeast - 1 {
		c.gate.heard(userFrame(0, 20), time.Now())
	}
	c.gate.start(time.Now())
	c.gate.mix(userFrame(0, 20), time.Now())
	c.cueWritten(true)
	if c.drop.take(true, time.Now()) || c.drop.why != dropUnclear {
		t.Fatal(c.drop.why)
	}
}

type slowTalk struct {
	hintTalk
	took chan string
}

func (s *slowTalk) Lined(string, string, time.Time) { time.Sleep(time.Second); s.took <- "line" }

func (s *slowTalk) Cued(string, time.Time, time.Time, func() time.Time) {
	time.Sleep(time.Second)
	s.took <- "hint"
}

func (s *slowTalk) Ended(string, time.Time) { s.took <- "end" }

func TestASlowRecorderNeverDelaysTheMicrophone(t *testing.T) {
	s, a, _ := hinting(12, 3)
	talk := &slowTalk{took: make(chan string, 4)}
	s.Talk = talk
	c, l, phone := hearing(t, s)
	var want []int
	for i := range 75 {
		want = append(want, i+1)
		c.Mic(l, userFrame(i+1, 20), time.Now())
		time.Sleep(frameTime)
	}
	eventually(t, "not all arrived", func() bool { seqs, _ := arrived(a.dev); return len(seqs) >= 75 })
	if seqs, _ := arrived(a.dev); !slices.Equal(seqs, want) {
		t.Fatal(seqs)
	}
	if _, lines := phone.heard(); lines != 12 {
		t.Fatal("line frames", lines)
	}
	c.End(EndHangup, "")
	<-c.done
	got := []string{<-talk.took, <-talk.took, <-talk.took}
	if !slices.Contains(got[:2], "line") || !slices.Contains(got[:2], "hint") || got[2] != "end" {
		t.Fatal(got)
	}
}

func TestAnEchoOfTheLineNeverLetsTheReplyCutIt(t *testing.T) {
	for name, during := range map[string]bool{"during the hint": true, "after the hint": false} {
		t.Run(name, func(t *testing.T) {
			hint := 4
			if during {
				hint = 20
			}
			s, a, _ := hinting(50, hint)
			c, l, phone := hearing(t, s)
			if during {
				eventually(t, "no hint", func() bool { return hints(a.dev) > 2 })
			} else {
				eventually(t, "not armed", func() bool { _, why := dropState(c); return why == dropOpen })
			}
			say(c, l, 1, 5000, 5000, 5000)
			loudSpeaker(a, true)
			eventually(t, "the bot was never heard", func() bool { loud, _ := phone.heard(); return loud > 0 })
			if _, lines := phone.heard(); lines != 50 {
				t.Fatal("the line was cut at", lines)
			}
			if n, _ := dropState(c); n != 0 {
				t.Fatal("dropped", n)
			}
		})
	}
}

func TestSoundHeldBackArrivesWholeAndInOrderAfterTheLine(t *testing.T) {
	c := &Call{s: &Service{}, speaker: newRing()}
	c.line.frames, c.line.next = lineFrames(9)(), 5
	c.gate.phase, c.gate.proven = greetFinished, 1
	var want, got []int
	for seq := 1; seq <= 30; seq++ {
		want = append(want, seq)
		c.botSound(botFrame(seq, 9000))
	}
	if _, ok := c.speaker.pop(); ok || c.line.over || !c.timing.botHeard {
		t.Fatal("it was not held back")
	}
	c.line.over = true
	for seq := 31; ; seq++ {
		if seq <= 40 {
			want = append(want, seq)
			c.botSound(botFrame(seq, 9000))
		} else {
			c.botSound(make([]byte, FrameBytes))
		}
		if !c.playHeldLocked(false) {
			break
		}
		f, _ := c.speaker.pop()
		if n := sample(f, 2); n != 0 {
			got = append(got, n)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
	c.botSound(botFrame(99, 9000))
	for f, ok := c.speaker.pop(); ok; f, ok = c.speaker.pop() {
		if sample(f, 2) == 99 {
			return
		}
	}
	t.Fatal("sound after the held part does not go straight to the phone")
}

func TestAReconnectNeverInheritsTheHintOrItsDrop(t *testing.T) {
	for name, during := range map[string]bool{"during the hint": true, "during the drop": false} {
		t.Run(name, func(t *testing.T) {
			hint := 4
			if during {
				hint = 30
			}
			s, a, _ := hinting(100, hint)
			c, _, phone := hearing(t, s)
			if during {
				eventually(t, "no hint", func() bool { return hints(a.dev) > 2 })
			} else {
				eventually(t, "not armed", func() bool { _, why := dropState(c); return why == dropOpen })
			}
			c.setRedialling(true, NoticeRedial)
			before := hints(a.dev)
			c.setRedialling(false, NoticeRedialed)
			loudSpeaker(a, true)
			start := time.Now()
			eventually(t, "the first words were lost", func() bool { loud, _ := phone.heard(); return loud > 0 })
			if waited := time.Since(start); waited > 500*time.Millisecond {
				t.Fatal("the first words came after", waited)
			}
			if n, _ := dropState(c); n != 0 || hints(a.dev) > before+1 {
				t.Fatal("dropped", n, "hint frames", before, hints(a.dev))
			}
		})
	}
}
