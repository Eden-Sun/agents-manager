package meeting

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type shareCall struct {
	*fakeCall
	asked   []bool
	done    chan voicecall.CueEnd
	noSound bool
	busy    bool
}

func (c *shareCall) LoadShare() {}

func (c *shareCall) ShareCue(sharing bool) (<-chan voicecall.CueEnd, bool) {
	if c.noSound {
		return nil, false
	}
	if c.busy {
		return nil, true
	}
	c.asked = append(c.asked, sharing)
	c.done = make(chan voicecall.CueEnd, 1)
	return c.done, true
}

type cueRig struct {
	t    *testing.T
	s    *Service
	f    *fake
	call *shareCall
}

func cueing(t *testing.T) cueRig {
	t.Helper()
	s, f := setup(t)
	call := &shareCall{fakeCall: f.call}
	start(t, s)
	s.awake()
	s.mu.Lock()
	s.current.call = call
	s.current.slides = newSlidePages()
	s.mu.Unlock()
	if _, err := s.press(true, SpeakCalled); err != nil {
		t.Fatal(err)
	}
	g := cueRig{t, s, f, call}
	g.claude(0, 60)
	return g
}

func (g cueRig) claude(mark byte, n int) (heard int) { return countLoud(g.f, mark, n) }

func (g cueRig) people(n int, level byte) {
	for range n {
		time.Sleep(20 * time.Millisecond)
		g.f.in <- Frame{level}
		<-g.f.call.out
		synctest.Wait()
		g.claude(0, 1)
	}
}

func (g cueRig) share(on bool) {
	g.s.mu.Lock()
	p := g.s.current.slides
	g.s.mu.Unlock()
	p.mu.Lock()
	p.confirm(map[bool]string{true: "sharing", false: "idle"}[on])
	p.mu.Unlock()
	g.claude(0, 1)
}

func (g cueRig) asked(want ...bool) {
	g.t.Helper()
	synctest.Wait()
	if !slices.Equal(g.call.asked, want) {
		g.t.Fatal(g.call.asked, "want", want)
	}
}

func (g cueRig) finish(played bool) {
	end := voicecall.CuePlayed
	if !played {
		end = voicecall.CueInterrupted
	}
	g.end(end)
}

func (g cueRig) end(how voicecall.CueEnd) {
	g.call.done <- how
	g.claude(0, 1)
}

func (g cueRig) leave() {
	g.s.Leave()
	synctest.Wait()
}

func TestTheShareStateIsToldOnceAndOnlyTheNewest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := capture(t)
		g := cueing(t)
		g.share(false)
		g.asked()
		g.share(true)
		g.asked(true)
		g.share(false)
		g.share(true)
		g.finish(true)
		g.claude(0, 100)
		g.asked(true)
		g.share(false)
		g.asked(true, false)
		g.finish(true)
		g.claude(0, 100)
		g.asked(true, false)
		g.call.busy = true
		g.share(true)
		g.share(false)
		g.call.busy = false
		g.claude(0, 100)
		g.asked(true, false)
		for _, want := range []string{"state=sharing result=played", "state=stopped result=played", "state=stopped result=skipped"} {
			if !strings.Contains(out.String(), "meeting: share_cue") || !strings.Contains(out.String(), want) {
				t.Error("not logged", want)
			}
		}
		if strings.Contains(out.String(), "投影片") {
			t.Error("text in the log")
		}
		g.leave()
	})
}

func TestACutCueIsPlayedAgainAndARedialTellsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := capture(t)
		g := cueing(t)
		g.share(true)
		g.finish(false)
		g.claude(0, 60)
		g.asked(true, true)
		g.finish(true)
		g.claude(0, 100)
		g.asked(true, true)
		g.f.redials <- true
		synctest.Wait()
		g.claude(0, 100)
		g.asked(true, true)
		g.f.redials <- false
		synctest.Wait()
		g.claude(0, 100)
		g.asked(true, true, true)
		if !strings.Contains(out.String(), "result=cancelled") {
			t.Error("not logged")
		}
		g.leave()
	})
}

