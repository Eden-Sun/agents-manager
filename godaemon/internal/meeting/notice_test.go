package meeting

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type inbox struct {
	mu      sync.Mutex
	turns   map[string]NoticeState
	got     []string
	queued  []string
	busy    bool
	stopped bool
	deleted bool
	sends   int
	locked  bool
	answer  bool
	looks   int
	taken   bool
	slow    time.Duration
}

func (b *inbox) Send(ctx context.Context, bot, text, id string) error {
	b.mu.Lock()
	slow := b.slow
	b.mu.Unlock()
	if slow > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(slow):
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sends++
	switch {
	case b.stopped:
		return errors.New("bot has no active run")
	case b.busy && (b.taken || len(b.queued) > 0):
		return errors.New("queue_slot_taken")
	case b.busy:
		b.turns[id] = NoticeWaiting
		b.queued = append(b.queued, text)
		return nil
	}
	b.turns[id] = NoticeArrived
	b.got = append(b.got, text)
	return nil
}

func (b *inbox) State(_ context.Context, _, id string) (NoticeState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.turns[id], nil
}

func (b *inbox) Withdraw(_ context.Context, _, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.locked || b.turns[id] != NoticeWaiting {
		return errors.New("not waiting")
	}
	b.turns[id], b.queued = NoticeLost, nil
	return nil
}

func (b *inbox) Running(context.Context, string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.stopped
}

func (b *inbox) Answering(context.Context, string, string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.looks++
	return b.answer
}

func (b *inbox) Gone(context.Context, string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deleted
}

func (b *inbox) set(edit func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	edit()
}

func (b *inbox) idle() {
	b.set(func() {
		for id, st := range b.turns {
			if st == NoticeWaiting {
				b.turns[id] = NoticeArrived
			}
		}
		b.got = append(b.got, b.queued...)
		b.busy, b.taken, b.queued = false, false, nil
	})
}

func (b *inbox) read() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, text := range b.got {
		switch {
		case text == endNotice:
			out = append(out, "end")
		case strings.HasPrefix(text, "[Meeting notice"):
			out = append(out, "start")
		}
	}
	return out
}

func noticed(t *testing.T, edit func(*inbox)) (*Service, *fake, *inbox) {
	t.Helper()
	s, f := setup(t)
	b := &inbox{turns: map[string]NoticeState{}}
	if edit != nil {
		edit(b)
	}
	s.cfg.Notices = b
	s.notices = newCourier(b, s.noticePath())
	t.Cleanup(s.notices.stop)
	s.cfg.Working = func(context.Context, string) bool { b.mu.Lock(); defer b.mu.Unlock(); return b.busy }
	return s, f, b
}

func want(t *testing.T, b *inbox, notices ...string) {
	t.Helper()
	synctest.Wait()
	if got := b.read(); !slices.Equal(got, notices) {
		t.Errorf("the bot got %q, want %q", got, notices)
	}
}

func TestTheStartNoticeArrivesBeforeTheDialWithTheRoleName(t *testing.T) {
	for _, role := range []struct{ id, name string }{{"a", defaultName}, {"b", defaultNameB}} {
		synctest.Test(t, func(t *testing.T) {
			s, f, b := noticed(t, nil)
			if _, err := s.start(t.Context(), "bot", testLink, marker, "", role.id); err != nil {
				t.Fatal(err)
			}
			advance(time.Second)
			want(t, b, "start")
			if b.got[0] != fmt.Sprintf(startNotice, role.name) || f.dialled != "bot "+role.name {
				t.Error(b.got, f.dialled)
			}
			s.Leave()
			advance(time.Minute)
			want(t, b, "start", "end")
		})
	}
}

type watched struct {
	*inbox
	seen func(text string)
}

func (w watched) Send(ctx context.Context, bot, text, id string) error {
	w.seen(text)
	return w.inbox.Send(ctx, bot, text, id)
}

func TestTheEndNoticeGoesAfterTheMeetingHasEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, nil)
		var at []string
		s.notices.to = watched{b, func(text string) {
			if text == endNotice {
				at = append(at, s.Current().State)
			}
		}}
		start(t, s)
		advance(time.Second)
		s.Leave()
		advance(time.Minute)
		if !slices.Equal(at, []string{Ended}) {
			t.Error(at)
		}
	})
}

func TestTheDialWaitsAtMostFiveSecondsForTheNotice(t *testing.T) {
	for name, edit := range map[string]func(*inbox){
		"a slow delivery": func(b *inbox) { b.slow = time.Hour },
		"a stopped bot":   func(b *inbox) { b.stopped = true },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f, _ := noticed(t, edit)
				dialled := make(chan time.Time, 1)
				s.cfg.Phone = timed{f, dialled}
				began := time.Now()
				if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
					t.Fatal(err)
				}
				if waited := (<-dialled).Sub(began); waited != noticeWait {
					t.Error("dialled after", waited)
				}
				advance(time.Second)
				s.Leave()
				advance(time.Minute)
			})
		})
	}
}

