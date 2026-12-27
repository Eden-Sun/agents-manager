package meeting

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func say(f *fake, text string) {
	f.captions <- Caption{Who: "user", Text: text}
	synctest.Wait()
}

func TestWordsCountOnlyWhileListening(t *testing.T) {
	const order = "弱雞，離開會議"
	for name, c := range map[string]struct {
		play  func(*testing.T, *Service, *fake)
		leave bool
	}{
		"never turned on": {func(*testing.T, *Service, *fake) {}, false},
		"on":              {func(t *testing.T, s *Service, _ *fake) { listening(t, s) }, true},
		"off for less than five seconds": {func(t *testing.T, s *Service, _ *fake) {
			listening(t, s)
			_, _ = s.press(false, SpeakOff)
			advance(4900 * time.Millisecond)
		}, true},
		"off for five seconds": {func(t *testing.T, s *Service, _ *fake) {
			listening(t, s)
			_, _ = s.press(false, SpeakOff)
			advance(5 * time.Second)
		}, false},
		"alone": {func(t *testing.T, s *Service, f *fake) { leftAlone(t, s, f) }, false},
		"back within five seconds": {func(t *testing.T, s *Service, f *fake) {
			leftAlone(t, s, f)
			advance(2 * time.Second)
			f.alone = time.Time{}
			f.update(2)
		}, false},
		"reconnecting": {func(t *testing.T, s *Service, f *fake) {
			listening(t, s)
			f.redials <- true
			synctest.Wait()
		}, false},
		"connected again": {func(t *testing.T, s *Service, f *fake) {
			listening(t, s)
			f.redials <- true
			f.redials <- false
			synctest.Wait()
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				start(t, s)
				c.play(t, s, f)
				say(f, order)
				v, told := s.Current(), len(s.Captions(0))
				s.mu.Lock()
				fresh := s.current.voice.fresh
				s.mu.Unlock()
				if (v.EndReason == "left_by_voice") != c.leave || (told == 1) != c.leave || fresh == c.leave {
					t.Errorf("ended %q, %d captions, fresh %v", v.EndReason, told, fresh)
				}
				_, _ = s.Leave()
				synctest.Wait()
			})
		})
	}
}

func TestWordsWhileThePageIsStillJoiningDoNotCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		r := s.begin("bot")
		s.caption(r, credentials{}, Caption{Who: "user", Text: "請離開會議"})
		if r.ctx.Err() != nil || len(s.Captions(0)) != 0 || !r.voice.fresh {
			t.Error(s.Current())
		}
		r.cancel()
	})
}

func TestEveryWayOfClosingClosesTheCallsMicrophone(t *testing.T) {
	for name, closing := range map[string]func(*testing.T, *Service, *fake){
		"by the user":  func(_ *testing.T, s *Service, _ *fake) { _, _ = s.press(false, SpeakOff) },
		"by the page":  func(_ *testing.T, _ *Service, f *fake) { f.update(3) },
		"by departure": func(t *testing.T, s *Service, f *fake) { leftAlone(t, s, f) },
		"by leaving":   func(_ *testing.T, s *Service, _ *fake) { _, _ = s.Leave(); synctest.Wait() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				start(t, s)
				if f.call.open.Load() {
					t.Fatal("open at the start")
				}
				listening(t, s)
				if !f.call.open.Load() {
					t.Fatal("closed while listening")
				}
				closing(t, s, f)
				if f.call.open.Load() {
					t.Error("still open")
				}
				_, _ = s.Leave()
				synctest.Wait()
			})
		})
	}
}

func TestAnOldPressOpensNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		listening(t, s)
		before := *s.Current()
		leftAlone(t, s, f)
		f.alone = time.Time{}
		f.update(2)
		old := Press{before.ID, before.Gate, true, SpeakFree}
		other := Press{"another", s.Current().Gate, true, SpeakOff}
		for _, p := range []Press{old, other} {
			v, err := s.Gates(p)
			if err != ErrChanged || v.Listen || v.Speak != SpeakOff || v.ID != before.ID || f.gates != [2]bool{} {
				t.Errorf("%+v: %+v %v", p, v, err)
			}
		}
		if _, err := s.press(true, SpeakFree); err != nil {
			t.Fatal(err)
		}
		if v, err := s.Gates(Press{before.ID, before.Gate, false, SpeakFree}); err != nil || v.Listen || v.Speak != SpeakFree {
			t.Error("an old press could not close listening", v, err)
		}
		if v, err := s.Gates(Press{before.ID, before.Gate, true, SpeakCalled}); err != ErrChanged || v.Listen || v.Speak != SpeakCalled {
			t.Error(v, err)
		}
		if v, err := s.Gates(Press{Speak: SpeakOff}); err != nil || v.Listen || v.Speak != SpeakOff {
			t.Error("closing was refused", v, err)
		}
		_, _ = s.Leave()
		synctest.Wait()
	})
}

func TestAPageThatClosedByItselfIsNotOpenedByTheNextPress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		listening(t, s)
		f.gates = [2]bool{}
		if v, err := s.press(true, SpeakCalled); err != ErrChanged || v.Listen || v.Speak != SpeakOff || f.gates != [2]bool{} {
			t.Error(v, err)
		}
		_, _ = s.Leave()
		synctest.Wait()
	})
}

