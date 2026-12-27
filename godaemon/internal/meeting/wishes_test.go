package meeting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func finished(t *testing.T, wishes ...string) (*Service, *fake) {
	t.Helper()
	s, f := setup(t)
	f.wishes = wishes
	start(t, s)
	s.Leave()
	synctest.Wait()
	return s, f
}

func restart(t *testing.T, s *Service, down time.Duration) *Service {
	t.Helper()
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := s.cfg
	c.Calls = &voicecall.Service{}
	c.Dir = t.TempDir()
	c.Emit = func(context.Context, string, any) error { return nil }
	if err := os.CopyFS(c.Dir, os.DirFS(s.cfg.Dir)); err != nil {
		t.Fatal(err)
	}
	advance(down)
	next, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func mark(t *testing.T, s *Service, id string, index int, want ...int) {
	t.Helper()
	v, err := s.Handled(id, &index)
	if err != nil || v.WishesHandled == nil || !slices.Equal(v.WishesHandled, want) || !slices.Equal(s.Current().WishesHandled, want) {
		t.Fatal(v, err)
	}
}

func TestMarksSurviveARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := finished(t, "a", "b", "c")
		id := s.Current().ID
		if s.Current().WishesHandled == nil {
			t.Fatal("marks missing before the first one")
		}
		mark(t, s, id, 2, 2)
		advance(23 * time.Hour)
		s = restart(t, s, 0)
		if v := s.Current(); v == nil || v.ID != id || v.State != Ended || v.LimitMinutes != 30 || !slices.Equal(v.Wishes, []string{"a", "b", "c"}) {
			t.Fatal(v)
		}
		mark(t, s, id, 0, 0, 2)
		mark(t, s, id, 0, 0, 2)
		if _, err := s.Prepare(t.Context(), "bot"); err != ErrWishesOpen {
			t.Fatal(err)
		}
		for _, bad := range []int{-1, 3} {
			if _, err := s.Handled(id, &bad); err != ErrInvalid {
				t.Fatal(err)
			}
		}
		mark(t, s, id, 1)
		mark(t, s, id, 1)
		if len(s.Current().Wishes) != 0 {
			t.Fatal("not cleared")
		}
		if s = restart(t, s, 0); s.Current() != nil {
			t.Fatal("handled meeting came back")
		}
		start(t, s)
		s.Leave()
		synctest.Wait()
	})
}

func TestStoredWishesExpireAcrossARestart(t *testing.T) {
	for _, down := range []time.Duration{0, time.Hour} {
		synctest.Test(t, func(t *testing.T) {
			s, _ := finished(t, "a", "b")
			advance(23 * time.Hour)
			s = restart(t, s, down)
			if (s.Current() == nil) != (down > 0) {
				t.Fatal(s.Current())
			}
			advance(time.Hour)
			if v := s.Current(); v != nil && len(v.Wishes) != 0 {
				t.Fatal("wishes outlived the day")
			}
			if _, err := os.Stat(s.wishesPath()); !os.IsNotExist(err) {
				t.Fatal("file retained")
			}
		})
	}
}

func TestStoredMeetingWithoutMarksLoads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := finished(t, "a", "b")
		id := s.Current().ID
		raw, err := os.ReadFile(s.wishesPath())
		if err != nil {
			t.Fatal(err)
		}
		old := strings.Replace(string(raw), `"wishes_handled":[],`, "", 1)
		if old == string(raw) {
			t.Fatal("marks not stored")
		}
		if err := os.WriteFile(s.wishesPath(), []byte(old), 0600); err != nil {
			t.Fatal(err)
		}
		s = restart(t, s, 0)
		if v := s.Current(); v == nil || v.WishesHandled == nil || len(v.Wishes) != 2 {
			t.Fatal(v)
		}
		mark(t, s, id, 1, 1)
		if err := os.WriteFile(s.wishesPath(), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		if s = restart(t, s, 0); s.Current() != nil {
			t.Fatal("damaged file loaded")
		}
	})
}

func TestMarksAtTheSameTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := finished(t, "a", "b", "c")
		id := s.Current().ID
		before := len(f.events)
		var wg sync.WaitGroup
		for _, i := range []int{0, 0, 1, 1, 2, 2} {
			wg.Go(func() {
				if _, err := s.Handled(id, &i); err != nil {
					t.Error(i, err)
				}
			})
		}
		wg.Wait()
		if v := s.Current(); len(v.Wishes) != 0 || len(v.WishesHandled) != 0 || len(f.events) != before+3 {
			t.Fatal(v, len(f.events)-before)
		}
	})
}

func TestAMarkThatCannotBeStoredChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := finished(t, "a", "b")
		id := s.Current().ID
		dir := s.cfg.Dir
		s.cfg.Dir = s.wishesPath()
		i := 0
		if _, err := s.Handled(id, &i); err != ErrCleanup || len(s.Current().WishesHandled) != 0 {
			t.Fatal(err)
		}
		s.cfg.Dir = dir
		mark(t, s, id, 0, 0)
	})
}

func TestLimitAtTheEdge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		start(t, s)
		if s.Current().LimitMinutes != 30 {
			t.Fatal(s.Current())
		}
		advance(9 * time.Minute)
		before, events := s.Current(), len(f.events)
		for _, m := range []int{5, 9, 10} {
			if _, err := s.Limit(m); err != ErrLimitPassed {
				t.Fatal(m, err)
			}
		}
		if v := s.Current(); v.State != InMeeting || v.LimitMinutes != 30 || v.EndsAt != before.EndsAt || len(f.events) != events {
			t.Fatal("a refused limit changed the meeting")
		}
		if v, err := s.Limit(11); err != nil || v.LimitMinutes != 11 || time.Until(*v.EndsAt) != 2*time.Minute {
			t.Fatal(v, err)
		}
		advance(time.Minute + time.Second)
		if _, err := s.Limit(11); err != ErrLimitPassed {
			t.Fatal(err)
		}
		advance(time.Minute)
		if v := s.Current(); v.State != Ended || v.EndReason != "time_over" {
			t.Fatal(v)
		}
	})
}

func TestMarksAndLimitOverHTTP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		f.wishes = []string{"a", "b"}
		mux := http.NewServeMux()
		for _, p := range []string{"GET /api/meeting", "POST /api/meeting/limit", "POST /api/meeting/wishes/handled"} {
			mux.Handle(p, s)
		}
		do := func(method, path, body string, status int, want string) {
			t.Helper()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
			if w.Code != status || !strings.Contains(w.Body.String(), want) {
				t.Fatalf("%s: %d %s", body, w.Code, w.Body)
			}
		}
		start(t, s)
		do("GET", "/api/meeting", "", 200, `"limit_minutes":30`)
		do("GET", "/api/meeting", "", 200, `"wishes_handled":[]`)
		advance(5 * time.Minute)
		do("POST", "/api/meeting/limit", `{"minutes":5}`, 400, `"limit_passed"`)
		s.Leave()
		synctest.Wait()
		id := `{"id":"` + s.Current().ID + `"`
		for _, index := range []string{"2", "-1", "null", `"0"`, "0.5"} {
			do("POST", "/api/meeting/wishes/handled", id+`,"index":`+index+`}`, 400, `"invalid_meeting"`)
		}
		do("POST", "/api/meeting/wishes/handled", id+`,"index":0}`, 200, `"wishes_handled":[0]`)
		do("POST", "/api/meeting/wishes/handled", id+`}`, 200, `"wishes_handled":[]`)
		do("POST", "/api/meeting/wishes/handled", id+`}`, 409, `"meeting_state"`)
	})
}
