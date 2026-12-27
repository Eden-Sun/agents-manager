//go:build unix

package meetingguest

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type lateGuest struct{ s *Service }

func (l lateGuest) of(id string) voicecall.Bots { return l.s.Get(id) }

func (l lateGuest) Bot(ctx context.Context, id string) (voicecall.Bot, error) {
	if l.s.Get(id) == nil {
		return voicecall.Bot{}, nil
	}
	return l.of(id).Bot(ctx, id)
}

func (l lateGuest) Lock(ctx context.Context, id string) (func(), error) {
	if l.s.Get(id) == nil {
		return nil, voicecall.ErrOtherRun
	}
	return l.of(id).Lock(ctx, id)
}

func (l lateGuest) Process(ctx context.Context, id, run string) (voicecall.Process, error) {
	return l.of(id).Process(ctx, id, run)
}

func (l lateGuest) Composer(ctx context.Context, id, run string) (string, error) {
	return l.of(id).Composer(ctx, id, run)
}

func (l lateGuest) Screen(ctx context.Context, id, run string) (string, error) {
	return l.of(id).Screen(ctx, id, run)
}

func (l lateGuest) SendText(ctx context.Context, id, run, text string) error {
	return l.of(id).SendText(ctx, id, run, text)
}

func (l lateGuest) SendKeys(ctx context.Context, id, run string, keys ...string) error {
	return l.of(id).SendKeys(ctx, id, run, keys...)
}

func (l lateGuest) IsMeetingGuest(id string) bool { return l.s.Get(id) != nil }

func newPort(t *testing.T, h *fakeHost) *Port {
	t.Helper()
	s := newService(t, h)
	engine, _ := callEngine(h, lateGuest{s})
	return &Port{Guests: s, Engine: engine, Name: func() (string, []string) { return "弱雞", nil }, Source: func(_ context.Context, bot string) (Source, error) {
		if bot != "bot" {
			return Source{}, errors.New("no such bot")
		}
		return Source{Host: "mac", Folder: filepath.Join(h.base, "project"), Session: "parent", Model: "m"}, nil
	}}
}

