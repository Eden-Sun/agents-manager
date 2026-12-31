package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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
		v := appointment{ID: "m", Title: "private title", Start: time.Now().Add(9 * time.Minute), End: time.Now().Add(time.Hour), Guest: &guest}
		syncList := func(delay int, due bool) {
			t.Helper()
			got, err := s.replaceUpcoming(t.Context(), "bot", []appointment{v})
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
		v.Start = time.Now().Add(5*time.Minute + 30*time.Second)
		syncList(20, false)
		advance(31 * time.Second)
		syncList(20, false)
		guest = true
		syncList(20, true)
		if notices != 1 {
			t.Fatal(notices)
		}
		if s.agenda.due("other", "m", time.Now(), s.leadTime()) || s.agenda.due("bot", "m", time.Now().Add(freshFor), s.leadTime()) {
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
		if s.agenda.due("bot", "m", time.Now(), s.leadTime()) {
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
		if _, ok := s.agenda.ticks["bot/m"]; ok {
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
			_, err := s.replaceUpcoming(t.Context(), "bot", []appointment{{ID: "m", Title: "test", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}})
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
			if f.dialled != "" || s.agenda.due("bot", "m", time.Now(), s.leadTime()) == cancel {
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
		{"PUT", "bot", "bot", "/upcoming/m", `{"skipped":true}`, 403},
		{"PUT", "bot", "bot", "/upcoming", `{"meetings":[{"link":"x"}]}`, 400},
		{"POST", "bot", "bot", "", "{}", 403},
		{"POST", "bot", "bot", "", `{"upcoming_id":"m","start_called":true}`, 403},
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
		if _, err := s.replaceUpcoming(t.Context(), "bot", []appointment{v}); err != nil {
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
		if _, err := s.replaceUpcoming(t.Context(), "bot", []appointment{v}); err != nil {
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
			got, err := s.replaceUpcoming(t.Context(), "bot", items)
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

func setupEntryRoles(t *testing.T, lead string, entries, eligible []string) *Service {
	t.Helper()
	s, _ := setup(t)
	in := func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, id := range list {
			m[id] = true
		}
		return m
	}
	entrySet, eligSet := in(entries), in(eligible)
	s.cfg.Entry = func(_ context.Context, id string) bool { return entrySet[id] }
	s.cfg.Lead = func(_ context.Context, id string) bool { return id == lead }
	s.cfg.Eligible = func(_ context.Context, id string) bool { return eligSet[id] }
	return s
}

func tickUpcoming(t *testing.T, s *Service, bot, body string) (any, error) {
	t.Helper()
	return putMeeting(t, s, bot, "m", body)
}

func putMeeting(t *testing.T, s *Service, bot, id, body string) (any, error) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body))
	req.SetPathValue("meeting", id)
	return s.upcoming(req, httptest.NewRecorder(), bot)
}

func readUpcoming(t *testing.T, s *Service, bot string) any {
	t.Helper()
	v, err := s.upcoming(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder(), bot)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func upcomingList(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func upcomingItem(t *testing.T, v any, id string) map[string]any {
	t.Helper()
	items, _ := upcomingList(t, v)["meetings"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item["id"] == id {
			return item
		}
	}
	t.Fatalf("meeting %q not in list %v", id, v)
	return nil
}

func TestSpecialistCalendarTickAndLeadJoinsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		f := s.cfg.Joiner.(*fake)
		s.cfg.Role = func(id string) (string, string, []string, bool) {
			if id == "b" {
				return "若姬", "style-b", nil, true
			}
			return "弱雞", "style-a", nil, true
		}
		guest := true
		v := appointment{ID: "m", Title: "standup", Start: time.Now().Add(30 * time.Second), End: time.Now().Add(time.Hour), Guest: &guest}
		got, err := s.replaceUpcoming(t.Context(), "lead", []appointment{v})
		if err != nil {
			t.Fatal(err)
		}
		if got.(map[string]any)["next_seconds"] != 60 || len(got.(map[string]any)["join"].([]string)) != 0 {
			t.Fatal(got)
		}
		if item := upcomingItem(t, readUpcoming(t, s, "spec"), "m"); item["auto"] != false {
			t.Fatal("specialist cannot read the lead calendar:", item)
		}
		if _, err := tickUpcoming(t, s, "lead", `{"auto":true,"role":"a"}`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.start(t.Context(), "spec", testLink, marker, "m", ""); err != errNotDue {
			t.Fatalf("specialist joined on the lead tick: %v", err)
		}
		req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"meetings":[]}`))
		req.Pattern = "PUT /api/bots/{id}/meeting/upcoming"
		if _, err := s.upcoming(req, httptest.NewRecorder(), "spec"); err != ErrNotEntry {
			t.Fatalf("specialist replaced the calendar: %v", err)
		}
		out, err := tickUpcoming(t, s, "spec", `{"auto":true,"role":"b"}`)
		if err != nil {
			t.Fatal(err)
		}
		if upcomingList(t, out)["replaced_bot_id"] != "lead" {
			t.Fatal("replacement not reported:", out)
		}
		if item := upcomingItem(t, readUpcoming(t, s, "lead"), "m"); item["auto"] != false || item["auto_bot_id"] != "spec" {
			t.Fatal("lead does not see the specialist tick:", item)
		}
		got, err = s.replaceUpcoming(t.Context(), "lead", []appointment{v})
		if err != nil {
			t.Fatal(err)
		}
		if got.(map[string]any)["next_seconds"] != 20 {
			t.Fatal("specialist tick did not shorten the delay:", got)
		}
		if join, _ := got.(map[string]any)["join"].([]string); len(join) != 1 || join[0] != "m" {
			t.Fatal("specialist tick not due:", got)
		}
		joined, err := s.start(t.Context(), "lead", testLink, marker, "m", "")
		if err != nil {
			t.Fatal(err)
		}
		if joined.BotID != "spec" || joined.Name != "若姬" || joined.Title != "standup" {
			t.Fatal("lead joined the wrong bot or role:", joined)
		}
		advance(5 * time.Second)
		if f.dialled != "spec 若姬" || !s.Current().Ready {
			t.Fatalf("dialled %q ready %v", f.dialled, s.Current())
		}
		for _, bot := range []string{"lead", "spec"} {
			if items := upcomingItemsOf(t, readUpcoming(t, s, bot)); len(items) != 0 {
				t.Fatalf("joined meeting still listed for %s: %v", bot, items)
			}
		}
		if s.agenda.due("spec", "m", time.Now(), s.leadTime()) || s.agenda.due("lead", "m", time.Now(), s.leadTime()) {
			t.Fatal("joined meeting is due again")
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true}`); err != ErrState {
			t.Fatalf("tick on a joined meeting: %v", err)
		}
		s.Leave()
		synctest.Wait()
	})
}

func upcomingItemsOf(t *testing.T, v any) []any {
	t.Helper()
	items, _ := upcomingList(t, v)["meetings"].([]any)
	return items
}

func TestConflictReplacementCancelsJoiningSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		s.cfg.Working = func(context.Context, string) bool { return true }
		guest := true
		v := appointment{ID: "m", Title: "standup", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}
		if _, err := s.replaceUpcoming(t.Context(), "lead", []appointment{v}); err != nil {
			t.Fatal(err)
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true,"role":"a"}`); err != nil {
			t.Fatal(err)
		}
		joined, err := s.start(t.Context(), "lead", testLink, marker, "m", "")
		if err != nil || joined.BotID != "spec" {
			t.Fatal(joined, err)
		}
		advance(time.Second)
		if s.Current().Ready {
			t.Fatal("session ready before the conflict")
		}
		out, err := tickUpcoming(t, s, "lead", `{"auto":true,"role":"a"}`)
		if err != nil {
			t.Fatal(err)
		}
		if upcomingList(t, out)["replaced_bot_id"] != "spec" {
			t.Fatal("replacement not reported:", out)
		}
		if cur := s.Current(); cur == nil || cur.BotID != "spec" || cur.EndReason != "cancelled" {
			t.Fatalf("joining session not cancelled: %+v", cur)
		}
		advance(2 * time.Second)
		synctest.Wait()
		if item := upcomingItem(t, readUpcoming(t, s, "spec"), "m"); item["auto"] != false || item["auto_bot_id"] != "lead" {
			t.Fatal("specialist does not see the lead tick:", item)
		}
	})
}

func TestLeadChangeInvalidatesUploadedCalendar(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		guest := true
		v := appointment{ID: "m", Title: "standup", Start: time.Now().Add(30 * time.Second), End: time.Now().Add(time.Hour), Guest: &guest}
		if _, err := s.replaceUpcoming(t.Context(), "lead", []appointment{v}); err != nil {
			t.Fatal(err)
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true}`); err != nil {
			t.Fatal(err)
		}
		s.cfg.Lead = func(context.Context, string) bool { return false }
		if list := upcomingList(t, readUpcoming(t, s, "spec")); list["meetings"] != nil {
			t.Fatal("stale calendar still readable:", list)
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true}`); err != ErrState {
			t.Fatalf("tick after the lead change: %v", err)
		}
		if _, err := s.start(t.Context(), "lead", testLink, marker, "m", ""); err != errNotDue {
			t.Fatalf("join after the lead change: %v", err)
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func insertStaleTick(s *Service, bot string, v appointment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agenda.ticks == nil {
		s.agenda.ticks = map[string]tick{}
	}
	s.agenda.ticks[bot+"/"+v.ID] = tick{Start: v.Start, End: v.End, Auto: true}
}

func TestLeadJoinsSpecialistPastStaleEntryTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		guest := true
		v := appointment{ID: "m", Title: "standup", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}
		if _, err := s.replaceUpcoming(t.Context(), "lead", []appointment{v}); err != nil {
			t.Fatal(err)
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true,"role":"a"}`); err != nil {
			t.Fatal(err)
		}
		insertStaleTick(s, "aaa", v)
		joined, err := s.start(t.Context(), "lead", testLink, marker, "m", "")
		if err != nil || joined.BotID != "spec" {
			t.Fatal("lead did not join the specialist past the stale tick:", joined, err)
		}
		advance(5 * time.Second)
		if !s.Current().Ready {
			t.Fatal("the specialist session is not ready:", s.Current())
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestTickingAutoClearsStaleAndSpecialistTicks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		guest := true
		v := appointment{ID: "m", Title: "standup", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}
		if _, err := s.replaceUpcoming(t.Context(), "lead", []appointment{v}); err != nil {
			t.Fatal(err)
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true,"role":"a"}`); err != nil {
			t.Fatal(err)
		}
		insertStaleTick(s, "aaa", v)
		out, err := tickUpcoming(t, s, "lead", `{"auto":true,"role":"a"}`)
		if err != nil {
			t.Fatal(err)
		}
		if upcomingList(t, out)["replaced_bot_id"] != "spec" {
			t.Fatal("the stale tick was reported as replaced:", out)
		}
		s.mu.Lock()
		staleAuto := s.agenda.ticks["aaa/m"].Auto
		specAuto := s.agenda.ticks["spec/m"].Auto
		s.mu.Unlock()
		if staleAuto || specAuto {
			t.Fatal("not all other ticks were cleared")
		}
		if item := upcomingItem(t, readUpcoming(t, s, "spec"), "m"); item["auto"] != false || item["auto_bot_id"] != "lead" {
			t.Fatal("specialist does not see the lead tick:", item)
		}
	})
}

func TestUpcomingLeadTimeFollowsSetting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		lead := 0
		s.cfg.LeadMinutes = func() int { return lead }
		guest := true
		v := appointment{ID: "m", Title: "test", Start: time.Now().Add(30 * time.Minute), End: time.Now().Add(2 * time.Hour), Guest: &guest}
		poll := func(until time.Duration, delay int, due bool) {
			t.Helper()
			v.Start = time.Now().Add(until)
			got, err := s.replaceUpcoming(t.Context(), "bot", []appointment{v})
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(got)
			if got.(map[string]any)["next_seconds"] != delay || strings.Contains(string(data), `"join":["m"]`) != due || s.agenda.due("bot", "m", time.Now(), s.leadTime()) != due {
				t.Fatal(until, lead, string(data))
			}
		}
		poll(30*time.Minute, 300, false)
		toggleApproval(t, s)
		poll(11*time.Minute, 300, false)
		poll(10*time.Minute, 60, false)
		poll(6*time.Minute+time.Second, 60, false)
		poll(6*time.Minute, 20, false)
		poll(5*time.Minute+time.Second, 20, false)
		poll(5*time.Minute, 20, true)
		lead = 10
		poll(15*time.Minute+time.Second, 300, false)
		poll(15*time.Minute, 60, false)
		poll(11*time.Minute, 20, false)
		poll(10*time.Minute, 20, true)
		lead = 1
		poll(2*time.Minute, 20, false)
		poll(time.Minute, 20, true)
	})
}

func TestUpcomingGuestClosedWarnsOnceAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		var plain, guestPush []string
		watch := func() {
			s.cfg.Notify = func(string, string) { plain = append(plain, "plain") }
			s.cfg.NotifyGuest = func(bot, id string, atLead bool) {
				guestPush = append(guestPush, fmt.Sprint(bot, "/", id, "/", atLead))
			}
		}
		watch()
		guest := false
		v := appointment{ID: "m", Title: "test", Start: time.Now().Add(40 * time.Minute), End: time.Now().Add(2 * time.Hour), Guest: &guest}
		sync := func() (string, string) {
			t.Helper()
			got, err := s.replaceUpcoming(t.Context(), "bot", []appointment{v})
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(got)
			return string(data), s.agenda.failures["bot/m"]
		}
		sync()
		toggleApproval(t, s)
		advance(10 * time.Minute)
		sync()
		sync()
		if len(plain) != 0 || !slices.Equal(guestPush, []string{"bot/m/false"}) {
			t.Fatal(plain, guestPush)
		}
		advance(25 * time.Minute)
		if out, why := sync(); strings.Contains(out, `"join":["m"]`) || why != "guest_disabled" {
			t.Fatal(out, why)
		}
		sync()
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		restarted, err := New(t.Context(), s.cfg)
		if err != nil {
			t.Fatal(err)
		}
		s = restarted
		watch()
		if _, why := sync(); why != "guest_disabled" || !slices.Equal(guestPush, []string{"bot/m/false", "bot/m/true"}) {
			t.Fatal(why, guestPush)
		}
		guest = true
		if out, why := sync(); !strings.Contains(out, `"join":["m"]`) || why != "" || len(guestPush) != 2 {
			t.Fatal(out, why, guestPush)
		}
		guest, guestPush = false, nil
		s.agenda.ticks["bot/late"] = tick{Auto: true, End: v.End}
		v.ID, v.Start = "late", time.Now().Add(2*time.Minute)
		sync()
		sync()
		if !slices.Equal(guestPush, []string{"bot/late/true"}) || !s.agenda.ticks["bot/late"].Notified || len(plain) != 0 {
			t.Fatal(guestPush, plain)
		}
	})
}
