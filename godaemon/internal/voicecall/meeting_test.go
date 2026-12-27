package voicecall

import (
	"context"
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

type guestRegistry struct{ Bots }

func (guestRegistry) IsMeetingGuest(id string) bool { return id == "guest-1" }

func TestOnlyAMeetingGuestsCallHasNoLimit(t *testing.T) {
	for _, reserved := range []bool{true, false} {
		s, _ := newService(newBots())
		s.Bots = guestRegistry{s.Bots}
		s.Timing.Limit, s.Timing.Warn = 300*time.Millisecond, 200*time.Millisecond
		_, l, no := s.Start(t.Context(), "b1")
		if no != nil {
			t.Fatal(no)
		}
		if end := waitEnd(t, l); end.Reason != EndTimeout {
			t.Fatal(end)
		}
		waitFree(t, s)
		if reserved {
			slot, ok := s.ReserveMeeting()
			if !ok {
				t.Fatal("busy")
			}
			defer slot.Release()
		}
		c, l, no := s.Start(t.Context(), "guest-1")
		if no != nil {
			t.Fatal(no)
		}
		waitState(t, l, listening)
		select {
		case <-l.Closed:
			t.Fatalf("the guest's call ended: %+v", l.Final())
		case <-time.After(time.Second):
		}
		c.EndFrom(l, EndHangup)
		waitEnd(t, l)
	}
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

type hostAudio struct{ Audio }

func (hostAudio) HostOf(_ context.Context, id string) (string, error) { return id, nil }

func TestReservationAdmitsOnlyRegisteredGuestOnceAndScopesCleanup(t *testing.T) {
	s, a := newService(newBots())
	s.Bots = guestRegistry{s.Bots}
	s.Audio = hostAudio{a}
	slot, ok := s.ReserveMeeting()
	if !ok {
		t.Fatal("busy")
	}
	defer slot.Release()
	check := func(id string, want bool) {
		t.Helper()
		c, l, no := s.Start(t.Context(), id)
		if !want {
			if no == nil || no.Reason != RefuseBusy {
				t.Fatalf("admitted %s", id)
			}
			return
		}
		if no != nil {
			t.Fatal(no)
		}
		waitState(t, l, listening)
		c.EndFrom(l, EndHangup)
		waitEnd(t, l)
		<-c.done
	}
	check("guest-2", false)
	check("guest-1", true)
	check("guest-1", false)
	slot.Cleanup("home")
	check("home", false)
	check("away", true)
	slot.Release()
	check("home", true)
}

func TestAMeetingIsPossibleAfterACallThatDidNotEndCleanly(t *testing.T) {
	b := newBots()
	s, a := newService(b)
	s.Bots = guestRegistry{s.Bots}
	s.Audio = hostAudio{a}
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
