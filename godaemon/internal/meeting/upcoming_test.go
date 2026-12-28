package meeting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func toggleApproval(t *testing.T, s *Service) {
	t.Helper()
	req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"auto":true}`))
	req.SetPathValue("meeting", "m")
	if _, err := s.upcoming(req, httptest.NewRecorder(), "bot"); err != nil {
		t.Fatal(err)
	}
}

func TestUpcomingApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		notices := 0
		s.cfg.Notify = func(string, string) { notices++ }
		guest := false
		v := appointment{ID: "m", Title: "private title", Start: time.Now().Add(3 * time.Minute), End: time.Now().Add(time.Hour), Guest: &guest}
		syncList := func(delay int, due bool) {
			t.Helper()
			got, err := s.replaceUpcoming("bot", []appointment{v})
			data, _ := json.Marshal(got)
			if err != nil || got.(map[string]any)["next_seconds"] != delay || strings.Contains(string(data), `"join":["m"]`) != due {
				t.Fatal(string(data), err)
			}
		}
		syncList(300, false)
		if _, err := s.start(t.Context(), "bot", testLink, marker, "m", ""); err != errNotDue {
			t.Fatal(err)
		}
		toggleApproval(t, s)
		syncList(300, false)
		v.Start = time.Now().Add(90 * time.Second)
		syncList(20, false)
		advance(31 * time.Second)
		syncList(20, false)
		guest = true
		syncList(20, true)
		if notices != 1 {
			t.Fatal(notices)
		}
		if s.agenda.due("other", "m", time.Now()) || s.agenda.due("bot", "m", time.Now().Add(freshFor)) {
			t.Fatal("approval escaped scope")
		}
		raw, err := os.ReadFile(s.tickPath())
		if err != nil || strings.Contains(string(raw), v.Title) || strings.Contains(strings.Join(f.events, ""), v.Title) {
			t.Fatal("missing or unsafe state")
		}
		if info, err := os.Stat(s.tickPath()); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("permissions")
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err = New(t.Context(), s.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if s.agenda.due("bot", "m", time.Now()) {
			t.Fatal("stale after restart")
		}
		syncList(20, true)
		if notices != 1 {
			t.Fatal("duplicate push")
		}
		slot, _ := s.cfg.Calls.ReserveMeetingFor(t.Context(), "bot")
		if _, err := s.start(t.Context(), "bot", testLink, marker, "m", ""); err != ErrBusy {
			t.Fatal(err)
		}
		syncList(20, true)
		slot.Release()
		idle := make(chan struct{})
		s.cfg.Working = func(context.Context, string) bool {
			select {
			case <-idle:
				return false
			default:
				return true
			}
		}
		if _, err := s.start(t.Context(), "bot", testLink, marker, "m", ""); err != nil {
			t.Fatal(err)
		}
		advance(time.Second)
		if f.dialled != "" {
			t.Fatal("typed during turn")
		}
		close(idle)
		advance(5 * time.Second)
		if got := s.Current(); !got.Ready || !got.Listen || got.Speak != SpeakCalled {
			t.Error(got)
		}
		s.Leave()
		synctest.Wait()
		syncList(300, false)
		advance(time.Hour)
		if len(s.agenda.ticks) != 0 {
			t.Fatal("expired approval")
		}
	})
}

func TestUpcomingTurnTimeoutAndCancel(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, f := setup(t)
			s.cfg.Working = func(context.Context, string) bool { return true }
			guest := true
			_, err := s.replaceUpcoming("bot", []appointment{{ID: "m", Title: "test", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}})
			if err != nil {
				t.Fatal(err)
			}
			toggleApproval(t, s)
			if _, err := s.start(t.Context(), "bot", testLink, marker, "m", ""); err != nil {
				t.Fatal(err)
			}
			advance(time.Second)
			if cancel {
				s.Leave()
			}
			advance(91 * time.Second)
			if f.dialled != "" || s.agenda.due("bot", "m", time.Now()) == cancel {
				t.Fatal("wrong retry")
			}
			if !cancel && s.Current().EndReason != "meeting_turn_timeout" {
				t.Fatal(s.Current())
			}
		})
	}
}

func TestUpcomingPrincipals(t *testing.T) {
	_, ro := testdb.Fresh(t, `INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','P',CURRENT_TIMESTAMP);
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('bot','p','b','claude','proof',CURRENT_TIMESTAMP),('other','p','c','claude','second',CURRENT_TIMESTAMP);`)
	s, _ := setup(t)
	mux := http.NewServeMux()
	for _, route := range []string{"POST /api/bots/{id}/meeting", "PUT /api/bots/{id}/meeting/upcoming", "GET /api/bots/{id}/meeting/upcoming", "PUT /api/bots/{id}/meeting/upcoming/{meeting}"} {
		mux.Handle(route, s)
	}
	h := auth.Middleware(auth.Resolver{DB: ro, UIToken: auth.Fixed("user")})(mux)
	for _, c := range []struct {
		method, who, bot, path, body string
		want                         int
	}{
		{"PUT", "bot", "bot", "/upcoming", `{"meetings":[]}`, 200},
		{"PUT", "user", "bot", "/upcoming", `{"meetings":[]}`, 403},
		{"PUT", "bot", "other", "/upcoming", `{"meetings":[]}`, 403},
		{"PUT", "other", "other", "/upcoming", `{"meetings":[]}`, 422},
		{"GET", "bot", "bot", "/upcoming", "", 403},
		{"GET", "user", "bot", "/upcoming", "", 200},
		{"PUT", "bot", "bot", "/upcoming/m", `{"auto":true}`, 403},
		{"PUT", "bot", "bot", "/upcoming/m", `{"auto":true,"role":"b"}`, 403},
		{"PUT", "bot", "bot", "/upcoming", `{"meetings":[{"link":"x"}]}`, 400},
		{"POST", "bot", "bot", "", "{}", 403},
		{"POST", "bot", "bot", "", `{"link":"` + testLink + `","password":"` + marker + `","upcoming_id":"m","role":"b"}`, 403},
		{"POST", "user", "bot", "", `{"link":"` + testLink + `","password":"` + marker + `","role":"c"}`, 400},
	} {
		req := httptest.NewRequest(c.method, "/api/bots/"+c.bot+"/meeting"+c.path, strings.NewReader(c.body))
		if c.who == "user" {
			req.Header.Set("X-AM-Token", "user")
		} else {
			req.Header.Set("X-AM-Bot-Id", c.who)
			req.Header.Set("X-AM-Bot-Token", map[string]string{"bot": "proof", "other": "second"}[c.who])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%+v: %d %s", c, w.Code, w.Body)
		}
	}
}

func TestUpcomingRolePersistsAndDrivesAutoJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		s.cfg.Role = func(id string) (string, string, []string, bool) {
			if id == "b" {
				return "若姬", "請用柔和的女聲，用台灣的說法", nil, true
			}
			if id == "a" {
				return "弱雞", "請用台灣的說法", nil, true
			}
			return "", "", nil, false
		}
		guest := true
		v := appointment{ID: "m", Title: "standup", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}
		if _, err := s.replaceUpcoming("bot", []appointment{v}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"auto":true,"role":"b"}`))
		req.SetPathValue("meeting", "m")
		if _, err := s.upcoming(req, httptest.NewRecorder(), "bot"); err != nil {
			t.Fatal(err)
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		var err error
		s, err = New(t.Context(), s.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.replaceUpcoming("bot", []appointment{v}); err != nil {
			t.Fatal(err)
		}
		got, err := s.start(t.Context(), "bot", testLink, marker, "m", "")
		if err != nil {
			t.Fatal(err)
		}
		if got.Name != "若姬" {
			t.Fatalf("auto-join used %q, want 若姬", got.Name)
		}
		advance(5 * time.Second)
		if f.dialled != "bot 若姬" {
			t.Fatalf("dialled %q", f.dialled)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestUpcomingDelay60sWhenGuestMeetingRunningOrSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		guestTrue := true
		guestFalse := false
		check := func(name string, items []appointment, wantDelay int) {
			t.Helper()
			got, err := s.replaceUpcoming("bot", items)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if d := got.(map[string]any)["next_seconds"]; d != wantDelay {
				t.Fatalf("%s: next_seconds=%v, want %d", name, d, wantDelay)
			}
		}
		now := time.Now()
		check("guest off soon stays 300", []appointment{{ID: "m1", Title: "a", Start: now.Add(5 * time.Minute), End: now.Add(time.Hour), Guest: &guestFalse}}, 300)
		check("guest on >10m stays 300", []appointment{{ID: "m2", Title: "a", Start: now.Add(15 * time.Minute), End: now.Add(time.Hour), Guest: &guestTrue}}, 300)
		check("guest on within 10m is 60", []appointment{{ID: "m3", Title: "a", Start: now.Add(10 * time.Minute), End: now.Add(time.Hour), Guest: &guestTrue}}, 60)
		check("guest on running now is 60", []appointment{{ID: "m4", Title: "a", Start: now.Add(-5 * time.Minute), End: now.Add(time.Hour), Guest: &guestTrue}}, 60)
		req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"auto":true}`))
		req.SetPathValue("meeting", "m5")
		check("before auto tick", []appointment{{ID: "m5", Title: "a", Start: now.Add(time.Minute), End: now.Add(time.Hour), Guest: &guestTrue}}, 60)
		if _, err := s.upcoming(req, httptest.NewRecorder(), "bot"); err != nil {
			t.Fatal(err)
		}
		check("ticked within 2m is 20", []appointment{{ID: "m5", Title: "a", Start: now.Add(time.Minute), End: now.Add(time.Hour), Guest: &guestTrue}}, 20)
	})
}
