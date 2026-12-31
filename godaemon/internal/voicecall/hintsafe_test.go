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
		"hum and rustle":                     {noise, []string{dropOpen}, 9},
		"uneven noise of 100 to 500":         {unevenNoise, []string{"", dropUnclear}, 0},
		"quiet speech after the hint":        {withSpeech(quietRoom, 220, 260), []string{dropUser}, 0},
		"quiet speech after it, over noise":  {withSpeech(noise, 220, 260), []string{dropUser, ""}, 0},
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

func louder(room, speech int) sounds {
	return func(r *rand.Rand, i int) int { return max(room+r.IntN(1+room/10), speech*quietSpeech(i)/510) }
}

func between(quiet, loud sounds, from, to int) sounds {
	return func(r *rand.Rand, i int) int {
		if i >= from && i < to {
			return loud(r, i)
		}
		return quiet(r, i)
	}
}

func steady(level int) sounds { return func(*rand.Rand, int) int { return level } }

func TestQuietSpeechOverEveryRoomNeverLosesAnAnswer(t *testing.T) {
	limits := map[[2]int]string{}
	for _, room := range []int{0, 50, 100, 150, 200, 300} {
		for _, speech := range []int{300, 400, 500} {
			for when, from := range map[string]int{"before": 90, "during": 155, "after": 220} {
				for shape, loud := range map[string]sounds{"syllables": louder(room, speech), "steady": steady(speech)} {
					for seed := range uint64(10) {
						got := dropAfter(seed, between(louder(room, 0), loud, from, from+36), 150)
						if got != dropOpen {
							continue
						}
						if limits[[2]int{room, speech}] = shape + " " + when; speech >= 400 {
							t.Errorf("room %d, speech %d, %s, %s: the answer is lost", room, speech, shape, when)
						}
						break
					}
				}
			}
			state := "ends or never starts"
			if why, lost := limits[[2]int{room, speech}]; lost {
				state = "LIMIT, " + why
			}
			t.Logf("room %3d speech %d: %s", room, speech, state)
		}
	}
	for pair, why := range limits {
		t.Errorf("a new limit: room %d, speech %d, %s", pair[0], pair[1], why)
	}
}

func TestASoftShortWordEndsTheDrop(t *testing.T) {
	for _, room := range []int{0, 50, 100, 130} {
		for _, long := range []int{6, 8} {
			word := func(_ *rand.Rand, i int) int {
				if long == 8 && (i == 220 || i == 227) {
					return 200
				}
				return 320
			}
			if got := dropAfter(1, between(louder(room, 0), word, 220, 220+long), 150); got != dropUser {
				t.Errorf("room %d, a word of %d ms: %q", room, long*20, got)
			}
		}
	}
}

func TestSteadyNoiseSeldomEndsTheDrop(t *testing.T) {
	broad := func(level int) sounds {
		return func(r *rand.Rand, _ int) int { return max(0, level+int(r.NormFloat64()*float64(level)*0.15)) }
	}
	for name, sound := range map[string]sounds{"quiet": quietRoom, "broadband 100": broad(100), "broadband 130": broad(130), "hum and rustle": noise} {
		ended := 0
		for seed := range uint64(300) {
			if dropAfter(seed, sound, 200) != dropOpen {
				ended++
			}
		}
		t.Logf("%s: ended or prevented in %d of 300", name, ended)
		if ended > 30 {
			t.Error(name, ended)
		}
	}
}

func TestHeldSoundNeverFallsBehindAStalledTicker(t *testing.T) {
	for name, ticks := range map[string]struct{ every, drains, extra int }{
		"on time":            {1, 1, 1},
		"a tick of 60 ms":    {3, 1, 1},
		"a tick of 100 ms":   {5, 1, 1},
		"the phone is slow":  {1, 5, 1},
		"one stop of 500 ms": {1, 1, 25},
	} {
		c := &Call{s: &Service{}, speaker: newRing()}
		c.line.frames, c.line.next = lineFrames(9)(), 5
		c.gate.phase, c.gate.proven = greetFinished, 1
		seq := 0
		for ; seq < 30; seq++ {
			c.botSound(botFrame(seq+1, 9000))
		}
		c.line.over = true
		now, next := time.Now(), 1
		c.playHeldLocked(false, now)
		take := func() {
			for f, ok := c.speaker.pop(); ok; f, ok = c.speaker.pop() {
				if got := sample(f, 2); got != next {
					t.Fatal(name, "frame", got, "instead of", next)
				}
				next++
			}
		}
		for i := 1; i <= 500; i++ {
			now = now.Add(frameTime)
			seq++
			c.botSound(botFrame(seq, 9000))
			stopped := ticks.extra > 1 && i > 100 && i <= 125
			if i%ticks.every == 0 && !stopped {
				c.playHeldLocked(false, now)
				if n := len(c.later.frames); n > 30+ticks.extra {
					t.Fatal(name, "held", n, "at", i)
				}
			}
			if i%ticks.drains == 0 {
				take()
			}
		}
		for len(c.later.frames) > 0 {
			now = now.Add(frameTime)
			c.playHeldLocked(false, now)
			take()
		}
		if take(); next != seq+1 {
			t.Fatal(name, "lost", seq+1-next)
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
	now := time.Now()
	for seq := 31; ; seq++ {
		now = now.Add(frameTime)
		if seq <= 40 {
			want = append(want, seq)
			c.botSound(botFrame(seq, 9000))
		} else {
			c.botSound(make([]byte, FrameBytes))
		}
		if !c.playHeldLocked(false, now) {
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
