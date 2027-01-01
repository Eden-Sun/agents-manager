package voicecall

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type ruleTalk struct {
	lineTalk
	mu             sync.Mutex
	ruled, unheard int
}

func (t *ruleTalk) Ruled(string, time.Time, time.Time) { t.mu.Lock(); t.ruled++; t.mu.Unlock() }

func (t *ruleTalk) Unheard(string, time.Time, time.Time) { t.mu.Lock(); t.unheard++; t.mu.Unlock() }

func (t *ruleTalk) counts() (int, int) { t.mu.Lock(); defer t.mu.Unlock(); return t.ruled, t.unheard }

func ruleSound(n int) (out [][]byte) {
	for i := range n {
		out = append(out, lineFrame(30000+i))
	}
	return out
}

func talk(from, n int) (out [][]byte) {
	for i := range n {
		out = append(out, lineFrame(1000+from+i))
	}
	return out
}

func flat(level int) []byte {
	f := make([]byte, FrameBytes)
	binary.LittleEndian.PutUint16(f[2:], uint16(level))
	return f
}

func ruled(t *testing.T, line, n int) (*fakeBots, *Service, *fakeAudio, *ruleTalk) {
	t.Helper()
	b := newBots()
	s, a, _ := opening(b, line)
	k := &ruleTalk{}
	s.Talk, s.Language = k, func() [][]byte { return ruleSound(n) }
	s.NewID = func() string { return t.Name() }
	return b, s, a, k
}

func botSays(a *fakeAudio, on bool) {
	a.dev.mu.Lock()
	a.dev.voice = on
	a.dev.mu.Unlock()
}

func micHeard(a *fakeAudio) (out [][]byte) {
	a.dev.mu.Lock()
	defer a.dev.mu.Unlock()
	for _, f := range a.dev.written {
		if framePeak(f) >= botSoundPeak {
			out = append(out, f)
		}
	}
	return out
}

func muting(c *Call) bool { c.mu.Lock(); defer c.mu.Unlock(); return c.rule.muting }

func marked(c *Call, s step) func() bool { return func() bool { return c.trace.marked(s) } }

type loudPhone struct {
	mu   sync.Mutex
	line int
	bot  int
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
				p.line++
			} else if framePeak(f) >= botSoundPeak {
				p.bot++
			}
			p.mu.Unlock()
		}
	}
}

func (p *loudPhone) got() (int, int) { p.mu.Lock(); defer p.mu.Unlock(); return p.line, p.bot }

func TestTheRuleGoesToTheBotAndItsReplyStaysOffThePhone(t *testing.T) {
	out := logged(t)
	b, s, a, k := ruled(t, 60, 8)
	c, l := dial(t, s)
	p := &loudPhone{}
	go p.listen(c)
	eventually(t, "not played", func() bool { return c.trace.marked(stepRuleEnd) && len(micHeard(a)) >= 8 })
	if got := micHeard(a); !slices.EqualFunc(got, ruleSound(8), bytes.Equal) {
		t.Fatal("the bot heard", len(got))
	}
	b.set(func(b *fakeBots) { b.line = "✔ Call · speaking" })
	botSays(a, true)
	eventually(t, "the reply was not seen", marked(c, stepRuleAck))
	time.Sleep(100 * time.Millisecond)
	c.mu.Lock()
	state := c.view.State
	c.mu.Unlock()
	if state != StateListening {
		t.Fatal("the page is told", state)
	}
	botSays(a, false)
	b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
	eventually(t, "never over", func() bool { return !muting(c) })
	if line, bot := p.got(); line != 60 || bot != 0 || greeting(c) != GreetSent {
		t.Fatal("line", line, "bot", bot, greeting(c))
	}
	if c.trace.marked(stepBotSound) || c.trace.marked(stepSpeaking) {
		t.Fatal("the reply was timed as the bot's first sound")
	}
	botSays(a, true)
	eventually(t, "the bot is silent for good", func() bool { _, bot := p.got(); return bot > 5 })
	eventually(t, "no connect line", func() bool { return out.line(t.Name()) != "" })
	got := out.line(t.Name())
	for _, want := range []string{"rule_start_ms=", "rule_end_ms=", "rule_reply_ms=", "first_bot_sound_ms="} {
		if !strings.Contains(got, want) {
			t.Fatal(want, got)
		}
	}
	if strings.Contains(out.text(), "台灣") {
		t.Fatal("words in the log")
	}
	c.EndFrom(l, EndHangup)
	<-c.done
	if r, u := k.counts(); r != 1 || u != 1 || len(k.got()) != 1 {
		t.Fatal(r, u, k.got())
	}
}

