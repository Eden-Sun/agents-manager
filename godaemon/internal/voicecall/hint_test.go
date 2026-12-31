package voicecall

import (
	"context"
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	hintAt    = 5
	hintLevel = 1000
	hintMixed = 750
	hintLow   = 250
)

func sample(f []byte, i int) int { return int(int16(binary.LittleEndian.Uint16(f[2*i:]))) }

func put(f []byte, i, v int) { binary.LittleEndian.PutUint16(f[2*i:], uint16(int16(v))) }

func hintFrames(n int) func() [][]byte {
	return func() [][]byte {
		out := make([][]byte, n)
		for i := range out {
			out[i] = make([]byte, FrameBytes)
			put(out[i], hintAt, hintLevel)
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

func botFrame(seq, level int) []byte {
	f := make([]byte, FrameBytes)
	put(f, 2, seq)
	put(f, 3, level)
	return f
}

func writtenTo(d *fakeDevice) [][]byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.written)
}

func hints(d *fakeDevice) (n int) {
	for _, f := range writtenTo(d) {
		if v := sample(f, hintAt); v == hintMixed || v == hintLow {
			n++
		}
	}
	return n
}

func arrived(d *fakeDevice) (seqs, levels []int) {
	for _, f := range writtenTo(d) {
		if seq := sample(f, 0); seq != 0 {
			seqs, levels = append(seqs, seq), append(levels, sample(f, 1))
		}
	}
	return seqs, levels
}

type hintTalk struct {
	lineTalk
	cued chan func() time.Time
}

func (h *hintTalk) Cued(_ string, _, _ time.Time, userAt func() time.Time) { h.cued <- userAt }

func hinting(line, hint int) (*Service, *fakeAudio, *hintTalk) {
	s, a, _ := opening(newBots(), line)
	talk := &hintTalk{cued: make(chan func() time.Time, 4)}
	s.Talk, s.Hint = talk, hintFrames(hint)
	return s, a, talk
}

func say(c *Call, l *Link, from int, levels ...int) {
	for i, level := range levels {
		c.Mic(l, userFrame(from+i, level), time.Now())
		time.Sleep(frameTime)
	}
}

func dropState(c *Call) (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.drop.dropped, c.drop.why
}

func loudSpeaker(a *fakeAudio, on bool) {
	a.dev.mu.Lock()
	defer a.dev.mu.Unlock()
	a.dev.voice = on
}

type loudPhone struct {
	mu    sync.Mutex
	loud  int
	lines int
}

func (p *loudPhone) listen(c *Call) {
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
				p.lines++
			} else if framePeak(f) >= botSoundPeak {
				p.loud++
			}
			p.mu.Unlock()
		}
	}
}

func (p *loudPhone) heard() (loud, lines int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.loud, p.lines
}

func hearing(t *testing.T, s *Service) (*Call, *Link, *loudPhone) {
	t.Helper()
	fed, lines := make(chan struct{}), s.Greeting
	s.Greeting = func() [][]byte { <-fed; return lines() }
	c, l := dial(t, s)
	for range roomLeast {
		c.Mic(l, userFrame(0, 20), time.Now())
	}
	close(fed)
	phone := &loudPhone{}
	go phone.listen(c)
	eventually(t, "the line did not start", func() bool { _, lines := phone.heard(); return lines > 0 })
	return c, l, phone
}

func TestTheHintIsFedOnceAndItsReplyDoesNotReachThePhoneOrStopTheLine(t *testing.T) {
	out := logged(t)
	s, a, talk := hinting(40, 5)
	s.NewID = func() string { return t.Name() }
	c, l, phone := hearing(t, s)
	eventually(t, "not armed", func() bool { _, why := dropState(c); return why == dropOpen })
	loudSpeaker(a, true)
	time.Sleep(200 * time.Millisecond)
	loudSpeaker(a, false)
	eventually(t, "never ended", func() bool { _, why := dropState(c); return why == dropSilence })
	if loud, lines := phone.heard(); loud != 0 || lines != 40 {
		t.Fatal("heard", loud, "line frames", lines)
	}
	if hints(a.dev) != 5 || greeting(c) != GreetSent || len(talk.got()) != 1 {
		t.Fatal(hints(a.dev), greeting(c), talk.got())
	}
	if userAt := <-talk.cued; !userAt().IsZero() || len(talk.cued) != 0 {
		t.Fatal("somebody spoke, or reported twice")
	}
	loudSpeaker(a, true)
	eventually(t, "the next answer was dropped too", func() bool { loud, _ := phone.heard(); return loud > 3 })
	eventually(t, "no connect line", func() bool { return out.line(t.Name()) != "" })
	got := out.line(t.Name())
	for _, want := range []string{" hint_frames=5 ", " hint_proven=5 ", " reply_dropped_ms=", " reply_drop_end=silence"} {
		if !strings.Contains(got, want) {
			t.Fatal(want, got)
		}
	}
	if strings.Contains(got, "reply_dropped_ms=0 ") || strings.Contains(got, "中文") {
		t.Fatal(got)
	}
	c.Hold(l)
	if _, no := c.reattach(time.Now(), true); no != nil {
		t.Fatal(no)
	}
	time.Sleep(100 * time.Millisecond)
	if hints(a.dev) != 5 {
		t.Fatal("fed again")
	}
}

