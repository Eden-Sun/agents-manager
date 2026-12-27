package voicecall

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const silent = "∷ " + silenceText

type redialRig struct {
	t    *testing.T
	b    *fakeBots
	s    *Service
	a    *fakeAudio
	slot *MeetingReservation
	c    *Call
	l    *Link
}

func newRedialRig(t *testing.T, change ...func(*Timing)) *redialRig {
	t.Helper()
	r := &redialRig{t: t, b: newBots()}
	r.s, r.a = newService(r.b)
	r.s.Bots = guestRegistry{r.b}
	r.s.Timing.Redial = 20 * time.Millisecond
	for _, edit := range change {
		edit(&r.s.Timing)
	}
	slot, ok := r.s.ReserveMeeting()
	if !ok {
		t.Fatal("busy")
	}
	r.slot = slot
	t.Cleanup(slot.Release)
	c, l, no := r.s.Start(t.Context(), "guest-1")
	if no != nil {
		t.Fatal(no)
	}
	r.c, r.l = c, l
	t.Cleanup(func() { c.End(EndHangup, ""); <-c.done })
	waitState(t, l, listening)
	return r
}

func (r *redialRig) silence(next func(b *fakeBots)) {
	r.b.set(func(b *fakeBots) {
		if next != nil {
			b.onEnter = next
		}
		b.line = silent
	})
	r.a.dev.set(true)
}

func (d *fakeDevice) set(unused bool) { d.mu.Lock(); defer d.mu.Unlock(); d.unused = unused }

func (d *fakeDevice) isClosed() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.closed }

func (r *redialRig) waitNotice() { r.t.Helper(); r.wait(NoticeRedial) }

func (r *redialRig) wait(code string) {
	r.t.Helper()
	limit := time.After(3 * time.Second)
	for {
		select {
		case e := <-r.l.Events:
			if n, ok := e.(Notice); ok && n.Code == code {
				return
			}
		case <-r.l.Closed:
			r.t.Fatalf("ended: %+v", r.l.Final())
		case <-limit:
			r.t.Fatal("no new dialling")
		}
	}
}

func (r *redialRig) enters() (n int) {
	for _, k := range r.b.sent() {
		if k == "Enter" {
			n++
		}
	}
	return n
}

func (r *redialRig) until(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatal(what)
		}
	}
}

func TestAGuestIsDialledAgainAfterEverySilentEnd(t *testing.T) {
	r := newRedialRig(t)
	dev := r.a.dev
	for n := range 2 {
		r.silence(func(b *fakeBots) { b.line = "… Call · connecting…" })
		r.waitNotice()
		loud := make([]byte, FrameBytes)
		loud[0], loud[1] = 1, 1
		before := dev.loudCount()
		r.until("not dialled", func() bool { return r.enters() == n+2 })
		for range 5 {
			if !r.c.Mic(r.l, loud, time.Now()) {
				t.Fatal("the meeting's sound was refused")
			}
			if f, ok := r.c.Speaker(); ok && f[0] != 0 {
				t.Error("sound passed while dialling")
			}
			time.Sleep(frameTime)
		}
		if dev.loudCount() != before {
			t.Error("the microphone was open while dialling")
		}
		dev.set(false)
		r.b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
		r.wait(NoticeRedialed)
		r.until("the microphone stays closed", func() bool {
			r.c.Mic(r.l, loud, time.Now())
			return dev.loudCount() > before
		})
		r.until("the speaker stays closed", func() bool { f, ok := r.c.Speaker(); return ok && f[0] == 7 })
	}
	if r.a.dev != dev || dev.isClosed() {
		t.Error("the audio was opened again")
	}
	if got := r.b.sent(); !slices.Equal(got, []string{"Enter", "Enter", "Enter"}) {
		t.Errorf("keys %v", got)
	}
}

