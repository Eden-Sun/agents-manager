package joiner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func people(r *room, n int) { r.send("meet", map[string]any{"people": n}) }

func aloneAt(t *testing.T, s *session) time.Time {
	t.Helper()
	waitFor(t, 2*time.Second, "alone", func() bool { return !s.State().AloneUntil.IsZero() })
	st := s.State()
	if st.Participants != 1 || st.Listen || st.Speak {
		t.Fatalf("%+v", st)
	}
	return st.AloneUntil
}

func company(t *testing.T, s *session) {
	t.Helper()
	waitFor(t, 4*time.Second, "somebody back", func() bool { return s.State() == State{Participants: 2} })
}

func aloneRoom(t *testing.T, alone time.Duration, change ...func(*timing)) (*room, *session) {
	t.Helper()
	r := newRoom(t)
	j := newJoiner(t)
	j.timing.alone = alone
	for _, f := range change {
		f(&j.timing)
	}
	return r, joined(t, r, j)
}

func TestAloneStaysWithClosedGatesAndLeavesAtTheDeadline(t *testing.T) {
	r, s := aloneRoom(t, 6*time.Second)
	gates(t, s, true, true)
	at := time.Now()
	people(r, 1)
	until := aloneAt(t, s)
	if d := until.Sub(at); d < 5900*time.Millisecond || d > 7*time.Second {
		t.Errorf("alone until %v from now", d)
	}
	if err := s.SetGates(context.Background(), true, false); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	var open bool
	if err := s.eval("__am.gates(7,7)", &open); err != nil || open {
		t.Errorf("the page opened a gate while alone: %v %v", open, err)
	}
	time.Sleep(3 * time.Second)
	if s.Reason() != "" || s.State().AloneUntil != until {
		t.Fatalf("%q %+v", s.Reason(), s.State())
	}
	ended(t, s, 5*time.Second, CodeAlone)
	if d := r.leftAt().Sub(until).Abs(); d > time.Second {
		t.Errorf("left %v away from the deadline", d)
	}
}

func TestComingBackKeepsTheMeetingAndTheGatesClosed(t *testing.T) {
	r, s := aloneRoom(t, 5*time.Second)
	gates(t, s, true, true)
	people(r, 1)
	first := aloneAt(t, s)
	time.Sleep(time.Second)
	people(r, 2)
	company(t, s)
	time.Sleep(time.Until(first) + 500*time.Millisecond)
	if st := s.State(); s.Reason() != "" || st != (State{Participants: 2}) {
		t.Fatalf("%q %+v", s.Reason(), st)
	}
	gates(t, s, true, true)
	people(r, 1)
	if again := aloneAt(t, s); time.Until(again) < 4*time.Second {
		t.Errorf("only %v after somebody was really back", time.Until(again))
	}
}

func TestAFlickeringCountNeitherRestartsNorShortensTheDeadline(t *testing.T) {
	r, s := aloneRoom(t, 7*time.Second)
	people(r, 1)
	until := aloneAt(t, s)
	for range 3 {
		people(r, 2)
		time.Sleep(700 * time.Millisecond)
		if st := s.State(); st.Participants != 1 || st.AloneUntil != until {
			t.Fatalf("%+v, want alone until %v", st, until)
		}
		people(r, 1)
		time.Sleep(700 * time.Millisecond)
	}
	ended(t, s, 6*time.Second, CodeAlone)
	if d := r.leftAt().Sub(until).Abs(); d > time.Second {
		t.Errorf("left %v away from the deadline", d)
	}
}

func TestComingBackJustBeforeTheDeadlineCounts(t *testing.T) {
	r, s := aloneRoom(t, 4*time.Second)
	people(r, 1)
	until := aloneAt(t, s)
	time.Sleep(time.Until(until) - time.Second)
	people(r, 2)
	company(t, s)
	time.Sleep(time.Second)
	if s.Reason() != "" {
		t.Fatal(s.Reason())
	}
}

func TestAShortDropIsSeenByThePageItself(t *testing.T) {
	_, s := aloneRoom(t, time.Minute, func(t *timing) { t.poll = 3 * time.Second })
	time.Sleep(200 * time.Millisecond)
	gates(t, s, true, true)
	s.mu.Lock()
	epoch := s.speak
	s.mu.Unlock()
	if err := s.eval(`new Promise(ok=>{const b=document.getElementById('people'),was=b.textContent;b.textContent='成員（1 人）';setTimeout(()=>{b.textContent=was;ok(true)},300)})`, nil); err != nil {
		t.Fatal(err)
	}
	shutWithin(t, s, 500*time.Millisecond)
	time.Sleep(3 * time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.speak != 0 || epoch == 0 {
		t.Fatal("a gate opened again")
	}
}

func TestOtherDangersStayStrictWhileAlone(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		limit        time.Duration
		act          func(*testing.T, *room, *session)
	}{
		{"third person", CodeOthers, 6 * time.Second, func(_ *testing.T, r *room, _ *session) { people(r, 3) }},
		{"back and then a third person", CodeOthers, 6 * time.Second, func(t *testing.T, r *room, s *session) {
			people(r, 2)
			company(t, s)
			people(r, 3)
		}},
		{"third person right after coming back", CodeOthers, 6 * time.Second, func(_ *testing.T, r *room, _ *session) {
			people(r, 2)
			time.Sleep(300 * time.Millisecond)
			people(r, 3)
		}},
		{"count gone", CodeCountUnread, 6 * time.Second, func(_ *testing.T, r *room, _ *session) { people(r, -1) }},
		{"reload", CodeReloaded, 6 * time.Second, func(_ *testing.T, r *room, _ *session) { r.send("meet", map[string]any{"reload": true}) }},
		{"connection dropped", CodeConnectionLost, 25 * time.Second, func(_ *testing.T, r *room, _ *session) { r.other.close() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, s := aloneRoom(t, time.Minute, func(t *timing) { t.relink = 3 * time.Second })
			gates(t, s, true, true)
			people(r, 1)
			aloneAt(t, s)
			c.act(t, r, s)
			ended(t, s, c.limit, c.reason)
			if st := s.State(); st.Listen || st.Speak || !st.AloneUntil.IsZero() {
				t.Errorf("%+v", st)
			}
		})
	}
}

func TestAConnectionThePageClosedWhileAloneIsNeededOnlyOnceSomebodyIsBack(t *testing.T) {
	r, s := aloneRoom(t, time.Minute, func(t *timing) { t.relink = 2 * time.Second })
	people(r, 1)
	aloneAt(t, s)
	if err := s.eval("pc.close()", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3500 * time.Millisecond)
	if s.Reason() != "" {
		t.Fatal(s.Reason())
	}
	people(r, 2)
	ended(t, s, 8*time.Second, CodeConnectionLost)
}

func TestTheShippedDeadlineIsTenMinutesInThePage(t *testing.T) {
	j, err := New(Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if script := j.profile.script(j.timing); !strings.Contains(script, `"silence":5000,"alone":600000,"back":2000}`) {
		t.Error(script[len(script)-200:])
	}
}