func TestTheUsersFramesArriveWholeWheneverTheySpeak(t *testing.T) {
	levels := []int{300, 700, 1300, 4000, 9000, 9000, 700, 300}
	want := []int{1, 2, 3, 4, 5, 6, 7, 8}
	for name, c := range map[string]struct {
		hint   int
		during func(*Call, *fakeAudio) bool
	}{
		"during the hint":  {hint: 40, during: func(_ *Call, a *fakeAudio) bool { return hints(a.dev) > 2 }},
		"during the line":  {hint: 3, during: func(c *Call, _ *fakeAudio) bool { _, why := dropState(c); return why == dropOpen }},
		"during the reply": {hint: 3, during: func(c *Call, _ *fakeAudio) bool { n, _ := dropState(c); return n > 3 }},
	} {
		t.Run(name, func(t *testing.T) {
			s, a, _ := hinting(60, c.hint)
			call, l, phone := hearing(t, s)
			if name == "during the reply" {
				eventually(t, "not armed", func() bool { _, why := dropState(call); return why == dropOpen })
				loudSpeaker(a, true)
			}
			eventually(t, "never got there", func() bool { return c.during(call, a) })
			say(call, l, 1, levels...)
			eventually(t, "not all arrived", func() bool { seqs, _ := arrived(a.dev); return len(seqs) == len(levels) })
			if seqs, got := arrived(a.dev); !slices.Equal(seqs, want) || !slices.Equal(got, levels) {
				t.Fatal(seqs, got)
			}
			loudSpeaker(a, true)
			eventually(t, "the answer to the user was dropped", func() bool { loud, _ := phone.heard(); return loud > 3 })
			wantWhy := dropUser
			if name == "during the hint" {
				wantWhy = ""
				if hints(a.dev) >= 40 {
					t.Fatal("the hint did not yield")
				}
			}
			if _, why := dropState(call); why != wantWhy {
				t.Fatal(why)
			}
		})
	}
}

func TestAHintNobodyHeardOrCutShortDropsNothing(t *testing.T) {
	for name, stop := range map[string]func(c *Call, l *Link, a *fakeAudio){
		"mute":          func(c *Call, l *Link, _ *fakeAudio) { c.Mute(context.Background(), l, true) },
		"the bot first": func(_ *Call, _ *Link, a *fakeAudio) { loudSpeaker(a, true) },
		"not read": func(_ *Call, _ *Link, a *fakeAudio) {
			a.dev.mu.Lock()
			defer a.dev.mu.Unlock()
			a.dev.deafMic = true
		},
		"a quiet word": func(c *Call, l *Link, _ *fakeAudio) { say(c, l, 1, userMaybePeak) },
	} {
		t.Run(name, func(t *testing.T) {
			s, a, talk := hinting(60, 20)
			c, l, phone := hearing(t, s)
			eventually(t, "no hint", func() bool { return hints(a.dev) > 0 })
			stop(c, l, a)
			time.Sleep(500 * time.Millisecond)
			loudSpeaker(a, true)
			eventually(t, "the bot was not heard", func() bool { loud, _ := phone.heard(); return loud > 3 })
			if n, why := dropState(c); n != 0 || why != "" || len(talk.cued) != 0 {
				t.Fatal(n, why, len(talk.cued))
			}
			if _, lines := phone.heard(); name == "the bot first" && lines >= 60 {
				t.Fatal("the line went on over the bot")
			}
		})
	}
}

