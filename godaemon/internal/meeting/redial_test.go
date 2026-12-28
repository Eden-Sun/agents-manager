package meeting

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTheMeetingGoesOnWhileTheBotIsDialledAgain(t *testing.T) {
	for _, gates := range []string{"closed", "open", "alone"} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			start(t, s)
			f.captions <- Caption{Who: "user", Text: "hello"}
			switch gates {
			case "open":
				if _, err := s.press(true, SpeakCalled); err != nil {
					t.Fatal(err)
				}
			case "alone":
				leftAlone(t, s, f)
			}
			synctest.Wait()
			before, captions, events := s.Current(), s.Captions(0), len(f.events)
			for n := range 4 {
				f.redials <- n%2 == 0
				synctest.Wait()
				before.Reconnecting = n%2 == 0
				if after := s.Current(); !reflect.DeepEqual(before, after) || !reflect.DeepEqual(captions, s.Captions(0)) {
					t.Errorf("%s: %+v became %+v", gates, before, after)
				}
				events++
				if want := fmt.Sprintf(`"reconnecting":%v`, n%2 == 0); len(f.events) != events || !strings.Contains(f.events[events-1], want) {
					t.Errorf("%s: %s missing in %q", gates, want, f.events)
				}
				advance(10 * time.Second)
			}
			f.redials <- true
			synctest.Wait()
			s.Leave()
			synctest.Wait()
			if v := s.Current(); v.Reconnecting || v.EndReason != "left_by_user" || f.call.hung.Load() != 1 {
				t.Errorf("%s: %+v", gates, v)
			}
		})
	}
}

func TestThePageDecidesAtTheTenMinutes(t *testing.T) {
	for _, met := range []bool{false, true} {
		for _, at := range []time.Duration{-time.Second, -time.Millisecond, 0} {
			t.Run(fmt.Sprint(met, at), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, f := setup(t)
					want := "user_left"
					if met {
						start(t, s)
						leftAlone(t, s, f)
					} else {
						want = "nobody_came"
						f.count.Store(1)
						f.alone = time.Now().Add(10 * time.Minute)
						if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
					}
					advance(time.Until(f.alone) + at)
					f.redials <- true
					advance(-at)
					f.done <- codedError{"participant_left"}
					synctest.Wait()
					f.call.done <- codedError{"call_lost"}
					synctest.Wait()
					if v := s.Current(); v.State != Ended || v.EndReason != want || v.Error != nil {
						t.Error(v)
					}
				})
			})
		}
	}
}

func TestACallThatCannotBeDialledAgainEndsTheMeeting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		f.redials <- true
		advance(30 * time.Second)
		f.call.done <- codedError{"call_lost"}
		synctest.Wait()
		if v := s.Current(); v.State != Failed || v.Reconnecting || v.EndReason != "call_lost" || v.Error == nil || v.Error.Code != "call_lost" {
			t.Error(v)
		}
	})
}

func TestNothingHeldSurvivesANewCall(t *testing.T) {
	restart := func(s *scene) { s.v.restart(s.now) }
	for name, play := range map[string]func(*scene){
		"held sound": func(s *scene) {
			s.sound(1, 300*time.Millisecond)
			restart(s)
			s.user("弱雞")
			s.quiet(second)
			s.sound(2, second)
			s.heard(lengths{2: second})
		},
		"an old call by name": func(s *scene) {
			s.user("弱雞")
			s.quiet(second)
			restart(s)
			s.sound(1, second)
			s.heard(nil)
		},
		"the rest of a played answer": func(s *scene) {
			s.user("弱雞")
			s.sound(1, second)
			s.quiet(second)
			restart(s)
			s.quiet(2 * second)
			s.sound(2, second)
			s.heard(lengths{1: second})
		},
		"free": func(s *scene) {
			s.v.set(SpeakFree, s.now)
			s.sound(1, second)
			restart(s)
			s.sound(2, second)
			s.heard(lengths{1: second})
		},
		"free, somebody spoke": func(s *scene) {
			s.v.set(SpeakFree, s.now)
			restart(s)
			s.sound(1, 300*time.Millisecond)
			s.quiet(2 * second)
			s.user("你好")
			s.quiet(second)
			s.sound(2, second)
			s.heard(lengths{2: second})
		},
	} {
		t.Run(name, func(t *testing.T) { play(newScene(t, SpeakCalled)) })
	}
}