type timed struct {
	Phone
	at chan time.Time
}

func (p timed) Dial(ctx context.Context, slot *voicecall.MeetingReservation, bot, name, style string) (Call, error) {
	p.at <- time.Now()
	return p.Phone.Dial(ctx, slot, bot, name, style)
}

func TestABusyBotIsDialledAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, b := noticed(t, func(b *inbox) { b.busy = true })
		start(t, s)
		if f.dialled == "" {
			t.Error("not dialled")
		}
		s.Leave()
		advance(time.Hour)
		want(t, b)
		if len(b.queued) != 0 {
			t.Error("the start notice stayed queued after the meeting")
		}
	})
}

func TestLeavingDuringTheNoticeDoesNotWaitForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, _ := noticed(t, func(b *inbox) { b.slow = time.Hour })
		if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		s.Leave()
		synctest.Wait()
		if s.Current().State != Ended || f.dialled != "" {
			t.Error(s.Current(), f.dialled)
		}
		advance(time.Hour)
	})
}

func TestTheStartNoticeWaitsForATakenSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, func(b *inbox) { b.busy, b.taken = true, true })
		start(t, s)
		advance(time.Minute)
		want(t, b)
		b.set(func() { b.taken = false })
		advance(time.Minute)
		b.idle()
		want(t, b, "start")
		s.Leave()
		advance(time.Minute)
		want(t, b, "start", "end")
	})
}

func TestAnOwedEndNoticeIsRetriedUntilDelivered(t *testing.T) {
	for name, block := range map[string]func(*inbox){
		"a taken slot":  func(b *inbox) { b.busy, b.taken = true, true },
		"a stopped bot": func(b *inbox) { b.stopped = true },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, b := noticed(t, nil)
				start(t, s)
				advance(time.Second)
				b.set(func() { block(b) })
				s.Leave()
				advance(6 * time.Hour)
				want(t, b, "start")
				b.set(func() { b.stopped, b.taken, b.busy = false, false, false })
				advance(time.Minute)
				want(t, b, "start", "end")
				advance(time.Hour)
				want(t, b, "start", "end")
			})
		})
	}
}

func TestAQueuedNoticeThatIsDroppedIsSentAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, nil)
		start(t, s)
		advance(time.Second)
		b.set(func() { b.busy = true })
		s.Leave()
		advance(time.Second)
		b.set(func() {
			for id, st := range b.turns {
				if st == NoticeWaiting {
					b.turns[id] = NoticeLost
				}
			}
			b.queued, b.busy = nil, false
		})
		advance(time.Hour)
		want(t, b, "start", "end")
	})
}

func TestADeletedBotIsOwedNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, nil)
		start(t, s)
		advance(time.Second)
		b.set(func() { b.stopped = true })
		s.Leave()
		advance(time.Minute)
		b.set(func() { b.deleted = true })
		advance(time.Hour)
		if len(s.notices.owed) != 0 {
			t.Error(s.notices.owed)
		}
		want(t, b, "start")
	})
}

func TestARestartSendsTheOwedEndNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, nil)
		start(t, s)
		advance(time.Second)
		b.set(func() { b.stopped = true })
		if err := s.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		next, err := New(t.Context(), s.cfg)
		if err != nil {
			t.Fatal(err)
		}
		advance(time.Hour)
		b.set(func() { b.stopped = false })
		advance(time.Minute)
		want(t, b, "start", "end")
		next.notices.stop()
	})
}

func TestANewMeetingWithdrawsTheEndNoticeStillQueued(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, nil)
		start(t, s)
		advance(time.Second)
		b.set(func() { b.busy = true })
		s.Leave()
		advance(time.Second)
		start(t, s)
		advance(time.Second)
		b.idle()
		want(t, b, "start", "start")
		s.Leave()
		advance(time.Minute)
		want(t, b, "start", "start", "end")
	})
}

func TestARedialAndAnotherBotGetNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, b := noticed(t, nil)
		if _, err := s.Start(t.Context(), "other", testLink, marker); err == nil {
			t.Fatal("started")
		}
		want(t, b)
		start(t, s)
		f.redials <- true
		f.redials <- false
		advance(time.Second)
		want(t, b, "start")
		s.Leave()
		advance(time.Minute)
	})
}

func TestABotThatStaysStoppedIsNotSentToAndWarnedAboutOnce(t *testing.T) {
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, nil)
		start(t, s)
		advance(time.Second)
		b.set(func() { b.stopped, b.sends = true, 0 })
		s.Leave()
		advance(24 * time.Hour)
		if n := strings.Count(out.String(), "was not delivered"); b.sends != 0 || n != 1 {
			t.Errorf("%d sends, %d warnings in a day", b.sends, n)
		}
		b.set(func() { b.stopped = false })
		advance(time.Minute)
		want(t, b, "start", "end")
	})
}

