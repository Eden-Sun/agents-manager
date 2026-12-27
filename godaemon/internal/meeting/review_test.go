package meeting

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAShortPasswordHidesOnlyItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		if _, err := s.Start(t.Context(), "bot", testLink, "2026"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		listening(t, s)
		for _, text := range []string{"room 20261", "密碼是2026喔", testLink} {
			f.captions <- Caption{Who: "user", Text: text}
		}
		synctest.Wait()
		var texts []string
		for _, c := range s.Captions(0) {
			texts = append(texts, c.Text)
		}
		if !slices.Equal(texts, []string{"room 20261", "密碼是•••喔", "•••"}) {
			t.Error(texts)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestAStartIsRefusedWithItsReasonBeforeAnythingRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		mux := http.NewServeMux()
		mux.Handle("POST /api/bots/{id}/meeting", s)
		for _, c := range []struct{ link, password, want string }{
			{testLink + "/" + strings.Repeat("x", 2048), "2026", `"error":"bad_link"`},
			{"http://meet.invalid", "2026", `"error":"bad_link"`},
			{testLink, "", `"error":"bad_password"`},
			{testLink, strings.Repeat("1", 65), `"error":"bad_password"`},
		} {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/bots/bot/meeting", strings.NewReader(`{"link":"`+c.link+`","password":"`+c.password+`"}`)))
			if w.Code != 400 || !strings.Contains(w.Body.String(), c.want) || strings.Contains(w.Body.String(), "2026") {
				t.Errorf("%d %s, want %s", w.Code, w.Body, c.want)
			}
		}
		if s.Current() != nil || len(f.events) != 0 {
			t.Error("a meeting was begun")
		}
	})
}

func TestADaemonStopClosesAMeeting(t *testing.T) {
	for _, leaving := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			start(t, s)
			want := "daemon_stopping"
			if leaving {
				want = "left_by_user"
				s.Leave()
				advance(time.Second)
			}
			at := time.Now()
			if err := s.Shutdown(t.Context()); err != nil || time.Since(at) > time.Second {
				t.Fatal(time.Since(at), err)
			}
			if err := s.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			v := s.Current()
			if v.EndReason != want || !leaving && (v.State != Ended || v.Error != nil) || f.left != v.ID || f.call.hung.Load() != 1 {
				t.Error(v)
			}
			if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
				t.Error("the record stays", err)
			}
		})
	}
}

func TestAPasswordThatIsACommandStillWorksAsOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for password, said := range map[string][2]string{"leave": {"leave the meeting", "••• the meeting"}, "離開會議": {"離開會議", "•••"}} {
			s, f := setup(t)
			if _, err := s.Start(t.Context(), "bot", testLink, password); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			listening(t, s)
			f.captions <- Caption{Who: "user", Text: said[0]}
			synctest.Wait()
			if v, got := s.Current(), s.Captions(0); v.EndReason != "left_by_voice" || len(got) != 1 || got[0].Text != said[1] {
				t.Errorf("%+v %+v", v, got)
			}
		}
		s, f := setup(t)
		if _, err := s.Start(t.Context(), "bot", testLink, defaultName); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}
		f.captions <- Caption{Who: "user", Text: defaultName + "，你好"}
		synctest.Wait()
		s.mu.Lock()
		named := s.current.voice.named
		s.mu.Unlock()
		if got := s.Captions(0); !named || len(got) != 1 || got[0].Text != "•••，你好" {
			t.Errorf("named %v, %+v", named, got)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestANameSaidWhileSpeakingIsOffIsNoCall(t *testing.T) {
	for _, after := range []string{"", "弱雞"} {
		s := newScene(t, SpeakOff)
		s.user("弱雞，你好")
		s.quiet(second)
		s.v.set(SpeakCalled, s.now)
		want := lengths{}
		if after != "" {
			s.user(after)
			want[1] = second
		}
		s.sound(1, second)
		s.heard(want)
	}
}