func TestAMeetingUsesTheGuestThroughItsPort(t *testing.T) {
	h := newFakeHost(t)
	h.wishes = "- one\n- two"
	p := newPort(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	text, err := p.Briefing(ctx, "bot")
	if err != nil || text != "The notes." {
		t.Fatal(text, err)
	}
	if _, err := p.Start(ctx, "m1", "other", text); err == nil {
		t.Error("an unknown bot got a guest")
	}
	audio, err := p.Start(ctx, "m1", "bot", text)
	if err != nil {
		t.Fatal(err)
	}
	var frame meeting.Frame
	for range 100 {
		if err := audio.WriteFrame(ctx, &frame); err != nil {
			t.Fatal(err)
		}
	}
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if err := audio.ReadFrame(short, &frame); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a read without sound: %v", err)
	}
	h.mu.Lock()
	h.appendLocked(queued("enqueue", "User (voice): hello"))
	h.mu.Unlock()
	captions := p.Captions()
	select {
	case c := <-captions:
		if c.Who != "user" || c.Text != "hello" || c.At.Year() != 2026 {
			t.Errorf("%+v", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no caption")
	}
	cancel()
	after := context.Background()
	wishes, err := p.Wishes(after)
	if err != nil || !slices.Equal(wishes, []string{"one", "two"}) {
		t.Errorf("%q %v", wishes, err)
	}
	select {
	case err := <-audio.Done():
		if codeOf(err) != voicecall.EndHangup {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the audio did not end with the call")
	}
	if audio.ReadFrame(after, &frame) == nil || audio.WriteFrame(after, &frame) == nil {
		t.Error("audio after the call")
	}
	for _, id := range []string{"another", "m1", "m1"} {
		if err := p.Stop(after, id); err != nil {
			t.Error(err)
		}
	}
	if _, open := <-captions; open {
		t.Error("the captions stay open")
	}
	if left := h.left(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
	if _, open := <-p.Captions(); open {
		t.Error("captions without a meeting")
	}
	if _, err := p.Wishes(after); codeOf(err) != CodeGone {
		t.Error(err)
	}
}

func TestAGuestWithoutACallIsClosedAndNamesTheReason(t *testing.T) {
	h := newFakeHost(t)
	p := newPort(t, h)
	p.Engine.Audio = refusingAudio{}
	_, err := p.Start(context.Background(), "m1", "bot", "x")
	if codeOf(err) != voicecall.RefuseMacMicrophone {
		t.Error(err)
	}
	if left := h.left(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

type refusingAudio struct{}

func (refusingAudio) Ready(string) bool { return true }

func (refusingAudio) Open(context.Context, voicecall.Owner, int) (voicecall.Device, error) {
	return nil, &voicecall.Refusal{Reason: voicecall.RefuseMacMicrophone}
}

func TestStopHandsAGuestThatCannotBeClosedToTheBackground(t *testing.T) {
	h := newFakeHost(t)
	p := newPort(t, h)
	if _, err := p.Start(context.Background(), "m1", "bot", "x"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.stuck = true
	h.mu.Unlock()
	if err := p.Stop(context.Background(), "m1"); err != nil {
		t.Error(err)
	}
	if _, err := p.Start(context.Background(), "m2", "bot", "x"); codeOf(err) != CodeBusy {
		t.Errorf("a second guest beside one that is still there: %v", err)
	}
	h.mu.Lock()
	h.stuck = false
	h.mu.Unlock()
	if !p.Guests.Recover(context.Background()) || len(h.left()) != 0 {
		t.Errorf("left behind: %q", h.left())
	}
}

func TestASilentEndAndAGoodbyeKeepTheGuestAndItsSession(t *testing.T) {
	h := newFakeHost(t)
	p := newPort(t, h)
	p.Engine.Timing.Lasting = 0
	ctx := context.Background()
	audio, err := p.Start(ctx, "m1", "bot", "x")
	if err != nil {
		t.Fatal(err)
	}
	calls := func() (n int) {
		for _, line := range h.said() {
			if line == callCommand {
				n++
			}
		}
		return n
	}
	for n, text := range []string{"Call ended after a long silence.", "Call ended."} {
		h.mu.Lock()
		h.call, h.ended = false, text
		h.mu.Unlock()
		select {
		case on := <-p.Redials():
			if !on {
				t.Fatal("up before it was dialled")
			}
		case err := <-audio.Done():
			t.Fatal("the meeting lost its guest", err)
		case <-time.After(5 * time.Second):
			t.Fatal("not dialled again")
		}
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			h.mu.Lock()
			up := h.call
			h.mu.Unlock()
			if up && calls() == n+2 {
				break
			}
			if time.Now().After(end) {
				t.Fatal("no new call")
			}
		}
		select {
		case on := <-p.Redials():
			if on {
				t.Fatal("dialled twice")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the new call is not reported")
		}
	}
	h.mu.Lock()
	h.appendLocked(queued("enqueue", "User (voice): still here"))
	h.mu.Unlock()
	select {
	case c := <-p.Captions():
		if c.Text != "still here" {
			t.Errorf("%+v", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no captions after the new call")
	}
	if len(h.panes) != 1 || len(h.transcripts()) != 1 {
		t.Error("another session was opened")
	}
	if err := p.Stop(ctx, "m1"); err != nil {
		t.Error(err)
	}
	if left := h.left(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

func TestStopSaysThatTheGuestIsStillBeingClosed(t *testing.T) {
	h := newFakeHost(t)
	p := newPort(t, h)
	if _, err := p.Start(context.Background(), "m1", "bot", "x"); err != nil {
		t.Fatal(err)
	}
	a := p.attending("m1")
	unlock, err := a.guest.Lock(context.Background(), a.guest.ID())
	if err != nil {
		t.Fatal(err)
	}
	p.patience = 20 * time.Millisecond
	for range 2 {
		if err := p.Stop(context.Background(), "m1"); !errors.Is(err, meeting.ErrUnfinished) {
			t.Fatal(err)
		}
	}
	if p.Guests.Recover(context.Background()) {
		t.Error("recovered a guest that is still being closed")
	}
	unlock()
	p.patience = 10 * time.Second
	if err := p.Stop(context.Background(), "m1"); err != nil {
		t.Error(err)
	}
	if left := h.left(); len(left) != 0 || p.attending("") != nil {
		t.Errorf("left behind: %q", left)
	}
}