func TestTheCueWaitsUntilItDisturbsNobody(t *testing.T) {
	for name, c := range map[string]struct {
		disturb, release func(cueRig)
	}{
		"listening off": {func(g cueRig) { g.s.press(false, SpeakCalled) }, func(g cueRig) { g.s.press(true, SpeakCalled) }},
		"a participant": {func(g cueRig) { g.people(3, 100) }, func(g cueRig) { g.claude(0, 130) }},
		"Claude":        {func(g cueRig) { g.claude(1, 3) }, func(g cueRig) { g.claude(0, 100) }},
		"a call by name": {func(g cueRig) { g.f.captions <- Caption{Who: "user", Text: "弱雞"}; synctest.Wait() },
			func(g cueRig) { g.claude(2, 50); g.claude(0, 60) }},
		"an open follow-up": {func(g cueRig) {
			g.f.captions <- Caption{Who: "user", Text: "弱雞"}
			g.claude(2, 50)
			g.claude(0, 100)
			g.f.captions <- Caption{Who: "user", Text: "那下一個呢"}
			synctest.Wait()
		}, func(g cueRig) { g.claude(3, 50); g.claude(0, 100) }},
		"a repeat cue": {func(g cueRig) { g.s.mu.Lock(); g.s.current.view.RepeatSeq = 1; g.s.mu.Unlock() },
			func(g cueRig) { g.s.mu.Lock(); g.s.current.view.RepeatSeq = 0; g.s.mu.Unlock() }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := cueing(t)
				c.disturb(g)
				g.share(true)
				g.asked()
				c.release(g)
				g.claude(0, 5)
				g.asked(true)
				g.leave()
			})
		})
	}
}

func TestAChangeWaitsForSoundAndIsSkippedOnlyWhenItNeverComes(t *testing.T) {
	for name, comes := range map[string]bool{"late": true, "never": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				out := capture(t)
				g := cueing(t)
				g.s.mu.Lock()
				r := g.s.current
				g.s.mu.Unlock()
				go g.s.watchShare(r)
				g.call.noSound = true
				g.share(true)
				g.claude(0, 200)
				g.asked()
				if strings.Contains(out.String(), "result=skipped") {
					t.Fatal("given up too early")
				}
				if comes {
					g.s.mu.Lock()
					g.call.noSound = false
					g.s.mu.Unlock()
					g.claude(0, 1)
					g.asked(true)
				}
				g.leave()
				if n := strings.Count(out.String(), "result=skipped"); n != map[bool]int{true: 0, false: 1}[comes] {
					t.Fatal(n, out.String())
				}
			})
		})
	}
}

func TestSoundsThatWereNotReadyAtTheDialAreLoadedLater(t *testing.T) {
	ready, loads := false, 0
	c := &engineCall{call: &voicecall.Call{}, load: func(sharing bool) [][]byte {
		loads++
		if !ready {
			return nil
		}
		return [][]byte{make([]byte, voicecall.FrameBytes)}
	}}
	c.LoadShare()
	if _, ok := c.ShareCue(true); ok {
		t.Fatal("no sound yet")
	}
	ready = true
	c.LoadShare()
	c.LoadShare()
	if _, ok := c.ShareCue(true); !ok || loads != 4 {
		t.Fatal(ok, loads)
	}
}