func TestOnlyALongSilenceOfAGuestIsDialledAgain(t *testing.T) {
	r := newRedialRig(t)
	r.b.set(func(b *fakeBots) { b.line = "∷ Call ended because the conversation got too long." })
	r.a.dev.set(true)
	if end := waitEnd(t, r.l); end.Reason != EndCallLost || r.enters() != 1 {
		t.Errorf("%+v, dialled %d times", end, r.enters())
	}
	r = newRedialRig(t, func(at *Timing) { at.Lasting = time.Hour })
	r.silence(nil)
	if end := waitEnd(t, r.l); end.Reason != EndCallLost || r.enters() != 1 {
		t.Errorf("too early: %+v, dialled %d times", end, r.enters())
	}
	b := newBots()
	_, a, _, l := begin(t, b)
	b.set(func(b *fakeBots) { b.line = silent })
	a.dev.set(true)
	if end := waitEnd(t, l); end != NewEnded(EndCallLost, silenceText) || len(b.sent()) != 1 {
		t.Errorf("a phone call: %+v %v", end, b.sent())
	}
}

func TestDiallingAgainIsTriedThreeTimes(t *testing.T) {
	for good := 1; good <= 4; good++ {
		r := newRedialRig(t, func(at *Timing) { at.Start = 30 * time.Millisecond })
		tries := 0
		at := []time.Time{}
		r.silence(func(b *fakeBots) {
			tries++
			at = append(at, time.Now())
			if tries == good {
				b.line = "✔ Call · listening"
				r.a.dev.set(false)
			}
		})
		r.waitNotice()
		if good <= redialTries {
			waitState(t, r.l, listening)
			continue
		}
		end := waitEnd(t, r.l)
		<-r.c.done
		if end.Reason != EndCallLost || tries != redialTries || !r.a.dev.isClosed() {
			t.Errorf("%+v after %d tries", end, tries)
		}
		if first, second := at[1].Sub(at[0]), at[2].Sub(at[1]); first < 50*time.Millisecond || second < 70*time.Millisecond {
			t.Errorf("pauses %v %v", first, second)
		}
	}
}

func TestLeavingStopsTheDiallingAtOnceAndLeavesNoCall(t *testing.T) {
	stops := map[string]func(*redialRig){
		EndHangup:   func(r *redialRig) { r.s.HangUp("guest-1") },
		EndDaemon:   func(r *redialRig) { r.s.Shutdown(3 * time.Second) },
		EndMacInput: func(r *redialRig) { r.c.End(EndMacInput, "") },
	}
	for reason, stop := range stops {
		for name, ring := range map[string]string{"connecting": "… Call · connecting…", "between two tries": ""} {
			t.Run(reason+" "+name, func(t *testing.T) {
				r := newRedialRig(t, func(at *Timing) {
					if at.Start = time.Hour; ring == "" {
						at.Start, at.Redial = 50*time.Millisecond, time.Hour
					}
				})
				r.silence(func(b *fakeBots) { b.line = ring })
				r.waitNotice()
				r.until("not dialled", func() bool { return r.enters() == 2 })
				if ring == "" {
					time.Sleep(200 * time.Millisecond)
				}
				at := time.Now()
				stop(r)
				end := waitEnd(t, r.l)
				if end.Reason != reason || time.Since(at) > time.Second {
					t.Errorf("%+v after %v", end, time.Since(at))
				}
				<-r.c.done
				if r.b.shown() || !r.a.dev.isClosed() || r.enters() != 2 {
					t.Errorf("left behind: call %v, device closed %v, dialled %d times", r.b.shown(), r.a.dev.isClosed(), r.enters())
				}
			})
		}
	}
}

func TestAPhoneCallIsRefusedWhileTheGuestIsDialledAgain(t *testing.T) {
	r := newRedialRig(t, func(at *Timing) { at.Start = time.Hour })
	refused := func(when string) {
		t.Helper()
		if c, _, no := r.s.Start(t.Context(), "b1"); c != nil || no == nil || no.Reason != RefuseBusy {
			t.Errorf("%s: %+v", when, no)
		}
	}
	refused("before")
	r.silence(func(b *fakeBots) { b.line = "… Call · connecting…" })
	r.waitNotice()
	r.until("not dialled", func() bool { return r.enters() == 2 })
	refused("while dialling")
	r.a.dev.set(false)
	r.b.set(func(b *fakeBots) { b.line = "✔ Call · listening" })
	r.wait(NoticeRedialed)
	refused("after")
	if got := r.b.sent(); !slices.Equal(got, []string{"Enter", "Enter"}) || r.a.dev.isClosed() {
		t.Errorf("the guest's call was touched: %v", got)
	}
}

