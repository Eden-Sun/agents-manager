package joiner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	waitFor(t, 4*time.Second, "somebody back", func() bool { return uncounted(s.State()) == State{Participants: 2} })
}

func aloneRoom(t *testing.T, alone time.Duration, change ...func(*timing)) (*room, *session) {
	t.Helper()
	r := newRoom(t)
	return r, enter(t, r, alone, change...)
}

func enter(t *testing.T, r *room, alone time.Duration, change ...func(*timing)) *session {
	t.Helper()
	j := newJoiner(t)
	j.timing.alone = alone
	for _, f := range change {
		f(&j.timing)
	}
	return joined(t, r, j)
}

func TestAloneStaysWithClosedGatesAndLeavesAtTheDeadline(t *testing.T) {
	bothStarts(t, checkAloneDeadline)
}

func checkAloneDeadline(t *testing.T, j *Joiner) {
	r := newRoom(t)
	j.timing.alone = 6 * time.Second
	s := joined(t, r, j)
	gates(t, s, true, true)
	at := time.Now()
	people(r, 1)
	until := aloneAt(t, s)
	if d := until.Sub(at); d < 5900*time.Millisecond || d > 7*time.Second {
		t.Errorf("alone until %v from now", d)
	}
	if err := s.SetGates(context.Background(), true, false, s.State().Closings); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	var open bool
	if err := s.eval(fmt.Sprintf("__am.gates(7,7,%d)", s.shuts), &open); err != nil || open {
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
	if st := s.State(); s.Reason() != "" || uncounted(st) != (State{Participants: 2}) {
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

func empty(t *testing.T, alone time.Duration) (*room, *session, time.Time) {
	t.Helper()
	r := newRoom(t)
	r.solo, r.people = true, 1
	at := time.Now()
	s := enter(t, r, alone)
	return r, s, at
}

func TestAnEmptyMeetingIsJoinedAndLeftAtTheDeadline(t *testing.T) {
	r, s, at := empty(t, 7*time.Second)
	until := aloneAt(t, s)
	if d := until.Sub(at); d < 7*time.Second || d > 11*time.Second {
		t.Errorf("alone until %v after the start", d)
	}
	if err := s.SetGates(context.Background(), true, true, s.State().Closings); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	ended(t, s, 9*time.Second, CodeAlone)
	if d := r.leftAt().Sub(until).Abs(); d > time.Second {
		t.Errorf("left %v away from the deadline", d)
	}
}

func TestSomebodyComesToAnEmptyMeeting(t *testing.T) {
	r, s, _ := empty(t, time.Minute)
	aloneAt(t, s)
	if err := r.other.eval("start()", nil); err != nil {
		t.Fatal(err)
	}
	people(r, 2)
	company(t, s)
	talk(t, s).freq.Store(660)
	time.Sleep(500 * time.Millisecond)
	if l := r.heardByOther(660, 300); l > 0.001 {
		t.Errorf("heard before a gate was opened: %f", l)
	}
	waitFor(t, 5*time.Second, "open gates", func() bool { return s.SetGates(context.Background(), true, true, s.State().Closings) == nil })
	waitFor(t, 5*time.Second, "speech at the participant", func() bool { return r.heardByOther(660, 300) > 0.2 })
	people(r, 3)
	ended(t, s, 6*time.Second, CodeOthers)
}

func TestTheCountWhileLoading(t *testing.T) {
	for name, c := range map[string]struct {
		first, then int
		solo        bool
	}{
		"one, then two":        {1, 2, false},
		"unreadable, then two": {-1, 2, false},
		"unreadable, then one": {-1, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRoom(t)
			r.people, r.solo = c.first, c.solo
			came := make(chan time.Time, 1)
			go func() {
				for {
					r.mu.Lock()
					in := len(r.entered) > 0
					r.mu.Unlock()
					if in {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				time.Sleep(time.Second)
				came <- time.Now()
				people(r, c.then)
			}()
			s := enter(t, r, time.Minute)
			at := <-came
			if c.then == 2 {
				if st := s.State(); uncounted(st) != (State{Participants: 2}) {
					t.Fatalf("%+v", st)
				}
				gates(t, s, true, true)
				return
			}
			if d := aloneAt(t, s).Sub(at); d < 59*time.Second || d > 62*time.Second {
				t.Errorf("alone until %v after the count was there", d)
			}
		})
	}
}

func TestThePageClosesTheGatesForEveryOtherCount(t *testing.T) {
	bothStarts(t, checkPageGates)
}

func checkPageGates(t *testing.T, j *Joiner) {
	j.timing.poll = 3 * time.Second
	s := joined(t, newRoom(t), j)
	time.Sleep(200 * time.Millisecond)
	for _, shown := range []string{"成員（3 人）", "成員"} {
		gates(t, s, true, true)
		if err := s.eval(`new Promise(ok=>{const b=document.getElementById('people');window.was=b.textContent;b.textContent='`+shown+`';setTimeout(()=>ok(true),400)})`, nil); err != nil {
			t.Fatal(err)
		}
		shutWithin(t, s, 200*time.Millisecond)
		var opened bool
		if err := s.eval(fmt.Sprintf("__am.gates(98,99,%d)", s.shuts), &opened); err != nil || opened {
			t.Errorf("%s: the page opened its gates: %v %v", shown, opened, err)
		}
		if err := s.eval(`document.getElementById('people').textContent=was`, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if st := s.State(); st.Listen || st.Speak {
			t.Errorf("%s: opened by itself: %+v", shown, st)
		}
	}
}

func TestABrowserWithoutAReadableRecordIsClosedByItsOwnMark(t *testing.T) {
	_, s := aloneRoom(t, time.Minute)
	dir := s.j.cfg.Dir
	profile, pid := record(t, dir)
	if err := os.WriteFile(filepath.Join(dir, recordName), []byte(`{"pid":`), 0o600); err != nil {
		t.Fatal(err)
	}
	next := newJoiner(t)
	next.cfg.Dir = dir
	if err := next.Leave(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(profile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("profile: %v", err)
	}
	if _, command, err := processOf(pid); err != nil || strings.Contains(command, profile) {
		t.Errorf("browser still there: %q %v", command, err)
	}
	if err := os.Remove(filepath.Join(dir, recordName+".unreadable")); err != nil {
		t.Error(err)
	}
	ended(t, s, 5*time.Second, CodeBrowserGone)
}

func TestAWrongCountOfAFewMillisecondsClosesTheGates(t *testing.T) {
	_, s := aloneRoom(t, time.Minute, func(t *timing) { t.poll = 3 * time.Second })
	time.Sleep(200 * time.Millisecond)
	for name, change := range map[string][2]string{
		"new text node":                     {`b.textContent='成員（3 人）'`, `b.textContent='成員（2 人）'`},
		"changed text":                      {`b.firstChild.data='成員（3 人）'`, `b.firstChild.data='成員（2 人）'`},
		"label beside the right text":       {`b.setAttribute('aria-label','成員（3 人）')`, `b.removeAttribute('aria-label')`},
		"right label beside the wrong text": {`b.setAttribute('aria-label','成員（2 人）');b.textContent='成員（1 人）'`, `b.textContent='成員（2 人）';b.removeAttribute('aria-label')`},
		"two counts in one text":            {`b.textContent='成員（2 人） 成員（4 人）'`, `b.textContent='成員（2 人）'`},
	} {
		for range 3 {
			gates(t, s, true, true)
			if err := s.eval(`new Promise(ok=>{const b=document.getElementById('people');`+change[0]+`;setTimeout(()=>{`+change[1]+`;ok(true)},25)})`, nil); err != nil {
				t.Fatal(err)
			}
			waited := time.Now()
			for st := s.State(); st.Listen || st.Speak; st = s.State() {
				if time.Since(waited) > 200*time.Millisecond {
					t.Fatalf("%s: the gates stay open", name)
				}
				time.Sleep(time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	gates(t, s, true, true)
	if err := s.eval(`(()=>{const b=document.getElementById('people');b.setAttribute('aria-label','成員（2 人）');return true})()`, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if st := s.State(); !st.Listen || !st.Speak {
		t.Errorf("the same count in label and text closed the gates: %+v", st)
	}
}

func TestAnOpeningFromBeforeAWrongCountIsRefusedByThePage(t *testing.T) {
	_, s := aloneRoom(t, time.Minute, func(t *timing) { t.poll = 3 * time.Second })
	time.Sleep(200 * time.Millisecond)
	seen := s.State().Closings
	s.mu.Lock()
	shuts := s.shuts
	s.mu.Unlock()
	if err := s.eval(`new Promise(ok=>{const b=document.getElementById('people');b.textContent='成員（3 人）';setTimeout(()=>{b.textContent='成員（2 人）';ok(true)},25)})`, nil); err != nil {
		t.Fatal(err)
	}
	var open bool
	if err := s.eval(fmt.Sprintf("__am.gates(7,7,%d)", shuts), &open); err != nil || open {
		t.Error("the page opened", open, err)
	}
	waitFor(t, time.Second, "the closing is told", func() bool { return s.State().Closings != seen })
	if err := s.SetGates(context.Background(), true, true, seen); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	gates(t, s, true, true)
}

func TestABusyPageIsCountedAtMostOncePerFrame(t *testing.T) {
	_, s := aloneRoom(t, time.Minute, func(t *timing) { t.poll = 3 * time.Second })
	var got struct{ Looks, Changes, Took int }
	if err := s.eval(`new Promise(ok=>{const b=document.getElementById('people'),was=b.getClientRects,d=document.body.appendChild(document.createElement('div')),at=performance.now();let looks=0,changes=0;
b.getClientRects=function(){looks++;return was.call(this)};
const go=()=>{for(let i=0;i<5;i++){changes++;d.textContent=changes}
if(performance.now()-at<500)setTimeout(go,1);else{delete b.getClientRects;d.remove();ok({looks,changes,took:Math.round(performance.now()-at)})}};go()})`, &got); err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", got)
	if limit := got.Took*60/1000 + 12; got.Changes < 200 || got.Looks < 5 || got.Looks > limit {
		t.Errorf("%+v, want at most %d looks", got, limit)
	}
}