func TestAnAnswerToTheSentenceStaysUnheardWhenTheModeOpens(t *testing.T) {
	open := map[string]func(cueRig){
		"free": func(g cueRig) { g.s.press(true, SpeakFree) },
		"presentation": func(g cueRig) {
			if _, err := g.s.Presentation("start", nil); err != nil {
				g.t.Fatal(err)
			}
		},
	}
	for name, set := range open {
		for state, before := range map[string]int{"holding": 30, "dropping": 120} {
			t.Run(name+" while "+state, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					g := cueing(t)
					g.told(func(cueRig) {}, voicecall.CuePlayed)
					got := g.claude(1, before)
					set(g)
					got += g.claude(1, 30) + g.claude(0, 40) + g.claude(1, 30) + g.claude(0, 150)
					if got != 0 {
						t.Fatal("heard", got)
					}
					if got := g.answer(2); name == "free" && got != 50 {
						t.Fatal("the next one", got)
					}
					g.leave()
				})
			})
		}
	}
}

func TestACallThatAdmitsTheAnswerClearsTheMark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := cueing(t)
		g.told(func(cueRig) {}, voicecall.CuePlayed)
		got := g.claude(1, 30)
		g.say("弱雞")
		g.s.press(true, SpeakFree)
		if got += g.claude(1, 20) + g.claude(0, 100); got != 50 {
			t.Fatal(got)
		}
		g.leave()
	})
}

func modes() map[string]func(cueRig) {
	present := func(phases ...string) func(cueRig) {
		return func(g cueRig) {
			for _, phase := range phases {
				if _, err := g.s.Presentation(phase, nil); err != nil {
					g.t.Fatal(err)
				}
			}
		}
	}
	return map[string]func(cueRig){
		"free":      func(g cueRig) { g.s.press(true, SpeakFree) },
		"questions": present("start", "qa"),
	}
}

func (g cueRig) told(set func(cueRig), end voicecall.CueEnd) {
	set(g)
	g.share(true)
	g.asked(true)
	g.end(end)
}

func (g cueRig) say(text string) {
	g.f.captions <- Caption{Who: "user", Text: text}
	synctest.Wait()
}

func (g cueRig) answer(mark byte) int { return g.claude(mark, 50) + g.claude(0, 150) }

func each(t *testing.T, run func(t *testing.T, g cueRig, set func(cueRig))) {
	for name, set := range modes() {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := cueing(t)
				run(t, g, set)
				g.leave()
			})
		})
	}
}

func TestInCalledModeTheSentenceChangesNoDecision(t *testing.T) {
	for name, end := range map[string]voicecall.CueEnd{"played": voicecall.CuePlayed, "interrupted": voicecall.CueInterrupted} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := cueing(t)
				g.told(func(cueRig) {}, end)
				got := g.claude(1, 40)
				g.say("弱雞，你覺得呢")
				if got += g.claude(1, 10) + g.claude(0, 100); got != 50 {
					t.Fatal("a call whose caption came late", got)
				}
				g.leave()
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		g := cueing(t)
		g.told(func(cueRig) {}, voicecall.CuePlayed)
		if got := g.answer(1); got != 0 {
			t.Fatal("the uncalled reply", got)
		}
		g.say("弱雞")
		if got := g.answer(2); got != 50 {
			t.Fatal("the call after it", got)
		}
		g.leave()
	})
}

func TestTheFirstUtteranceAfterTheSentenceIsDroppedToItsEnd(t *testing.T) {
	between := map[string]func(cueRig){
		"nothing":        func(cueRig) {},
		"a late caption": func(g cueRig) { g.say("我們看下一頁") },
		"a call":         func(g cueRig) { g.say("弱雞") },
		"free mode":      func(g cueRig) { g.s.press(true, SpeakFree) },
		"people":         func(g cueRig) { g.people(10, 100) },
	}
	for name, happens := range between {
		t.Run(name, func(t *testing.T) {
			each(t, func(t *testing.T, g cueRig, set func(cueRig)) {
				g.told(set, voicecall.CuePlayed)
				got := g.claude(1, 100)
				happens(g)
				got += g.claude(1, 30) + g.claude(0, 40) + g.claude(1, 30) + g.claude(0, 150)
				if got != 0 {
					t.Fatal("heard", got)
				}
				if got := g.answer(2); got != 50 {
					t.Fatal("the next utterance", got)
				}
			})
		})
	}
}