func TestAUserWhoTalksOverTheRuleIsHeardWholeAfterIt(t *testing.T) {
	_, s, a, k := ruled(t, 6, 30)
	c, l := dial(t, s)
	p := &loudPhone{}
	go p.listen(c)
	eventually(t, "not started", marked(c, stepRuleStart))
	want := talk(0, 50)
	for _, f := range want {
		c.Mic(l, f, time.Now())
		time.Sleep(frameTime)
	}
	eventually(t, "not all arrived", func() bool { return len(micHeard(a)) >= 80 })
	if got := micHeard(a); !slices.EqualFunc(got, append(ruleSound(30), want...), bytes.Equal) {
		t.Fatal("changed, dropped or reordered", len(got))
	}
	botSays(a, true)
	eventually(t, "the answer is muted", func() bool { _, bot := p.got(); return bot > 3 })
	if _, u := k.counts(); u != 0 || c.trace.marked(stepRuleAck) {
		t.Fatal("the answer was taken for the reply to the rule")
	}
}

func TestTheAnswerToAUserWhoTalksAfterTheRuleIsHeardFromItsStart(t *testing.T) {
	_, s, a, _ := ruled(t, 6, 5)
	c, l := dial(t, s)
	p := &loudPhone{}
	go p.listen(c)
	eventually(t, "not played", marked(c, stepRuleEnd))
	for _, f := range talk(0, 10) {
		c.Mic(l, f, time.Now())
		time.Sleep(frameTime)
	}
	eventually(t, "not heard", func() bool { return len(micHeard(a)) == 15 })
	botSays(a, true)
	eventually(t, "muted", func() bool { _, bot := p.got(); return bot > 3 })
	if c.trace.marked(stepRuleAck) {
		t.Fatal("taken for the reply to the rule")
	}
}

func bareCall(n int) (*Call, *fakeDevice) {
	c := &Call{s: &Service{Talk: &ruleTalk{}}, mic: newRing(), speaker: newRing(), endc: make(chan ending, 1)}
	c.s.Language = func() [][]byte { return ruleSound(n) }
	c.prepareLanguage()
	c.mu.Lock()
	c.startRuleLocked()
	c.mu.Unlock()
	return c, nil
}

func (c *Call) ticks(n int, mic func(i int) []byte) (out [][]byte) {
	for i := range n {
		if f := mic(i); f != nil {
			c.mic.push(f)
		}
		f, ok := c.ruleFrame()
		if !ok {
			if f, ok = c.mic.pop(); ok {
				c.hearUser(f)
			}
		}
		out = append(out, f)
	}
	return out
}

func TestTheDelayAfterTheRuleIsMadeUpInTheUsersPauses(t *testing.T) {
	c, _ := bareCall(50)
	said := talk(0, 60)
	got := c.ticks(400, func(i int) []byte {
		switch {
		case i >= 30 && i < 90:
			return said[i-30]
		case i >= 300 && i < 310:
			return lineFrame(5000 + i)
		}
		return flat(40)
	})
	var user [][]byte
	for _, f := range got[ruleLead+50:] {
		if framePeak(f) > 1000 {
			user = append(user, f)
		}
	}
	if len(user) != 70 || !slices.EqualFunc(user[:60], said, bytes.Equal) {
		t.Fatal("frames of the user", len(user))
	}
	if !bytes.Equal(got[300], lineFrame(5300)) {
		t.Fatal("the microphone is still late")
	}
}

