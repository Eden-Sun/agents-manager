package meeting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func TestAShortPasswordHidesOnlyItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		f.wishes = []string{"ship order 120267", "send 2026 to Amy", "open " + testLink}
		if _, err := s.Start(t.Context(), "bot", testLink, "2026", "version 12026 is ready"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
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
		if v := s.Current(); v.State != Ended || !slices.Equal(v.Wishes, []string{"ship order 120267", "send ••• to Amy", "open •••"}) {
			t.Error(v)
		}
	})
}

func TestAStartIsRefusedWithItsReasonBeforeAnythingRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		mux := http.NewServeMux()
		mux.Handle("POST /api/bots/{id}/meeting", s)
		for _, c := range []struct{ link, password, brief, want string }{
			{testLink + "/" + strings.Repeat("x", 2048), "2026", "terms", `"error":"bad_link"`},
			{"http://meet.invalid", "2026", "terms", `"error":"bad_link"`},
			{testLink, "", "terms", `"error":"bad_password"`},
			{testLink, strings.Repeat("1", 65), "terms", `"error":"bad_password"`},
			{testLink, "2026", "the code: 2026", `"error":"briefing_has_password","message":"會前簡報裡有會議密碼，請拿掉後再加入 / The briefing contains the meeting password`},
			{testLink, "2026", "see " + testLink, `"error":"invalid_meeting"`},
		} {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/bots/bot/meeting", strings.NewReader(`{"link":"`+c.link+`","password":"`+c.password+`","briefing":"`+c.brief+`"}`)))
			if w.Code != 400 || !strings.Contains(w.Body.String(), c.want) || strings.Contains(w.Body.String(), "2026") {
				t.Errorf("%d %s, want %s", w.Code, w.Body, c.want)
			}
		}
		if s.Current() != nil || len(f.events) != 0 {
			t.Error("a meeting was begun")
		}
	})
}

func TestADaemonStopAsksForNoWishes(t *testing.T) {
	for _, leaving := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			f.wait = make(chan struct{})
			defer close(f.wait)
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
			if v.EndReason != want || !leaving && (v.State != Ended || v.Error != nil) || f.left != v.ID || f.stopped != v.ID {
				t.Error(v)
			}
			if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
				t.Error("the record stays", err)
			}
		})
	}
}

func TestAnUnreadableRecordIsCleanedUpWithoutAnID(t *testing.T) {
	for _, raw := range []string{"", "nonsense\nhome", "../../etc"} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			if err := os.WriteFile(s.path(), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			f.left, f.stopped = "unset", "unset"
			c := s.cfg
			c.Calls = &voicecall.Service{}
			var attempts atomic.Int32
			c.RecoverGuest = func(context.Context) bool { return attempts.Add(1) > 1 }
			next, err := New(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			advance(time.Millisecond)
			if _, ok := c.Calls.ReserveMeeting(); ok || attempts.Load() != 1 {
				t.Fatalf("free before the cleanup, %d tries", attempts.Load())
			}
			advance(time.Second)
			if f.left != "" || f.stopped != "" || attempts.Load() != 2 {
				t.Errorf("left %q, stopped %q, %d tries", f.left, f.stopped, attempts.Load())
			}
			if kept, err := os.ReadFile(s.path() + ".unreadable"); err != nil || string(kept) != raw {
				t.Errorf("set aside: %q %v", kept, err)
			}
			start(t, next)
			next.Leave()
			synctest.Wait()
		})
	}
}

func TestAGuestThatNeedsLongerIsNoFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		f.unfinished.Store(true)
		s.Leave()
		synctest.Wait()
		if v := s.Current(); v.State != Ended || v.Error != nil || v.EndReason != "left_by_user" {
			t.Fatal(v)
		}
		if _, err := s.Start(t.Context(), "bot", testLink, marker, "terms"); err != ErrBusy {
			t.Fatal(err)
		}
		f.unfinished.Store(false)
		advance(time.Second)
		if v := s.Current(); v.State != Ended || v.Error != nil {
			t.Fatal(v)
		}
		start(t, s)
		s.Leave()
		synctest.Wait()
	})
}
