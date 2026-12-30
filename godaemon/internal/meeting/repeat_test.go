package meeting

import (
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type againCall struct {
	*fakeCall
	asked int
	done  chan struct{}
	quiet bool
}

func (c *againCall) Repeat() (<-chan struct{}, bool) {
	if c.quiet {
		return nil, false
	}
	c.asked++
	c.done = make(chan struct{})
	return c.done, true
}

func repeatable(t *testing.T) (*Service, *fake, *againCall, uint64) {
	t.Helper()
	s, f := setup(t)
	call := &againCall{fakeCall: f.call}
	start(t, s)
	s.awake()
	s.mu.Lock()
	s.current.call = call
	s.mu.Unlock()
	if _, err := s.press(true, SpeakCalled); err != nil {
		t.Fatal(err)
	}
	feed(f, 1, 90)
	f.captions <- Caption{Who: "claude", Text: "unheard"}
	feed(f, 0, 70)
	return s, f, call, s.heardCaption(t, "unheard").Seq
}

func (s *Service) again(seq uint64) error {
	_, err := s.Repeat(s.Current().ID, seq)
	return err
}

func (s *Service) hangUp(t *testing.T) {
	t.Helper()
	s.Leave()
	synctest.Wait()
}

func finishCue(c *againCall) {
	close(c.done)
	synctest.Wait()
}

func countLoud(f *fake, mark byte, n int) (heard int) {
	for range n {
		time.Sleep(20 * time.Millisecond)
		in := Frame{}
		if mark != 0 {
			in[0], in[1] = mark, 1
		}
		f.call.in <- in
		if out := <-f.out; out[1] != 0 {
			heard++
		}
		synctest.Wait()
	}
	return heard
}

func TestARepeatPassesOneAnswerOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := capture(t)
		s, f, call, seq := repeatable(t)
		if err := s.again(seq); err != nil {
			t.Fatal(err)
		}
		if err := s.again(seq); err != ErrRepeatWaiting || call.asked != 1 || s.Current().RepeatSeq != seq {
			t.Fatal("double tap", err, call.asked)
		}
		finishCue(call)
		if got := countLoud(f, 2, 50) + countLoud(f, 0, 10); got != 50 {
			t.Fatal("passed", got)
		}
		if v := s.Current(); v.RepeatSeq != 0 || v.FollowUpUntil != nil {
			t.Fatal(v)
		}
		countLoud(f, 0, 20)
		if got := countLoud(f, 2, 50) + countLoud(f, 0, 10); got != 50 {
			t.Fatal("its own short pause", got)
		}
		countLoud(f, 0, 100)
		f.captions <- Caption{Who: "user", Text: "然後呢"}
		if got := countLoud(f, 3, 90); got != 0 {
			t.Fatal("a second answer", got)
		}
		for _, want := range []string{"event=requested", "event=passed", "reason=repeat"} {
			if !strings.Contains(out.String(), want) {
				t.Error(want)
			}
		}
		s.hangUp(t)
	})
}

func TestARepeatExpiresAndIsCleared(t *testing.T) {
	for name, clear := range map[string]func(*Service, *fake){
		"expiry": func(*Service, *fake) { advance(passWindow + time.Second) },
		"off": func(s *Service, _ *fake) {
			_, _ = s.press(true, SpeakOff)
			_, _ = s.press(true, SpeakCalled)
		},
		"listen closed": func(s *Service, _ *fake) { _, _ = s.press(false, SpeakCalled) },
		"page":          func(_ *Service, f *fake) { f.closings.Add(1); f.update(2) },
		"redial":        func(_ *Service, f *fake) { f.redials <- true; synctest.Wait(); f.redials <- false; synctest.Wait() },
		"presentation": func(s *Service, _ *fake) {
			_, _ = s.Presentation("start", nil)
			_, _ = s.Presentation("end", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f, call, seq := repeatable(t)
				if err := s.again(seq); err != nil {
					t.Fatal(err)
				}
				finishCue(call)
				clear(s, f)
				if v := s.Current(); v.RepeatSeq != 0 || !s.current.voice.passUntil.IsZero() {
					t.Fatal(v)
				}
				s.hangUp(t)
			})
		})
	}
}

func TestASoundThatBeganBeforeTheCueEndedIsJudgedAsUsual(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, call, seq := repeatable(t)
		if err := s.again(seq); err != nil {
			t.Fatal(err)
		}
		countLoud(f, 2, 10)
		finishCue(call)
		if got := countLoud(f, 2, 90); got != 0 {
			t.Fatal(got)
		}
		if s.Current().RepeatSeq != seq {
			t.Fatal("used up")
		}
		s.hangUp(t)
	})
}

func TestRepeatRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, call, seq := repeatable(t)
		if _, err := s.Repeat("other", seq); err != ErrChanged {
			t.Fatal(err)
		}
		if err := s.again(seq - 1); err != ErrRepeatStale {
			t.Fatal(err)
		}
		call.quiet = true
		if err := s.again(seq); err != ErrRepeatUnavailable || s.Current().RepeatSeq != 0 {
			t.Fatal(err)
		}
		call.quiet = false
		countLoud(f, 2, 5)
		if err := s.again(seq); err != ErrRepeatSpeaking {
			t.Fatal(err)
		}
		countLoud(f, 0, 100)
		f.redials <- true
		synctest.Wait()
		if err := s.again(seq); err != ErrRepeatReconnecting {
			t.Fatal(err)
		}
		f.redials <- false
		synctest.Wait()
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		countLoud(f, 3, 50)
		f.captions <- Caption{Who: "claude", Text: "played"}
		countLoud(f, 0, 100)
		played := s.heardCaption(t, "played").Seq
		if err := s.again(played); err != ErrRepeatHeard {
			t.Fatal(err)
		}
		if _, err := s.press(true, SpeakOff); err != nil {
			t.Fatal(err)
		}
		if err := s.again(played); err != ErrRepeatOff || s.Current().Speak != SpeakOff || call.asked != 0 {
			t.Fatal(err)
		}
		s.hangUp(t)
		if _, err := s.Repeat("x", 1); err != ErrState {
			t.Fatal(err)
		}
	})
}