func TestANoisyRoomIsNeitherSpeechNorADelay(t *testing.T) {
	for _, level := range []int{0, 150, 450} {
		c, _ := bareCall(50)
		got := c.ticks(200, func(i int) []byte {
			f := flat(level)
			binary.LittleEndian.PutUint16(f[4:], uint16(i%100))
			return f
		})
		if c.rule.spoke || len(c.rule.held) != 0 {
			t.Error(level, "taken for speech", len(c.rule.held))
		}
		if n := binary.LittleEndian.Uint16(got[190][4:]); n != 90 {
			t.Error(level, "late", n)
		}
	}
}

func TestTheDelayEndsInARoomThatIsNeverQuiet(t *testing.T) {
	for _, middle := range []int{300, 600, 1200} {
		c, _ := bareCall(90)
		rng := rand.New(rand.NewPCG(1, uint64(middle)))
		got := c.ticks(700, func(i int) []byte {
			level := int(float64(middle) * math.Pow(2, 2*rng.Float64()-1))
			if i >= 30 && i < 35 {
				level = 6000
			}
			f := flat(level)
			binary.LittleEndian.PutUint16(f[6:], 0)
			binary.LittleEndian.PutUint32(f[100:], uint32(i)<<16)
			return f
		})
		if !c.rule.spoke {
			t.Fatal(middle, "does not test the delay")
		}
		last, most := -1, 0
		for i, f := range got[ruleLead+90:] {
			n := int(binary.LittleEndian.Uint16(f[102:]))
			if n <= last {
				t.Fatal(middle, "out of order at", i)
			}
			if last >= 0 {
				most = max(most, n-last)
			}
			last = n
		}
		if most > 3 {
			t.Error(middle, "frames lost in a row", most-1)
		}
		if len(c.rule.held) != 0 || last != 699 {
			t.Error(middle, "late at the end", 699-last)
		}
	}
}

func TestSpeechInARoomThatIsNeverQuietArrivesWhole(t *testing.T) {
	c, _ := bareCall(90)
	rng := rand.New(rand.NewPCG(1, 2))
	said := talk(3000, 150)
	got := c.ticks(800, func(i int) []byte {
		if i >= 30 && i < 35 {
			return flat(6000)
		}
		if i >= 300 && i < 450 {
			return said[i-300]
		}
		return flat(300 + rng.IntN(900))
	})
	var user [][]byte
	for _, f := range got[ruleLead+90+10:] {
		if p := framePeak(f); p >= 4000 && p < 6000 {
			user = append(user, f)
		}
	}
	if !slices.EqualFunc(user, said, bytes.Equal) {
		t.Fatal("frames of the user", len(user))
	}
	if len(c.rule.held) != 0 {
		t.Fatal("still late", len(c.rule.held))
	}
}

func TestTheQuietestOfFourFramesIsLeftOut(t *testing.T) {
	r := languageRule{held: [][]byte{flat(900), flat(700), flat(400), flat(800), flat(100)}}
	r.dropQuietest()
	if len(r.held) != 4 || framePeak(r.held[2]) != 800 || framePeak(r.held[3]) != 100 {
		t.Fatal("another frame was left out")
	}
}

func TestTheDelayEndsEvenIfEverythingIsLoud(t *testing.T) {
	c, _ := bareCall(90)
	c.ticks(1000, func(i int) []byte { return lineFrame(5000 + i) })
	if len(c.rule.held) != 0 {
		t.Fatal("still late", len(c.rule.held))
	}
}

func (c *Call) shows(lines ...string) (out []string) {
	c.caption(screenOf(lines...), time.Now())
	for len(c.link.Events) > 0 {
		said := (<-c.link.Events).(Caption)
		out = append(out, said.Who+":"+said.Text)
	}
	return out
}