func TestAPreparationIsStoppedByADiscard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		f.preparing = 8 * time.Second
		began, done := time.Now(), make(chan bool)
		prepare := func() { ready, err := s.Prepare(context.Background(), "bot"); done <- ready && err == nil }
		go prepare()
		advance(time.Second)
		if err := s.Discard(t.Context(), "other"); err != ErrNotEntry {
			t.Error(err)
		}
		if err := s.Discard(t.Context(), "bot"); err != nil {
			t.Fatal(err)
		}
		if <-done || time.Since(began) != time.Second || f.discarded.Load() != 1 {
			t.Error("the preparation went on", time.Since(began), f.discarded.Load())
		}
		go prepare()
		if !<-done {
			t.Error("no preparation after a discard")
		}
	})
}

func TestTwoQuickClosingsOpenNothingAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		if _, err := s.press(true, SpeakFree); err != nil {
			t.Fatal(err)
		}
		v := s.Current()
		if _, err := s.Gates(Press{v.ID, v.Gate, false, SpeakFree}); err != nil {
			t.Fatal(err)
		}
		if now, err := s.Gates(Press{v.ID, v.Gate, true, SpeakOff}); err != ErrChanged || now.Listen || now.Speak != SpeakOff || f.gates != [2]bool{} {
			t.Error(now, err)
		}
		_, _ = s.press(false, SpeakFree)
		v = s.Current()
		if _, err := s.press(false, SpeakCalled); err != nil || s.Current().Gate == v.Gate {
			t.Error("speaking less counts as nothing", err)
		}
		_, _ = s.Leave()
		synctest.Wait()
	})
}

func TestAPageThatClosesDuringAPressStaysClosed(t *testing.T) {
	for _, open := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			start(t, s)
			if open {
				listening(t, s)
			}
			v := s.Current()
			shut := func() { f.gates = [2]bool{}; f.closings.Add(1) }
			f.setting.Store(&shut)
			if now, err := s.press(true, SpeakCalled); err != ErrChanged || now.Listen || now.Speak != SpeakOff || now.Gate == v.Gate || f.gates != [2]bool{} {
				t.Error(now, err)
			}
			_, _ = s.Leave()
			synctest.Wait()
		})
	}
}

func TestACaptionIsJudgedByTheTimeItWasRead(t *testing.T) {
	const order = "弱雞，離開會議"
	for name, c := range map[string]struct {
		read  func(*Service) time.Time
		leave bool
	}{
		"read while joined and closed": {func(s *Service) time.Time {
			at := time.Now()
			advance(time.Second)
			_, _ = s.press(true, SpeakOff)
			return at
		}, false},
		"read while listening, delivered late": {func(s *Service) time.Time {
			_, _ = s.press(true, SpeakOff)
			at := time.Now()
			advance(time.Second)
			_, _ = s.press(false, SpeakOff)
			advance(time.Minute)
			return at
		}, true},
		"read between two times of listening": {func(s *Service) time.Time {
			_, _ = s.press(true, SpeakOff)
			_, _ = s.press(false, SpeakOff)
			advance(6 * time.Second)
			at := time.Now()
			advance(time.Second)
			_, _ = s.press(true, SpeakOff)
			return at
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				start(t, s)
				f.captions <- Caption{Who: "user", Text: order, At: c.read(s)}
				synctest.Wait()
				if v := s.Current(); (v.EndReason == "left_by_voice") != c.leave || (len(s.Captions(0)) == 1) != c.leave {
					t.Error(v)
				}
				_, _ = s.Leave()
				synctest.Wait()
			})
		})
	}
}

func TestTheCallPassesOnWhenACaptionWasRead(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	c := &engineCall{link: &voicecall.Link{Events: make(chan any, 1), Closed: make(chan struct{})}, captions: make(chan Caption, 1), done: make(chan error, 1)}
	c.link.Events <- voicecall.Said{Who: "user", Text: "x", At: at}
	go c.watch(make(chan struct{}))
	if got := <-c.captions; !got.At.Equal(at) {
		t.Error(got.At)
	}
	close(c.link.Closed)
	<-c.done
}

func TestADiscardDuringTheChecksStopsThePreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		check := s.cfg.Eligible
		s.cfg.Eligible = func(ctx context.Context, bot string) bool { time.Sleep(time.Second); return check(ctx, bot) }
		done := make(chan bool)
		go func() { ready, err := s.Prepare(context.Background(), "bot"); done <- ready || err != nil }()
		advance(500 * time.Millisecond)
		_ = s.Discard(t.Context(), "bot")
		if <-done || f.prepared.Load() != 0 {
			t.Error("the browser was started")
		}
	})
}

func TestARedialThatWasOverBeforeItWasSeenKeepsListening(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		listening(t, s)
		c := &engineCall{link: &voicecall.Link{Events: make(chan any, 2), Closed: make(chan struct{})}, redials: make(chan bool, 1), done: make(chan error, 1)}
		c.link.Events <- voicecall.Notice{Code: voicecall.NoticeRedial}
		c.link.Events <- voicecall.Notice{Code: voicecall.NoticeRedialed}
		go c.watch(make(chan struct{}))
		synctest.Wait()
		if len(c.redials) != 1 {
			t.Fatal("both notices are still queued")
		}
		go s.redials(s.current, c)
		synctest.Wait()
		say(f, "弱雞，離開會議")
		if v := s.Current(); v.EndReason != "left_by_voice" {
			t.Errorf("deaf while listening is shown as %v", v.Listen)
		}
		_, _ = s.Leave()
		close(c.link.Closed)
		synctest.Wait()
	})
}