func TestAStartStillQueuedFromTheMeetingBeforeIsNeverLeftWithoutAnEnd(t *testing.T) {
	for name, arrives := range map[string]bool{"it arrives": true, "it is withdrawn": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, b := noticed(t, func(b *inbox) { b.busy, b.locked = true, true })
				for range 2 {
					start(t, s)
					advance(time.Second)
					s.Leave()
					advance(time.Second)
				}
				if arrives {
					b.idle()
					advance(2 * time.Minute)
					want(t, b, "start", "end")
					return
				}
				b.set(func() { b.locked = false })
				advance(2 * time.Minute)
				b.idle()
				advance(2 * time.Minute)
				want(t, b)
				if len(s.notices.owed) != 0 {
					t.Error(s.notices.owed)
				}
			})
		})
	}
}

func hushed(t *testing.T, mode string, play func(say func(byte, time.Duration) int, f *fake, b *inbox)) {
	synctest.Test(t, func(t *testing.T) {
		s, f, b := noticed(t, func(b *inbox) { b.busy = true })
		start(t, s)
		if _, err := s.press(true, mode); err != nil {
			t.Fatal(err)
		}
		say := func(mark byte, d time.Duration) (heard int) {
			for range d / (20 * time.Millisecond) {
				time.Sleep(20 * time.Millisecond)
				in := Frame{}
				if mark != 0 {
					in[0], in[1] = mark, 1
				}
				f.call.in <- in
				if out := <-f.out; out[1] != 0 {
					heard++
				}
			}
			return heard
		}
		f.captions <- Caption{Who: "user", Text: "先看這裡"}
		say(0, time.Second)
		play(say, f, b)
		s.Leave()
		advance(time.Minute)
	})
}

func notice(b *inbox, on bool) {
	b.set(func() { b.answer = on })
}

func TestAnAnswerInProgressGoesOnWhenANoticeTurnStarts(t *testing.T) {
	hushed(t, SpeakCalled, func(say func(byte, time.Duration) int, f *fake, b *inbox) {
		f.captions <- Caption{Who: "user", Text: "弱雞"}
		first := say(1, time.Second)
		notice(b, true)
		first += say(1, time.Second)
		rest := say(0, 700*time.Millisecond) + say(2, time.Second) + say(0, 700*time.Millisecond)
		if first+rest != 150 {
			t.Errorf("heard %d of the first part and %d after the pause, want 150 in all", first, rest)
		}
		notice(b, false)
	})
}

func TestACallDuringANoticeTurnIsKeptForTheAnswerAfterIt(t *testing.T) {
	hushed(t, SpeakCalled, func(say func(byte, time.Duration) int, f *fake, b *inbox) {
		notice(b, true)
		say(0, time.Second)
		f.captions <- Caption{Who: "user", Text: "弱雞你說"}
		say(0, 500*time.Millisecond)
		during := say(1, time.Second) + say(0, time.Second)
		notice(b, false)
		tail := say(2, time.Second) + say(0, 3*time.Second)
		if after := say(3, time.Second) + say(0, 2*time.Second); during != 0 || tail != 0 || after != 50 {
			t.Errorf("heard %d during, %d just after, %d later", during, tail, after)
		}
	})
}

func TestAMutedReplyStaysMutedPastTheWindowOverShortPauses(t *testing.T) {
	hushed(t, SpeakCalled, func(say func(byte, time.Duration) int, f *fake, b *inbox) {
		notice(b, true)
		say(0, time.Second)
		f.captions <- Caption{Who: "user", Text: "弱雞你說"}
		say(0, 500*time.Millisecond)
		notice(b, false)
		say(0, 2*time.Second)
		first := say(1, 2*time.Second)
		second := say(0, 400*time.Millisecond) + say(2, time.Second)
		third := say(0, 400*time.Millisecond) + say(3, time.Second)
		if after := say(0, 1500*time.Millisecond) + say(4, time.Second) + say(0, 2*time.Second); first != 0 || second != 0 || third != 0 || after != 50 {
			t.Errorf("heard %d, %d and %d of the reply, %d of the answer", first, second, third, after)
		}
	})
}

func TestFreeModeSpeaksThroughANoticeTurn(t *testing.T) {
	hushed(t, SpeakFree, func(say func(byte, time.Duration) int, _ *fake, b *inbox) {
		notice(b, true)
		say(0, time.Second)
		if n := say(1, time.Second) + say(0, time.Second); n != 50 {
			t.Error(n)
		}
		notice(b, false)
	})
}

func TestTheNoticeTurnIsNotLookedForAllMeetingLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, b := noticed(t, nil)
		start(t, s)
		advance(10 * time.Second)
		b.set(func() { b.looks = 0 })
		advance(time.Minute)
		if b.looks != 0 {
			t.Error(b.looks, "looks")
		}
		s.Leave()
		advance(time.Minute)
	})
}