func captioned(t *testing.T) *Call {
	c, _ := bareCall(3)
	c.link = &Link{Events: make(chan any, 32), Closed: make(chan struct{})}
	c.talk.skip("● Hi\n", time.Now())
	c.ticks(ruleLead+3, func(int) []byte { return nil })
	return c
}

func TestTheRuleAndItsUnheardReplyAreNoLiveCaptions(t *testing.T) {
	const part, rule, ack, ask, answer = "User (voice): 请用", "User (voice): 请用台湾的中文回答。", "Claude (voice): 好的。", "User (voice): 看信", "Claude (voice): 有兩封。"
	c := captioned(t)
	got := append(c.shows(part), c.shows(rule)...)
	c.bot(lineFrame(1))
	got = append(got, c.shows(rule, ack)...)
	for range ackPause {
		c.bot(flat(0))
	}
	got = append(got, c.shows(rule, ack)...)
	c.rule.from, c.rule.dropped = c.rule.from.Add(-time.Minute), c.rule.dropped.Add(-time.Minute)
	got = append(got, c.shows(rule, ack)...)
	if len(got) != 0 || muting(c) {
		t.Fatal("shown", got)
	}
	if got = c.shows(rule, ack, ask, answer); !slices.Equal(got, []string{"user:看信", "claude:有兩封。"}) {
		t.Fatal(got)
	}
}

func TestTheWordsOfAUserInTheLineOfTheRuleAreCaptioned(t *testing.T) {
	c := captioned(t)
	got := c.shows("User (voice): 請用台灣的中文回答。幫我")
	c.rule.spoke, c.rule.from = true, c.rule.from.Add(-time.Minute)
	got = append(got, c.shows("User (voice): 請用台灣的中文回答。幫我看信", "Claude (voice): 有兩封。")...)
	if !slices.Equal(got, []string{"user:幫我", "user:幫我看信", "claude:有兩封。"}) {
		t.Fatal(got)
	}
}

func TestAnAnswerHeldBackIsCaptionedOnceItIsReleased(t *testing.T) {
	c := captioned(t)
	c.bot(lineFrame(1))
	page := []string{"User (voice): 看信", "Claude (voice): 有兩封。"}
	got := c.shows(page...)
	c.readUser(screenOf())
	c.readUser(screenOf(page...))
	got = append(got, c.shows(page...)...)
	if !slices.Equal(got, []string{"user:看信", "claude:有兩封。"}) {
		t.Fatal(got)
	}
}

