package voicecall

import (
	"slices"
	"testing"
	"time"
)

func TestMeetingAndCallExcludeEachOther(t *testing.T) {
	s, _, c, l := begin(t, newBots())
	if _, ok := s.ReserveMeeting(); ok {
		t.Fatal("reserved during call")
	}
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
	<-c.done
	slot, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("slot still busy")
	}
	slot.Release()
	next, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("slot not released")
	}
	slot.Release()
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseBusy {
		t.Fatal("call acquired meeting slot")
	}
	next.Release()
	c, l, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
}

func TestOnlyAMeetingsCallHasNoLimit(t *testing.T) {
	s, _ := newService(newBots())
	s.Timing.Limit, s.Timing.Warn = 300*time.Millisecond, 200*time.Millisecond
	_, l, no := s.Start(t.Context(), "b1")
	if no != nil {
		t.Fatal(no)
	}
	if end := waitEnd(t, l); end.Reason != EndTimeout {
		t.Fatal(end)
	}
	waitFree(t, s)
	slot, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("busy")
	}
	defer slot.Release()
	c, l, no := slot.Start(t.Context(), "b1", MeetingCall{})
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	select {
	case <-l.Closed:
		t.Fatalf("the meeting's call ended: %+v", l.Final())
	case <-time.After(time.Second):
	}
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
}

func waitFree(t *testing.T, s *Service) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if _, live := s.ActiveCall(); !live {
			return
		}
	}
	t.Fatal("the call stays open")
}

func TestAReservationCarriesOneCallAndKeepsPhonesOut(t *testing.T) {
	s, _ := newService(newBots())
	slot, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("busy")
	}
	c, l, no := slot.Start(t.Context(), "b1", MeetingCall{})
	if no != nil {
		t.Fatal(no)
	}
	waitState(t, l, listening)
	c.EndFrom(l, EndHangup)
	waitEnd(t, l)
	<-c.done
	if _, _, no := slot.Start(t.Context(), "b1", MeetingCall{}); no == nil || no.Reason != RefuseBusy {
		t.Fatal("a second call in one meeting")
	}
	if _, _, no := s.Start(t.Context(), "b1"); no == nil || no.Reason != RefuseBusy {
		t.Fatal("a phone call during the meeting")
	}
	slot.Release()
	if _, _, no := slot.Start(t.Context(), "b1", MeetingCall{}); no == nil {
		t.Fatal("a released reservation still dials")
	}
}

type introTalk struct {
	fakeTalk
	at chan time.Duration
}

func (i *introTalk) Introduced(_ string, from, to time.Time) { i.at <- to.Sub(from) }

func TestTheNameIsSpokenBeforeTheMeetingIsHeardAndAgainAfterARedial(t *testing.T) {
	b := newBots()
	s, a := newService(b)
	talk := &introTalk{at: make(chan time.Duration, 4)}
	s.Talk, s.Timing.Redial = talk, 20*time.Millisecond
	slot, _ := s.ReserveMeeting()
	defer slot.Release()
	loud := make([]byte, FrameBytes)
	loud[0], loud[1] = 1, 1
	c, l, no := slot.Start(t.Context(), "b1", MeetingCall{Intro: func() [][]byte { return [][]byte{loud, loud, loud, loud, loud} }})
	if no != nil {
		t.Fatal(no)
	}
	r := &redialRig{t: t, b: b, s: s, a: a, slot: slot, c: c, l: l}
	defer func() { c.End(EndHangup, ""); <-c.done }()
	for n, code := range []string{NoticeReady, NoticeRedialed} {
		for {
			var done bool
			select {
			case <-talk.at:
				done = true
			case <-l.Closed:
				t.Fatalf("ended: %+v", l.Final())
			case <-time.After(time.Millisecond):
			}
			if f, ok := c.Speaker(); ok && f[0] != 0 {
				t.Fatal("Claude was heard before the introduction was over")
			}
			if done {
				break
			}
		}
		r.wait(code)
		if got := a.dev.loudCount(); got != 5*(n+1) {
			t.Fatalf("%d loud frames after introduction %d", got, n+1)
		}
		if n == 0 {
			r.silence(func(b *fakeBots) { a.dev.set(false); b.line = "✔ Call · listening" })
			r.wait(NoticeRedial)
		}
	}
}

func TestSpokenLinesAreReadFromTheScreenOnce(t *testing.T) {
	const page = "● 回覆 User (voice): 不是\n  User (voice): 也不是\n\nUser (voice): 弱鸡，\n请离开会议。\n\nClaude (voice): Good\nbye.\n\n────\n❯ User (voice): x\n"
	u := func(t string) Said { return Said{Who: WhoUser, Text: t} }
	c := func(t string) Said { return Said{Who: WhoClaude, Text: t} }
	if got := readTalk(page); !slices.Equal(got, []Said{u("弱鸡，请离开会议。"), c("Good bye.")}) {
		t.Fatalf("%+v", got)
	}
	var h heardTalk
	for i, step := range []struct{ shown, want []Said }{
		{[]Said{u("一")}, []Said{u("一")}},
		{[]Said{u("一")}, nil},
		{[]Said{u("一"), u("一")}, []Said{u("一")}},
		{nil, nil},
		{[]Said{u("一"), u("一"), c("二")}, []Said{c("二")}},
		{[]Said{u("一")}, nil},
		{[]Said{u("一"), c("二三"), u("四")}, []Said{u("四")}},
		{[]Said{u("四"), u("五")}, []Said{u("五")}},
		{[]Said{u("一"), u("一"), c("二三"), u("四"), c("六")}, []Said{c("六")}},
		{[]Said{u("五"), c("六"), u("四")}, nil},
		{[]Said{u("五"), c("七"), c("六")}, []Said{c("七")}},
		{[]Said{u("八"), u("九")}, []Said{u("八"), u("九")}},
		{[]Said{u("九"), u("一")}, []Said{u("一")}},
		{[]Said{u("九"), u("一"), u("九")}, []Said{u("九")}},
	} {
		if fresh := h.next(step.shown); !slices.Equal(fresh, step.want) {
			t.Fatalf("step %d: %+v", i, fresh)
		}
	}
}

func TestAMeetingIsPossibleAfterACallThatDidNotEndCleanly(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	s.doubt(Owner{BotID: "b1", RunID: "r1"})
	slot, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("an unsettled call blocks every meeting")
	}
	defer slot.Release()
	if !s.Settle(t.Context()) {
		t.Fatal("not settled")
	}
	s.mu.Lock()
	left := s.unsure
	s.mu.Unlock()
	if left != nil {
		t.Error(left)
	}
}
