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

func TestOnlyAMeetingGuestOutlastsAPhoneCall(t *testing.T) {
	s := &Service{Bots: guestRegistry{newBots()}, Timing: DefaultTiming()}
	if phone, guest := s.limit("b1"), s.limit("guest-1"); phone != 30*time.Minute || guest <= 4*time.Hour {
		t.Error(phone, guest)
	}
}