func TestAQuestionWhoseCaptionIsLateIsHeardFromItsStart(t *testing.T) {
	each(t, func(t *testing.T, g cueRig, set func(cueRig)) {
		g.told(set, voicecall.CuePlayed)
		got := g.claude(1, 40)
		g.say("那下一個呢")
		if got += g.claude(1, 60) + g.claude(0, 100); got != 100 {
			t.Fatal(got)
		}
	})
}

func TestWhatEndsTheRecordBeforeAnUtterance(t *testing.T) {
	for name, happens := range map[string]func(cueRig){
		"a caption":       func(g cueRig) { g.say("那下一個呢") },
		"people speaking": func(g cueRig) { g.people(10, 100); g.claude(0, 20) },
		"ten seconds":     func(g cueRig) { g.claude(0, 510) },
	} {
		t.Run(name, func(t *testing.T) {
			each(t, func(t *testing.T, g cueRig, set func(cueRig)) {
				g.told(set, voicecall.CuePlayed)
				happens(g)
				if got := g.answer(2); got != 50 {
					t.Fatal(got)
				}
			})
		})
	}
}

func TestACancelledSentenceLeavesNoRecord(t *testing.T) {
	each(t, func(t *testing.T, g cueRig, set func(cueRig)) {
		set(g)
		g.share(true)
		g.call.busy = true
		g.end(voicecall.CueCancelled)
		if got := g.answer(2); got != 50 {
			t.Fatal(got)
		}
	})
}

func TestASentenceCutBySpeechKeepsItsRecord(t *testing.T) {
	each(t, func(t *testing.T, g cueRig, set func(cueRig)) {
		set(g)
		g.share(true)
		g.call.busy = true
		g.end(voicecall.CueInterrupted)
		g.people(10, 100)
		if got := g.answer(1); got != 0 {
			t.Fatal("the reaction to the fragment", got)
		}
	})
}

func TestARepeatPassesAfterASentence(t *testing.T) {
	each(t, func(t *testing.T, g cueRig, set func(cueRig)) {
		g.told(set, voicecall.CuePlayed)
		g.s.mu.Lock()
		g.s.current.voice.passUntil = time.Now().Add(passWindow)
		g.s.mu.Unlock()
		if got := g.answer(2); got != 50 {
			t.Fatal(got)
		}
	})
}

func TestASecondSentenceMakesANewRecord(t *testing.T) {
	each(t, func(t *testing.T, g cueRig, set func(cueRig)) {
		g.told(set, voicecall.CuePlayed)
		if got := g.answer(1); got != 0 {
			t.Fatal(got)
		}
		g.claude(0, 100)
		g.share(false)
		g.asked(true, false)
		g.finish(true)
		if got := g.answer(1); got != 0 {
			t.Fatal("the second reply", got)
		}
	})
}

func TestTheSentenceWaitsForLatePeopleCaptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := cueing(t)
		g.people(10, 100)
		g.share(true)
		g.claude(0, 100)
		g.asked()
		g.claude(0, 30)
		g.asked(true)
		g.leave()
	})
}

func TestTheCueFollowsTheConfirmedPhaseOfThePage(t *testing.T) {
	p := newSlidePages()
	for _, step := range []struct {
		phase string
		want  bool
	}{{"starting", false}, {"sharing", true}, {"unknown", true}, {"starting", true}, {"lost", false}, {"sharing", true}, {"idle", false}} {
		p.confirm(step.phase)
		if p.confirmed != step.want {
			t.Error(step.phase, p.confirmed)
		}
	}
}