func TestAnAnswerRightAfterTheUnheardReplyIsCaptioned(t *testing.T) {
	c := captioned(t)
	c.bot(lineFrame(1))
	for range ackPause {
		c.bot(flat(0))
	}
	if got := c.shows("User (voice): 看信", "Claude (voice): 有兩封。"); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestWithoutTheRuleItsWordsAreCaptioned(t *testing.T) {
	c := captioned(t)
	c.rule = languageRule{}
	if got := c.shows("User (voice): 請用台灣的中文回答。", "Claude (voice): 好的。"); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestAFailedScreenReadDoesNotTurnOldWordsIntoNewOnes(t *testing.T) {
	c, _ := bareCall(3)
	c.timing.listenedAt = time.Now()
	c.readUser("")
	c.readUser(screenOf("User (voice): 上一通的話"))
	if c.rule.spoke {
		t.Fatal("an old line was taken for the user")
	}
}

func TestMutingThePhoneForgetsWhatWasHeldBack(t *testing.T) {
	c, _ := bareCall(50)
	said := talk(0, 200)
	c.ticks(40, func(i int) []byte { return said[i] })
	c.mu.Lock()
	c.clearMicLocked()
	c.mu.Unlock()
	for _, f := range c.ticks(60, func(int) []byte { return nil })[30:] {
		if f != nil {
			t.Fatal("sound from before the mute")
		}
	}
	if c.rule.spoke {
		t.Fatal("the reply to the rule would be heard")
	}
}

func (c *Call) bot(f []byte) (heard [][]byte) {
	c.botSound(slices.Clone(f), c.switched())
	for {
		f, ok := c.Speaker()
		if !ok {
			return heard
		}
		if framePeak(f) >= botSoundPeak {
			heard = append(heard, f)
		}
	}
}

func screenOf(lines ...string) string {
	return strings.Join(lines, "\n\n") + "\n\n────\n❯\n────\n"
}

func TestAnAnswerToAUserTooQuietToNoticeIsHeardWholeOnceTheirWordsAreShown(t *testing.T) {
	c, _ := bareCall(3)
	c.timing.listenedAt = time.Now()
	c.readUser(screenOf("User (voice): 上一通的話"))
	c.ticks(ruleLead+3+20, func(int) []byte { return flat(250) })
	var heard [][]byte
	for i := range 40 {
		heard = append(heard, c.bot(lineFrame(i))...)
	}
	c.readUser(screenOf("User (voice): 上一通的話", "User (voice): 请用台湾的中文回答。"))
	if len(heard) != 0 || !muting(c) {
		t.Fatal("heard", len(heard), "after the rule's own words")
	}
	c.readUser(screenOf("User (voice): 上一通的話", "User (voice): 请用台湾的中文回答。", "User (voice): 今天有信嗎"))
	for i := 40; i < 60; i++ {
		heard = append(heard, c.bot(lineFrame(i))...)
	}
	for range 60 {
		heard = append(heard, c.bot(flat(0))...)
	}
	if len(heard) != 60 {
		t.Fatal("frames of the answer", len(heard))
	}
	for i, f := range heard {
		if !bytes.Equal(f, lineFrame(i)) {
			t.Fatal("out of order at", i)
		}
	}
}

func TestASoundTooLongForAReplyToTheRuleIsHeard(t *testing.T) {
	c, _ := bareCall(3)
	c.ticks(ruleLead+3, func(int) []byte { return nil })
	n := 0
	for i := range ackMost + 50 {
		n += len(c.bot(lineFrame(i)))
	}
	for range ackMost + 10 {
		n += len(c.bot(flat(0)))
	}
	if n != ackMost+50 {
		t.Fatal(n)
	}
}

func TestABotThatSpeaksOnItsOwnLaterIsHeard(t *testing.T) {
	c, _ := bareCall(3)
	c.ticks(ruleLead+3, func(int) []byte { return nil })
	c.rule.until = time.Now().Add(-time.Millisecond)
	if len(c.bot(lineFrame(1))) != 1 {
		t.Fatal("muted")
	}
}

func TestNoRuleWithoutItsSoundOrInAMeeting(t *testing.T) {
	_, s, a, k := ruled(t, 6, 0)
	c, _ := dial(t, s)
	eventually(t, "no line", func() bool { return greeting(c) == GreetSent })
	time.Sleep(50 * time.Millisecond)
	if len(micHeard(a)) != 0 || muting(c) {
		t.Fatal("a rule without sound")
	}
	c.End(EndHangup, "")
	<-c.done
	if r, _ := k.counts(); r != 0 {
		t.Fatal(r)
	}
	s.Language = func() [][]byte { return ruleSound(5) }
	slot, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("no slot")
	}
	defer slot.Release()
	m, _, no := slot.Start(context.Background(), "b1", MeetingCall{Name: "x"})
	if no != nil {
		t.Fatal(no)
	}
	time.Sleep(700 * time.Millisecond)
	m.End(EndHangup, "")
	<-m.done
	if len(micHeard(a)) != 0 {
		t.Fatal("the rule was played into a meeting")
	}
}

func TestTheRuleIsPlayedWithoutAnOpeningLine(t *testing.T) {
	_, s, a, _ := ruled(t, 0, 5)
	c, _ := dial(t, s)
	eventually(t, "not played", func() bool { return c.trace.marked(stepRuleEnd) && len(micHeard(a)) == 5 })
}
