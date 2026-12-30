package meeting

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func called(s *scene) {
	s.user("弱雞")
	s.sound(1, second)
	s.quiet(2 * second)
}

func ask(s *scene, mark byte, text string) {
	s.user(text)
	s.quiet(900 * time.Millisecond)
	s.sound(mark, second)
	s.quiet(2 * second)
}

func TestTheFollowUpWindow(t *testing.T) {
	for name, play := range map[string]func(*scene){
		"one question, then renewed by its answer": func(s *scene) {
			called(s)
			ask(s, 2, "那下一個呢")
			ask(s, 3, "再下一個呢")
			s.heard(lengths{1: second, 2: second, 3: second})
		},
		"closes after fifteen seconds": func(s *scene) {
			called(s)
			s.quiet(12 * second)
			ask(s, 2, "那下一個呢")
			s.quiet(16 * second)
			ask(s, 3, "再下一個呢")
			s.heard(lengths{1: second, 2: second})
		},
		"one question takes one answer": func(s *scene) {
			called(s)
			ask(s, 2, "那下一個呢")
			s.v.followUntil = time.Time{}
			ask(s, 3, "嗯")
			s.heard(lengths{1: second, 2: second, 3: 0})
		},
		"bare acknowledgements do not invite": func(s *scene) {
			called(s)
			for _, ack := range []string{"嗯", "好的，謝謝。", "OK, thank you!", "got it", "uh-huh"} {
				s.user(ack)
				s.quiet(900 * time.Millisecond)
				s.sound(2, second)
				s.quiet(2 * second)
			}
			s.heard(lengths{1: second})
		},
		"capped at sixty seconds from the first follow-up": func(s *scene) {
			called(s)
			for range 5 {
				s.quiet(9 * second)
				ask(s, 2, "然後呢")
			}
			s.quiet(9 * second)
			ask(s, 3, "還有呢")
			s.heard(lengths{1: second, 2: 5 * second})
		},
		"an explicit name resets the cap": func(s *scene) {
			called(s)
			for range 5 {
				s.quiet(9 * second)
				ask(s, 2, "然後呢")
			}
			ask(s, 3, "弱雞還有呢")
			s.quiet(9 * second)
			ask(s, 4, "然後呢")
			s.heard(lengths{1: second, 2: 5 * second, 3: second, 4: second})
		},
		"mute clears it": func(s *scene) {
			called(s)
			s.v.set(SpeakOff, s.now)
			s.v.set(SpeakCalled, s.now)
			ask(s, 2, "然後呢")
			s.heard(lengths{1: second})
		},
		"free mode never opens it": func(s *scene) {
			s.v.set(SpeakFree, s.now)
			s.sound(1, second)
			s.v.set(SpeakCalled, s.now)
			s.quiet(2 * second)
			ask(s, 2, "然後呢")
			s.heard(lengths{1: second})
		},
		"a redial clears it": func(s *scene) {
			called(s)
			s.v.restart(s.now)
			s.v.fresh = false
			ask(s, 2, "然後呢")
			s.heard(lengths{1: second})
		},
		"a close keeps the rest of the answer from reopening it": func(s *scene) {
			s.user("弱雞")
			s.sound(1, second)
			s.v.clearFollowUp()
			s.sound(1, second)
			s.quiet(2 * second)
			ask(s, 2, "然後呢")
			s.heard(lengths{1: 2 * second})
		},
		"a daemon notice does not open it": func(s *scene) {
			s.v.hush(true)
			s.sound(1, second)
			s.v.hush(false)
			s.quiet(2 * second)
			ask(s, 2, "然後呢")
			s.heard(nil)
		},
		"a caption soon after a free answer starts still counts": func(s *scene) {
			s.v.set(SpeakFree, s.now)
			s.sound(1, 100*time.Millisecond)
			turn := s.v.turn
			s.user("等一下")
			if s.v.turn != turn+1 {
				s.t.Error("caption ignored")
			}
			s.sound(1, second)
			s.heard(lengths{1: 1100 * time.Millisecond})
		},
		"presenting needs no name and opens no window": func(s *scene) {
			s.v.present(presentingPhase)
			s.sound(1, second)
			s.quiet(2 * second)
			s.v.present("")
			ask(s, 2, "然後呢")
			s.heard(lengths{1: second})
		},
		"questions and answers need no name": func(s *scene) {
			s.v.present(qaPhase)
			ask(s, 1, "然後呢")
			s.v.present("")
			ask(s, 2, "然後呢")
			s.heard(lengths{1: second})
		},
	} {
		t.Run(name, func(t *testing.T) { play(newScene(t, SpeakCalled)) })
	}
}