func TestTheShareStateIsReadFromThePageWithoutAnybodyAsking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := capture(t)
		g := cueing(t)
		g.s.mu.Lock()
		r := g.s.current
		g.s.mu.Unlock()
		go g.s.watchShare(r)
		reads := func(frames int) (n int) {
			synctest.Wait()
			from := len(g.f.slideCmds)
			g.claude(0, frames)
			return len(g.f.slideCmds) - from
		}
		attempt := func(phase string) {
			g.f.slidePhase = phase
			r.slides.mu.Lock()
			r.slides.currentAttempt++
			r.slides.mu.Unlock()
		}
		if n := reads(100); n != 0 {
			t.Fatal("read before any share", n)
		}
		attempt("sharing")
		before := out.Len()
		if n := reads(100); n != 2 {
			t.Fatal("once a second", n)
		}
		g.asked(true)
		if out.Len() != before {
			t.Fatal("the read logged", out.String()[before:])
		}
		g.finish(true)
		g.s.slideMu.Lock()
		if n := reads(150); n != 0 {
			t.Fatal("read while a slide command runs", n)
		}
		g.s.slideMu.Unlock()
		g.f.slidePhase = "idle"
		reads(150)
		g.asked(true, false)
		g.finish(true)
		if n := reads(150); n != 0 {
			t.Fatal("read after the share was over and told", n)
		}
		attempt("idle")
		reads(100)
		if n := reads(100); n != 0 {
			t.Fatal("a share that failed is still read", n)
		}
		attempt("sharing")
		reads(100)
		g.asked(true, false, true)
		g.leave()
	})
}

func TestTheSentenceWaitsForTheReportToEnd(t *testing.T) {
	for _, next := range []string{"qa", "end"} {
		t.Run(next, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := cueing(t)
				if _, err := g.s.Presentation("start", nil); err != nil {
					t.Fatal(err)
				}
				g.share(true)
				g.claude(0, 500)
				g.asked()
				if _, err := g.s.Presentation(next, nil); err != nil {
					t.Fatal(err)
				}
				g.claude(0, 5)
				g.asked(true)
				g.leave()
			})
		})
	}
}

func TestANoisyLineLogsACancelledSentenceOnceInThirtySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := capture(t)
		g := cueing(t)
		count := func() int { return strings.Count(out.String(), "result=cancelled") }
		g.share(true)
		for range 5 {
			g.finish(false)
			g.claude(0, 60)
		}
		if count() != 1 {
			t.Fatal(count())
		}
		g.claude(0, 1500)
		g.finish(false)
		if count() != 2 {
			t.Fatal(count())
		}
		g.leave()
	})
}

func TestAQuietOrderDoesNotStopTheShareState(t *testing.T) {
	for name, mode := range map[string]string{"called": SpeakCalled, "free": SpeakFree} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := cueing(t)
				g.s.press(true, mode)
				g.f.captions <- Caption{Who: "user", Text: "弱雞，安靜"}
				synctest.Wait()
				g.share(true)
				g.claude(0, 5)
				g.asked(true)
				g.f.captions <- Caption{Who: "user", Text: "我們繼續看下一個"}
				synctest.Wait()
				g.finish(true)
				if got := g.claude(1, 50) + g.claude(0, 100); got != 0 {
					t.Fatal("the reply was played", got)
				}
				g.s.mu.Lock()
				silenced := g.s.current.voice.silenced
				g.s.mu.Unlock()
				if !silenced {
					t.Fatal("the cue lifted the quiet order")
				}
				g.leave()
			})
		})
	}
}

func TestAReadOfAnEarlierAttemptIsNotUsed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := cueing(t)
		g.s.mu.Lock()
		r := g.s.current
		g.s.mu.Unlock()
		p := r.slides
		p.currentAttempt = 1
		g.f.slidePhase = "idle"
		g.f.slideOnState = func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.currentAttempt, p.confirmed = 2, true
		}
		g.s.readShare(r)
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.confirmed || p.overAttempt != 0 {
			t.Error(p.confirmed, p.overAttempt)
		}
		p.confirmed = false
		g.s.cfg.Joiner = g.f
		go g.leave()
	})
}

