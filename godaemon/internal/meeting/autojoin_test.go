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
		for k := range s.agenda.ticks {
			if !strings.HasPrefix(k, "/") {
				t.Fatal("not pruned", s.agenda.ticks)
			}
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

func TestATurnedDownMeetingStaysRememberedPastItsEnd(t *testing.T) {
	for name, turnDown := range map[string][]string{
		"unticked": {`{"auto":false}`},
		"skipped":  {`{"skipped":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := setup(t)
				s.cfg.AutoJoinNew = func() bool { return true }
				guest := true
				sync := func(list ...appointment) {
					t.Helper()
					if _, err := s.replaceUpcoming(t.Context(), "bot", append([]appointment{}, list...)); err != nil {
						t.Fatal(err)
					}
				}
				restart := func() {
					t.Helper()
					if err := s.Shutdown(t.Context()); err != nil {
						t.Fatal(err)
					}
					cfg := s.cfg
					restarted, err := New(t.Context(), cfg)
					if err != nil {
						t.Fatal(err)
					}
					s = restarted
				}
				remembered := func(key string) (tick, bool) {
					s.mu.Lock()
					defer s.mu.Unlock()
					v, ok := s.agenda.ticks[key]
					return v, ok
				}
				v := appointment{ID: "m", Title: "test", Start: time.Now().Add(time.Hour), End: time.Now().Add(2 * time.Hour), Guest: &guest}
				sync()
				sync(v)
				if got, _ := remembered("bot/m"); !got.Auto {
					t.Fatal("not ticked when new")
				}
				for _, body := range turnDown {
					if _, err := putMeeting(t, s, "bot", "m", body); err != nil {
						t.Fatal(err)
					}
				}
				sync()
				advance(3 * time.Hour)
				restart()
				ended := v
				ended.Start, ended.End = time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
				sync(ended)
				v.Start, v.End = time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
				sync(v)
				if got, ok := remembered("bot/m"); got.Auto || got.Skipped {
					t.Fatal(got, ok)
				}
				advance(2*time.Hour + seenKeep - time.Minute)
				restart()
				if _, ok := remembered("/m"); !ok {
					t.Fatal("forgotten early")
				}
				advance(2 * time.Minute)
				restart()
				if _, ok := remembered("/m"); ok {
					t.Fatal("kept too long")
				}
			})
		})
	}
}