func TestTheIntroNeverOpensTheWindow(t *testing.T) {
	s := newScene(t, SpeakCalled)
	s.v.fresh = true
	s.sound(1, second)
	s.quiet(2 * second)
	if !s.v.followUntil.IsZero() {
		t.Fatal("opened by the intro")
	}
}

func capture(t *testing.T) *bytes.Buffer {
	out := &bytes.Buffer{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return out
}

func TestAnswersAreCountedInAndOut(t *testing.T) {
	out := capture(t)
	s := newScene(t, SpeakCalled)
	s.user("弱雞")
	s.sound(1, second)
	s.quiet(2 * second)
	s.sound(2, second)
	s.quiet(3 * second)
	s.user("嗯")
	s.sound(3, second)
	s.quiet(2 * second)
	s.v.finish()
	for _, want := range []string{"in_frames=50 out_frames=50 held_ms=0 disposition=played", "out_frames=0 held_ms=1500 disposition=dropped"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q missing from %s", want, out)
		}
	}
	a := s.v.answers[0]
	if a.id == 0 || a.onset.IsZero() || a.inFrames != 100 || a.outFrames != 100 || a.disposition != answerPlayed || a.reason != whyFollowUp {
		t.Errorf("%+v", a)
	}
}

func TestPresentationAndFollowUpInTheService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := capture(t)
		s, f := setup(t)
		if _, err := s.Presentation("start", nil); err != ErrState {
			t.Fatal(err)
		}
		start(t, s)
		s.awake()
		if _, err := s.Presentation("start", nil); err != ErrState {
			t.Fatal("reopened a closed gate", err)
		}
		press := func() {
			t.Helper()
			if _, err := s.press(true, SpeakCalled); err != nil {
				t.Fatal(err)
			}
		}
		press()
		bad := 29
		if _, err := s.Presentation("qa", &bad); err != ErrInvalid {
			t.Fatal(err)
		}
		say := func(mark byte, n int) (heard int) {
			for range n {
				time.Sleep(20 * time.Millisecond)
				in := Frame{}
				if mark != 0 {
					in[0], in[1] = mark, 1
				}
				f.call.in <- in
				if got := <-f.out; got[1] != 0 {
					heard++
				}
				synctest.Wait()
			}
			return heard
		}
		if v, err := s.Presentation("start", nil); err != nil || v.Presentation != presentingPhase || v.QAUntil != nil {
			t.Fatal(v, err)
		}
		if say(1, 50) != 50 {
			t.Fatal("the report was held")
		}
		if v, err := s.Presentation("qa", nil); err != nil || v.Presentation != qaPhase || v.QAUntil == nil || time.Until(*v.QAUntil) != 3*time.Minute {
			t.Fatal(v, err)
		}
		advance(3 * time.Minute)
		if v := s.Current(); v.Presentation != "" || v.QAUntil != nil || v.Speak != SpeakCalled {
			t.Fatal("did not expire", v)
		}
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		if say(2, 50) != 50 || s.Current().FollowUpUntil == nil {
			t.Fatal("no follow-up window", s.Current())
		}
		advance(16 * time.Second)
		if s.Current().FollowUpUntil != nil {
			t.Fatal("expiry was not published")
		}
		say(0, 100)
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		say(3, 50)
		if v, err := s.Presentation("end", nil); err != nil || v.FollowUpUntil != nil || s.current.voice.followOpen(time.Now()) {
			t.Fatal(v, err)
		}
		for name, close := range map[string]func(){
			"off": func() {
				if _, err := s.press(true, SpeakOff); err != nil {
					t.Fatal(err)
				}
			},
			"listen": func() {
				if _, err := s.press(false, SpeakCalled); err != nil {
					t.Fatal(err)
				}
			},
			"page":   func() { f.closings.Add(1); f.update(2) },
			"redial": func() { f.redials <- true; synctest.Wait(); f.redials <- false; synctest.Wait() },
		} {
			press()
			if _, err := s.Presentation("qa", nil); err != nil {
				t.Fatal(name, err)
			}
			close()
			if v := s.Current(); v.Presentation != "" || v.QAUntil != nil {
				t.Fatal(name, v)
			}
		}
		press()
		s.Presentation("start", nil)
		s.Leave()
		synctest.Wait()
		if v := s.Current(); v.Presentation != "" {
			t.Fatal(v)
		}
		for _, want := range []string{"meeting: name_match", "caption_delay_ms=", "speak_mode=called", "voice_state=", "follow_up_open=", "discarded=false", "meeting: gate_transition", "source=leave", "source=redial", "source=presentation", "source=qa_expired"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%q not logged", want)
			}
		}
		if strings.Contains(out.String(), "弱雞") {
			t.Error("text in the log")
		}
	})
}