const goodbye = "∷ " + goodbyeText

func (r *redialRig) goodbye() {
	r.b.set(func(b *fakeBots) { b.line = goodbye })
	r.a.dev.set(true)
}

func TestAGuestIsDialledAgainAfterAGoodbyeButNotInALoop(t *testing.T) {
	const lasting = 200 * time.Millisecond
	r := newRedialRig(t, func(at *Timing) { at.Lasting = lasting })
	r.b.set(func(b *fakeBots) {
		b.onEnter = func(b *fakeBots) { b.line = "✔ Call · listening"; r.a.dev.set(false) }
	})
	for range 2 {
		time.Sleep(lasting + 50*time.Millisecond)
		r.goodbye()
		r.wait(NoticeRedialed)
	}
	r.goodbye()
	if end := waitEnd(t, r.l); end != NewEnded(EndCallLost, goodbyeText) || r.enters() != 3 {
		t.Errorf("%+v, dialled %d times", end, r.enters())
	}
}

func TestOtherEndsAreNoGoodbye(t *testing.T) {
	for _, text := range []string{"Call ended. Network lost.", "Call ended. The microphone or speaker is gone.", "Claude's safeguards ended the call. Run /voice call to start a new one.", ""} {
		r := newRedialRig(t)
		r.b.set(func(b *fakeBots) {
			if b.line = ""; text != "" {
				b.line = "∷ " + text
			}
		})
		r.a.dev.set(true)
		if end := waitEnd(t, r.l); end.Reason != EndCallLost || r.enters() != 1 {
			t.Errorf("%q: %+v, dialled %d times", text, end, r.enters())
		}
	}
	b := newBots()
	_, a, _, l := begin(t, b)
	b.set(func(b *fakeBots) { b.line = goodbye })
	a.dev.set(true)
	if end := waitEnd(t, l); end != NewEnded(EndCallLost, goodbyeText) || len(b.sent()) != 1 {
		t.Errorf("a phone call: %+v %v", end, b.sent())
	}
}

func TestAHangUpBesideAGoodbyeIsNotDialledAgain(t *testing.T) {
	for reason, stop := range map[string]func(*redialRig){
		EndHangup: func(r *redialRig) { r.s.HangUp("guest-1") },
		EndDaemon: func(r *redialRig) { go r.s.Shutdown(3 * time.Second) },
	} {
		for _, order := range []string{"before", "together", "after"} {
			t.Run(reason+" "+order, func(t *testing.T) {
				r := newRedialRig(t, func(at *Timing) { at.Redial = time.Second })
				switch order {
				case "before":
					stop(r)
					r.goodbye()
				case "together":
					r.goodbye()
					stop(r)
				case "after":
					r.goodbye()
					r.waitNotice()
					time.Sleep(100 * time.Millisecond)
					stop(r)
				}
				end := waitEnd(t, r.l)
				<-r.c.done
				if end.Reason != reason || r.enters() != 1 {
					t.Errorf("%+v, dialled %d times", end, r.enters())
				}
			})
		}
	}
}

func TestAnOldEndOnTheScreenIsNotTheReasonOfALaterOne(t *testing.T) {
	const again = "\n❯ /voice call\n  ⎿  Started a call with Claude.\n  "
	for _, old := range []string{silent, goodbye} {
		for text, dials := range map[string]int{"": 2, "∷ Call ended. Network lost.": 2, silent: 3, goodbye: 3} {
			r := newRedialRig(t)
			r.b.set(func(b *fakeBots) {
				b.onEnter = func(b *fakeBots) { b.line = old + again + "✔ Call · listening"; r.a.dev.set(false) }
				b.line = old
			})
			r.a.dev.set(true)
			r.wait(NoticeRedialed)
			r.b.set(func(b *fakeBots) { b.line = old + again + text })
			r.a.dev.set(true)
			if dials == 3 {
				r.wait(NoticeRedialed)
			} else if end := waitEnd(t, r.l); end != NewEnded(EndCallLost, strings.TrimPrefix(text, "∷ ")) {
				t.Errorf("%q after %q: %+v", text, old, end)
			}
			if r.enters() != dials {
				t.Errorf("%q after %q: dialled %d times, want %d", text, old, r.enters(), dials)
			}
		}
	}
}