func TestNoHintWhileTheUserIsSpeakingOrWithoutItsSound(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		frames int
		ago    time.Duration
		plays  bool
	}{"speaking": {5, 100 * time.Millisecond, false}, "spoke before": {5, time.Second, true}, "no sound": {0, time.Hour, false}} {
		var g greetGate
		g.load(hintFrames(c.frames)())
		g.heard(userFrame(1, userMaybePeak), now.Add(-c.ago))
		g.start(now)
		if _, cued := g.mix(userFrame(2, 0), now); cued != c.plays {
			t.Error(name, cued)
		}
	}
	s, a, _ := hinting(6, 0)
	c, _, phone := hearing(t, s)
	eventually(t, "no line", func() bool { _, lines := phone.heard(); return lines == 6 })
	loudSpeaker(a, true)
	eventually(t, "the bot was not heard", func() bool { loud, _ := phone.heard(); return loud > 3 })
	if hints(a.dev) != 0 || greeting(c) != GreetSent {
		t.Fatal(hints(a.dev), greeting(c))
	}
}

func TestAnAnswerToWordsJustBeforeTheHintIsNotDropped(t *testing.T) {
	for before, want := range map[time.Duration]string{time.Second: "", 3 * time.Second: dropOpen} {
		c := &Call{s: &Service{}}
		start := time.Now()
		c.gate.load(hintFrames(1)())
		for range roomLeast {
			c.gate.heard(userFrame(0, 20), start.Add(-before))
		}
		c.gate.heard(userFrame(1, userMaybePeak), start.Add(-before))
		c.gate.start(start)
		c.gate.mix(userFrame(2, 0), start)
		c.cueWritten(true)
		if c.drop.why != want {
			t.Fatal(before, c.drop.why)
		}
	}
}

func TestDroppingEndsAtTheFirstReasonAndNeverStartsAgain(t *testing.T) {
	start := time.Now()
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	for name, c := range map[string]struct {
		from, to int
		user     int
		why      string
		ends     int
		ms       int64
	}{
		"a short reply":           {from: 1000, to: 2000, why: dropSilence, ends: 2580, ms: 1000},
		"a reply longer than 4 s": {from: 1000, to: 9000, why: dropLimit, ends: 7000, ms: 6000},
		"no reply":                {from: 9000, to: 9000, why: dropLimit, ends: 4000},
		"the user speaks":         {from: 1000, to: 9000, user: 2000, why: dropUser, ends: 2000, ms: 1000},
		"it goes on past 4 s":     {from: 1000, to: 3600, why: dropSilence, ends: 4180, ms: 2600},
		"started just inside 4 s": {from: 3980, to: 5000, why: dropSilence, ends: 5580, ms: 1020},
		"started at 4 s":          {from: 4000, to: 5000, why: dropLimit, ends: 4000},
	} {
		var d replyDrop
		d.arm(start, true)
		ends := -1
		for ms := 0; ms < 12000; ms += 20 {
			if c.user != 0 && ms == c.user {
				d.end(dropUser, at(ms))
			}
			took := d.take(ms >= c.from && ms < c.to, at(ms))
			if !took && ends < 0 {
				ends = ms
			}
			if took && ends >= 0 {
				t.Fatal(name, "dropped again at", ms)
			}
			if ends >= 0 {
				d.arm(at(ms), true)
			}
		}
		if got, why := d.report(at(12000)); why != c.why || got != c.ms || ends != c.ends {
			t.Errorf("%s: %s after %d ms, %d ms dropped", name, why, ends, got)
		}
	}
	var late replyDrop
	late.arm(start, true)
	late.take(true, at(100))
	if late.take(true, at(700)) {
		t.Error("a sound after a gap in the frames was dropped")
	}
	late = replyDrop{}
	late.arm(start, true)
	late.end(dropUser, at(4100))
	if _, why := late.report(at(4100)); why != dropLimit {
		t.Error("speech after the limit", why)
	}
	if ms, why := (&replyDrop{}).report(start); ms != 0 || why != dropNone {
		t.Error(ms, why)
	}
}

func TestDroppedFramesBecomeSilenceOnceTheLineIsOver(t *testing.T) {
	c := &Call{s: &Service{}, speaker: newRing()}
	c.drop.arm(time.Now(), true)
	c.botSound(botFrame(1, 9000))
	f, ok := c.speaker.pop()
	if !ok || framePeak(f) != 0 || c.timing.botHeard {
		t.Fatal(ok, c.timing.botHeard)
	}
	c.userVoiceLocked(userFrame(1, userMaybePeak), time.Now())
	c.botSound(botFrame(2, 9000))
	if f, ok = c.speaker.pop(); !ok || sample(f, 2) != 2 || !c.timing.botHeard {
		t.Fatal("the bot was not heard after the user spoke")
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
}