func TestAReplyToTheSentenceDoesNotContinueTheLastAnswer(t *testing.T) {
	for name, after := range map[string]int{"1.2 s": 60, "3 s": 150, "8 s": 400} {
		for late, want := range map[bool]int{false: 0, true: 50} {
			t.Run(fmt.Sprint(name, " late call ", late), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					g := cueing(t)
					g.say("弱雞")
					if got := g.claude(2, 50) + g.claude(0, 51); got != 50 {
						t.Fatal("the answer before", got)
					}
					g.share(true)
					g.asked(true)
					g.finish(true)
					g.claude(0, after-53)
					got := g.claude(1, 30)
					if late {
						g.say("弱雞")
					}
					if got += g.claude(1, 20) + g.claude(0, 150); got != want {
						t.Fatal("heard", got, "want", want)
					}
					g.leave()
				})
			})
		}
	}
}

type againAndShare struct {
	*againCall
	share *shareCall
}

func (c againAndShare) LoadShare() {}

func (c againAndShare) ShareCue(sharing bool) (<-chan voicecall.CueEnd, bool) {
	return c.share.ShareCue(sharing)
}

func TestNoSentenceWhileARepeatedAnswerIsToCome(t *testing.T) {
	for name, set := range modes() {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f, again, seq := repeatable(t)
				call := &shareCall{fakeCall: f.call}
				s.mu.Lock()
				s.current.call = againAndShare{again, call}
				s.current.slides = newSlidePages()
				s.mu.Unlock()
				g := cueRig{t, s, f, call}
				set(g)
				if err := s.again(seq); err != nil {
					t.Fatal(err)
				}
				finishCue(again)
				synctest.Wait()
				g.share(true)
				g.claude(0, 200)
				g.asked()
				if got := g.claude(2, 50); got < 48 {
					t.Fatal("the repeated answer", got)
				}
				g.claude(0, 100)
				g.asked(true)
				g.leave()
			})
		})
	}
}

func TestAShareThatComesBackIsReadAndToldAgain(t *testing.T) {
	for _, event := range []string{`{"code":"reattached","connections":1}`, `{"code":"attached","connections":1}`, `{"code":"asked","result":"granted","share":2}`} {
		synctest.Test(t, func(t *testing.T) {
			g := cueing(t)
			g.s.mu.Lock()
			r := g.s.current
			g.s.mu.Unlock()
			go g.s.watchShare(r)
			r.slides.mu.Lock()
			r.slides.currentAttempt = 1
			r.slides.mu.Unlock()
			g.f.slidePhase = "sharing"
			g.claude(0, 100)
			g.asked(true)
			g.finish(true)
			g.f.slidePhase = "lost"
			g.claude(0, 150)
			g.asked(true, false)
			g.finish(true)
			g.claude(0, 100)
			g.f.slidePhase = "sharing"
			g.s.handleSlidesEvent(r, event)
			g.claude(0, 150)
			g.asked(true, false, true)
			g.leave()
		})
	}
}

func TestARateLimitedGrantStillBringsTheShareBack(t *testing.T) {
	s, _, r := sharedDeck(t)
	r.slides.currentAttempt, r.slides.overAttempt = 1, 1
	for range 70 {
		s.handleSlidesEvent(r, `{"code":"muted"}`)
	}
	s.handleSlidesEvent(r, `{"code":"asked","result":"granted","share":2}`)
	if r.slides.overAttempt != 0 {
		t.Fatal(r.slides.overAttempt)
	}
}

func TestAReadFromBeforeTheShareCameBackIsNotUsed(t *testing.T) {
	s, f, r := sharedDeck(t)
	r.ctx = t.Context()
	r.slides.currentAttempt = 1
	f.slidePhase = "idle"
	f.slideOnState = func() {
		f.slideOnState = nil
		s.handleSlidesEvent(r, `{"code":"asked","result":"granted","share":2}`)
	}
	s.readShare(r)
	if r.slides.overAttempt != 0 {
		t.Fatal(r.slides.overAttempt)
	}
}
