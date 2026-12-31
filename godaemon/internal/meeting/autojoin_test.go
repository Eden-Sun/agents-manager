package meeting

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestNewMeetingsAreTickedOnlyWhenTheSwitchIsOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setupEntryRoles(t, "lead", []string{"lead", "spec"}, []string{"lead", "spec"})
		on := false
		s.cfg.AutoJoinNew = func() bool { return on }
		guest := true
		meeting := func(id string, in time.Duration) appointment {
			return appointment{ID: id, Title: id, Start: time.Now().Add(in), End: time.Now().Add(3 * time.Hour), Guest: &guest}
		}
		known, off := meeting("known", time.Hour), meeting("off", time.Hour)
		sync := func(list ...appointment) string {
			t.Helper()
			got, err := s.replaceUpcoming(t.Context(), "lead", append([]appointment{}, list...))
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(got)
			return string(data)
		}
		ticked := func(bot, id string) bool {
			t.Helper()
			return upcomingItem(t, readUpcoming(t, s, bot), id)["auto"] == true
		}
		put := func(bot, id, body string) {
			t.Helper()
			if _, err := putMeeting(t, s, bot, id, body); err != nil {
				t.Fatal(err)
			}
		}
		sync()
		sync(known, off)
		if ticked("lead", "known") || ticked("lead", "off") {
			t.Fatal("ticked while off")
		}
		on = true
		fresh, running, taken := meeting("fresh", time.Hour), meeting("running", -time.Minute), meeting("taken", time.Hour)
		s.mu.Lock()
		s.agenda.ticks["spec/taken"] = tick{Start: taken.Start, End: taken.End, Auto: true}
		s.mu.Unlock()
		all := []appointment{known, off, fresh, running, taken}
		if out := sync(all...); strings.Contains(out, "running") {
			t.Fatal(out)
		}
		for id, want := range map[string]bool{"known": false, "off": false, "fresh": true, "running": false, "taken": false} {
			if ticked("lead", id) != want {
				t.Fatal(id, "want", want)
			}
		}
		if item := upcomingItem(t, readUpcoming(t, s, "lead"), "fresh"); item["role"] != "a" {
			t.Fatal(item)
		}
		put("lead", "fresh", `{"auto":false}`)
		sync(known)
		sync(all...)
		if ticked("lead", "fresh") {
			t.Fatal("ticked again after unticking")
		}
		put("lead", "known", `{"skipped":true}`)
		put("lead", "known", `{"skipped":false}`)
		later := meeting("later", time.Hour)
		all = append(all, later)
		sync(all...)
		put("lead", "later", `{"skipped":true}`)
		put("lead", "later", `{"skipped":false}`)
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		cfg := s.cfg
		restarted, err := New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		s = restarted
		after := meeting("after", time.Hour)
		sync(append(all, after)...)
		for _, id := range []string{"known", "fresh", "later"} {
			if ticked("lead", id) {
				t.Fatal("ticked again", id)
			}
		}
		if !ticked("lead", "after") {
			t.Fatal("new after restart")
		}
		on = false
		sync(append(all, after)...)
		if !ticked("lead", "after") {
			t.Fatal("turning off unticked")
		}
		advance(4 * time.Hour)
		if len(s.agenda.ticks) != 1 {
			t.Fatal("not pruned", s.agenda.ticks)
		}
	})
}

func TestTheFirstListEverSeenIsNotTicked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		s.cfg.AutoJoinNew = func() bool { return true }
		guest := true
		v := appointment{ID: "m", Title: "test", Start: time.Now().Add(time.Hour), End: time.Now().Add(2 * time.Hour), Guest: &guest}
		for range 2 {
			if _, err := s.replaceUpcoming(t.Context(), "bot", []appointment{v}); err != nil {
				t.Fatal(err)
			}
		}
		if s.agenda.ticks["bot/m"].Auto {
			t.Fatal("a meeting listed before anything was remembered was ticked")
		}
	})
}
