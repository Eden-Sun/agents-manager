package meeting

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func leftAlone(t *testing.T, s *Service, f *fake) time.Time {
	t.Helper()
	if _, err := s.press(true, SpeakFree); err != nil {
		t.Fatal(err)
	}
	f.alone = time.Now().Add(10 * time.Minute)
	f.update(1)
	v := s.Current()
	if v.State != InMeeting || v.Listen || v.Speak != SpeakOff || *v.Participants != 1 || v.AloneUntil == nil || !v.AloneUntil.Equal(f.alone) {
		t.Fatal(v)
	}
	return f.alone
}

func TestAloneKeepsTheMeetingWithClosedGates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		until := leftAlone(t, s, f)
		mux := http.NewServeMux()
		mux.Handle("POST /api/meeting/gates", s)
		v := s.Current()
		for wants, code := range map[string]int{`"listen":true,"speak":"off"}`: 409, `"listen":false,"speak":"called"}`: 409, `"listen":false,"speak":"off"}`: 200} {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/meeting/gates", strings.NewReader(fmt.Sprintf(`{"meeting_id":%q,"gate":%d,%s`, v.ID, v.Gate, wants))))
			if w.Code != code || code == 409 != strings.Contains(w.Body.String(), `"meeting_state"`) || f.gates != [2]bool{} {
				t.Fatal(w.Code, w.Body)
			}
		}
		if last := f.events[len(f.events)-1]; !strings.Contains(last, `"alone_until":"`+until.Format(time.RFC3339)) {
			t.Fatal(last)
		}
		advance(9 * time.Minute)
		f.alone = time.Time{}
		f.update(2)
		if v := s.Current(); v.State != InMeeting || v.AloneUntil != nil || v.Listen || v.Speak != SpeakOff || *v.Participants != 2 {
			t.Fatal(v)
		}
		if last := f.events[len(f.events)-1]; !strings.Contains(last, `"alone_until":null`) {
			t.Fatal(last)
		}
		advance(time.Hour)
		if v := s.Current(); v.State != InMeeting || v.Listen || v.Speak != SpeakOff {
			t.Fatal("opened or ended by itself", v)
		}
		if again := leftAlone(t, s, f); again.Sub(until) < time.Hour {
			t.Fatal("old deadline kept")
		}
		f.done <- codedError{"participant_left"}
		synctest.Wait()
		if v := s.Current(); v.State != Ended || v.EndReason != "user_left" || v.AloneUntil != nil || v.Error != nil {
			t.Fatal(v)
		}
	})
}

func TestAnEmptyMeetingIsJoinedAndWaits(t *testing.T) {
	for _, came := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			f.count.Store(1)
			f.alone = time.Now().Add(10 * time.Minute)
			if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			v := s.Current()
			if v.State != InMeeting || *v.Participants != 1 || v.AloneUntil == nil || !v.AloneUntil.Equal(f.alone) || v.JoinedAt == nil || v.Met || v.Listen || v.Speak != SpeakOff {
				t.Fatal(v)
			}
			if _, err := s.press(true, SpeakCalled); err != ErrState {
				t.Fatal(err)
			}
			want := "nobody_came"
			if came {
				want = "user_left"
				f.alone = time.Time{}
				f.update(2)
				if v := s.Current(); !v.Met || v.AloneUntil != nil || v.Listen || v.Speak != SpeakOff {
					t.Fatal(v)
				}
				leftAlone(t, s, f)
				if !s.Current().Met {
					t.Fatal("forgot that somebody was there")
				}
			}
			f.done <- codedError{"participant_left"}
			synctest.Wait()
			if v := s.Current(); v.State != Ended || v.EndReason != want || v.Error != nil || v.AloneUntil != nil {
				t.Fatal(v)
			}
		})
	}
}

func TestLeavingWhileAlone(t *testing.T) {
	for want, end := range map[string]func(*Service, *fake){
		"left_by_user": func(s *Service, _ *fake) { _, _ = s.Leave() },
		"other_joined": func(_ *Service, f *fake) { f.alone = time.Time{}; f.update(3); f.done <- codedError{"other_joined"} },
		"watchdog":     func(_ *Service, f *fake) { f.done <- codedError{"watchdog"} },
		"count_unreadable": func(_ *Service, f *fake) {
			f.alone = time.Time{}
			f.update(-1)
			f.done <- codedError{"count_unreadable"}
		},
	} {
		t.Run(want, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := setup(t)
				start(t, s)
				leftAlone(t, s, f)
				end(s, f)
				synctest.Wait()
				if v := s.Current(); v.State != Ended && v.State != Failed || v.EndReason != want || v.AloneUntil != nil {
					t.Fatal(v)
				}
			})
		})
	}
}