func TestASoundGoingOnAfterAShortPauseDoesNotTakeThePass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, call, seq := repeatable(t)
		if err := s.again(seq); err != nil {
			t.Fatal(err)
		}
		countLoud(f, 2, 10)
		finishCue(call)
		countLoud(f, 0, 20)
		if got := countLoud(f, 2, 90) + countLoud(f, 0, 10); got != 0 || s.Current().RepeatSeq != seq {
			t.Fatal("took the pass mid sentence", got)
		}
		countLoud(f, 0, 75)
		if got := countLoud(f, 3, 50) + countLoud(f, 0, 10); got != 50 || s.Current().RepeatSeq != 0 {
			t.Fatal("not let through after quiet", got)
		}
		s.hangUp(t)
	})
}

func passed(t *testing.T) (*Service, *fake) {
	t.Helper()
	s, f, call, seq := repeatable(t)
	if err := s.again(seq); err != nil {
		t.Fatal(err)
	}
	finishCue(call)
	return s, f
}

func TestARepeatAnswerStartsNoContinuation(t *testing.T) {
	for _, quiet := range []int{75, 250, 1000} {
		synctest.Test(t, func(t *testing.T) {
			s, f := passed(t)
			countLoud(f, 2, 50)
			countLoud(f, 0, quiet)
			if got := countLoud(f, 3, 50) + countLoud(f, 0, 100); got != 0 {
				t.Fatal("heard again after", quiet, got)
			}
			s.hangUp(t)
		})
	}
	synctest.Test(t, func(t *testing.T) {
		s, f := passed(t)
		got := countLoud(f, 2, 30) + countLoud(f, 0, 25) + countLoud(f, 2, 30) + countLoud(f, 0, 60)
		if got != 60 {
			t.Fatal("its own short pause", got)
		}
		s.hangUp(t)
	})
}

func TestAClickDoesNotUseThePass(t *testing.T) {
	for _, quiet := range []int{15, 100} {
		synctest.Test(t, func(t *testing.T) {
			s, f := passed(t)
			countLoud(f, 2, 3)
			if got := countLoud(f, 0, quiet); got != 0 || s.Current().RepeatSeq == 0 {
				t.Fatal("the click took the pass", got)
			}
			got := countLoud(f, 3, 50) + countLoud(f, 0, 100)
			if got < 50 || got > 53 || s.Current().RepeatSeq != 0 {
				t.Fatal("answer after", quiet, got)
			}
			s.hangUp(t)
		})
	}
}

func TestARedialDuringTheCueEndsTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, _, seq := repeatable(t)
		waiting := func() bool {
			buf := make([]byte, 1<<20)
			return strings.Contains(string(buf[:runtime.Stack(buf, true)]), ".(*Service).awaitCue(")
		}
		if err := s.again(seq); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !waiting() {
			t.Fatal("not waiting")
		}
		f.redials <- true
		synctest.Wait()
		if waiting() {
			t.Fatal("still waiting")
		}
		f.redials <- false
		synctest.Wait()
		s.hangUp(t)
	})
}

func TestTwoClicksDoNotAddUpToUseThePass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := passed(t)
		got := countLoud(f, 2, 3) + countLoud(f, 0, 20) + countLoud(f, 2, 3) + countLoud(f, 0, 80)
		if got != 0 || s.Current().RepeatSeq == 0 {
			t.Fatal("the clicks took the pass", got)
		}
		if got := countLoud(f, 3, 50) + countLoud(f, 0, 100); got != 50 || s.Current().RepeatSeq != 0 {
			t.Fatal("answer", got)
		}
		s.hangUp(t)
	})
}

func TestAHeldSoundPlayedForTheNameSpendsThePass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := passed(t)
		countLoud(f, 2, 3)
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		synctest.Wait()
		if got := countLoud(f, 2, 3); got == 0 {
			t.Fatal("not played for the name")
		}
		if s.Current().RepeatSeq != 0 || !s.current.voice.passUntil.IsZero() {
			t.Fatal("the pass stayed open")
		}
		s.hangUp(t)
	})
}

func TestANameCalledBeforeTheSoundStillUsesThePass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := passed(t)
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		synctest.Wait()
		if got := countLoud(f, 2, 50) + countLoud(f, 0, 10); got != 50 || s.Current().RepeatSeq != 0 {
			t.Fatal(got, s.Current().RepeatSeq)
		}
		s.hangUp(t)
	})
}

func TestAHeldSoundPlayedForQuestionsSpendsThePass(t *testing.T) {
	s := newScene(t, SpeakCalled)
	s.v.passUntil = s.now.Add(passWindow)
	s.sound(1, 60*time.Millisecond)
	s.v.present(qaPhase)
	if !s.v.passed || !s.v.passUntil.IsZero() || s.v.state != playing {
		t.Fatal(s.v.state, s.v.passed)
	}
}
