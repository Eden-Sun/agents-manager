package meeting

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

func TestSkippedMeetingStaysOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		pushes := 0
		watch := func() {
			s.cfg.Notify = func(string, string) { pushes++ }
			s.cfg.NotifyGuest = func(string, string, bool) { pushes++ }
		}
		watch()
		guest := false
		v := appointment{ID: "m", Title: "standup", Start: time.Now().Add(40 * time.Minute), End: time.Now().Add(time.Hour), Guest: &guest}
		sync := func(list ...appointment) string {
			t.Helper()
			got, err := s.replaceUpcoming(t.Context(), "lead", append([]appointment{}, list...))
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(got)
			return string(data)
		}
		put := func(bot, body string) {
			t.Helper()
			if _, err := tickUpcoming(t, s, bot, body); err != nil {
				t.Fatal(bot, body, err)
			}
		}
		stays := func() {
			t.Helper()
			item := upcomingItem(t, readUpcoming(t, s, "spec"), "m")
			if item["skipped"] != true || item["auto"] != false || item["auto_bot_id"] != nil || item["failure"] != nil {
				t.Fatal(item)
			}
		}
		sync(v)
		put("spec", `{"auto":true,"role":"b"}`)
		put("lead", `{"skipped":true}`)
		stays()
		item := upcomingItem(t, readUpcoming(t, s, "spec"), "m")
		if item["role"] != "b" || item["join_at"] != v.Start.Add(-5*time.Minute).Truncate(time.Second).Format(time.RFC3339) {
			t.Fatal(item)
		}
		for _, body := range []string{`{"auto":true}`, `{"silent":true}`, `{"skipped":true,"auto":true}`, `{"skipped":false,"auto":true}`} {
			if _, err := tickUpcoming(t, s, "spec", body); err != ErrState {
				t.Fatal(body, err)
			}
		}
		stays()
		advance(14 * time.Minute)
		sync()
		v.Start, v.End = time.Now().Add(3*time.Minute), v.End.Add(time.Hour)
		idle := `{"join":[],"next_seconds":300}`
		if out := sync(v); out != idle || pushes != 0 {
			t.Fatal(out, pushes)
		}
		guest = true
		if out := sync(v); out != idle {
			t.Fatal(out)
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		restarted, err := New(t.Context(), s.cfg)
		if err != nil {
			t.Fatal(err)
		}
		s = restarted
		watch()
		sync(v)
		stays()
		for _, bot := range []string{"lead", "spec"} {
			if _, err := s.start(t.Context(), bot, testLink, marker, "m", ""); err != errNotDue {
				t.Fatal(bot, err)
			}
		}
		put("spec", `{"skipped":false}`)
		if item := upcomingItem(t, readUpcoming(t, s, "lead"), "m"); item["skipped"] != false || item["auto"] != false {
			t.Fatal(item)
		}
		sync(v)
		if pushes != 1 {
			t.Fatal("reminder after undo", pushes)
		}
		put("lead", `{"auto":true}`)
		if _, err := s.start(t.Context(), "lead", testLink, marker, "m", ""); err != nil {
			t.Fatal(err)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestSkipCancelsAJoiningSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		s.cfg.Working = func(context.Context, string) bool { return true }
		guest := true
		v := appointment{ID: "m", Title: "standup", Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}
		if _, err := s.replaceUpcoming(t.Context(), "lead", []appointment{v}); err != nil {
			t.Fatal(err)
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true}`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.start(t.Context(), "lead", testLink, marker, "m", ""); err != nil {
			t.Fatal(err)
		}
		advance(time.Second)
		if _, err := tickUpcoming(t, s, "lead", `{"skipped":true}`); err != nil {
			t.Fatal(err)
		}
		if cur := s.Current(); cur == nil || cur.EndReason != "cancelled" {
			t.Fatalf("still joining: %+v", cur)
		}
		advance(2 * time.Second)
		synctest.Wait()
		if _, err := tickUpcoming(t, s, "lead", `{"skipped":false}`); err != nil {
			t.Fatal(err)
		}
		if _, err := tickUpcoming(t, s, "spec", `{"auto":true}`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.start(t.Context(), "lead", testLink, marker, "m", ""); err != nil {
			t.Fatal(err)
		}
		advance(time.Second)
		if _, err := tickUpcoming(t, s, "lead", `{"skipped":false}`); err != nil {
			t.Fatal(err)
		}
		if cur := s.Current(); cur.EndReason != "" {
			t.Fatalf("undo cancelled a session: %+v", cur)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestTicksWrittenBeforeSkipLoad(t *testing.T) {
	s, _ := setup(t)
	old := `{"bot/m":{"start":"2030-01-01T00:00:00Z","end":"2030-01-01T01:00:00Z","auto":true,"joined":false,"notified":false}}`
	if err := os.WriteFile(s.tickPath(), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.loadTicks(); err != nil || !s.agenda.ticks["bot/m"].Auto || skipped(s.agenda.ticks, "m") {
		t.Fatal(err, s.agenda.ticks)
	}
}