func TestAJoinThatStartsCalled(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*fake)
		want string
		open bool
	}{
		"opens once both sides are up": {func(*fake) {}, SpeakCalled, true},
		"not after a safety close":     {func(f *fake) { f.closings.Add(1) }, SpeakOff, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				c.set(f)
				if _, err := s.start(t.Context(), "bot", testLink, marker, "", "", true); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if v := s.Current(); v.Speak != c.want || v.Listen != c.open {
					t.Fatal(v)
				}
				s.Leave()
				synctest.Wait()
			})
		})
	}
}

func TestASilentTickJoinsWithBothGatesClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		guest := true
		if _, err := s.replaceUpcoming(t.Context(), "bot", []appointment{{ID: "m", Title: "test", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"auto":true,"silent":true}`))
		req.SetPathValue("meeting", "m")
		if _, err := s.upcoming(req, httptest.NewRecorder(), "bot"); err != nil || !s.agenda.ticks["bot/m"].Silent {
			t.Fatal(err)
		}
		if _, err := s.start(t.Context(), "bot", testLink, marker, "m", ""); err != nil {
			t.Fatal(err)
		}
		advance(time.Second)
		if v := s.Current(); !v.Ready || v.Listen || v.Speak != SpeakOff || !s.agenda.ticks["bot/m"].Joined {
			t.Fatal(v)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestEndCutsTheAnswerAndItsContinuation(t *testing.T) {
	const ms = time.Millisecond
	for name, play := range map[string]func(*scene){
		"a follow-up answer": func(s *scene) {
			called(s)
			s.user("然後呢")
			s.sound(2, second)
			s.v.end(s.now)
			s.v.clearFollowUp()
			s.sound(2, second)
			s.quiet(1500 * ms)
			s.sound(3, second)
			s.heard(lengths{1: second, 2: second})
		},
		"the continuation of a follow-up answer": func(s *scene) {
			called(s)
			s.user("然後呢")
			s.sound(2, second)
			s.quiet(1500 * ms)
			s.sound(3, second)
			s.v.end(s.now)
			s.v.clearFollowUp()
			s.sound(3, second)
			s.heard(lengths{1: second, 2: second})
		},
		"a presentation": func(s *scene) {
			s.v.present(presentingPhase)
			s.sound(1, second)
			s.v.end(s.now)
			s.v.present("")
			s.sound(1, second)
			s.quiet(1500 * ms)
			s.sound(2, second)
			s.heard(lengths{1: second})
		},
		"a called answer finishes but does not continue": func(s *scene) {
			s.user("弱雞")
			s.sound(1, second)
			s.v.end(s.now)
			s.v.clearFollowUp()
			s.sound(1, second)
			s.quiet(1500 * ms)
			s.sound(2, second)
			s.heard(lengths{1: 2 * second})
		},
		"expiry of the questions lets the sentence finish": func(s *scene) {
			s.v.present(qaPhase)
			s.sound(1, second)
			s.v.present("")
			s.sound(1, second)
			s.quiet(1500 * ms)
			s.sound(2, second)
			s.heard(lengths{1: 2 * second})
		},
	} {
		t.Run(name, func(t *testing.T) { play(newScene(t, SpeakCalled)) })
	}
}

func TestPresentationWhileJoiningChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		f.joining = 4 * time.Second
		if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
			t.Fatal(err)
		}
		advance(time.Second)
		for _, action := range []string{"start", "qa", "end"} {
			if _, err := s.Presentation(action, nil); err != ErrState {
				t.Fatal(action, err)
			}
		}
		if v := s.Current(); v.State != Joining || v.JoinedAt != nil {
			t.Fatal(v)
		}
		s.Leave()
		synctest.Wait()
	})
}
