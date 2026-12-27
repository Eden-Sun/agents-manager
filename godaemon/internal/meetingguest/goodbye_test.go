//go:build unix

package meetingguest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
)

type page struct {
	mu    sync.Mutex
	gates [2]bool
	done  chan error
	leave func()
}

type pageEnd struct{}

func (pageEnd) Error() string             { return "alone" }
func (pageEnd) Problem() (string, string) { return "participant_left", "" }

func (p *page) Join(context.Context, string, string, string) error { return nil }
func (p *page) Participants() <-chan meeting.PageState             { return nil }
func (p *page) Done() <-chan error                                 { return p.done }
func (p *page) WriteFrame(context.Context, *meeting.Frame) error   { return nil }
func (p *page) ReadFrame(ctx context.Context, _ *meeting.Frame) error {
	<-ctx.Done()
	return ctx.Err()
}
func (p *page) SetGates(_ context.Context, listen, speak bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gates = [2]bool{listen, speak}
	return nil
}
func (p *page) State() meeting.PageState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return meeting.PageState{Participants: 2, Listen: p.gates[0], Speak: p.gates[1]}
}
func (p *page) Leave(context.Context, string) error { p.leave(); return nil }

func (h *fakeHost) calls() (n int) {
	for _, line := range h.said() {
		if line == callCommand {
			n++
		}
	}
	return n
}

func (h *fakeHost) hangs(text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.call, h.ended = false, text
}

func TestNoWayOfLeavingIsFollowedByANewCall(t *testing.T) {
	ways := map[string]func(*meeting.Service, *fakeHost, *page){
		"left_by_user": func(s *meeting.Service, _ *fakeHost, _ *page) { _, _ = s.Leave() },
		"left_by_voice": func(_ *meeting.Service, h *fakeHost, _ *page) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.appendLocked(queued("enqueue", "User (voice): 請離開會議"))
		},
		"user_left":       func(_ *meeting.Service, _ *fakeHost, p *page) { p.done <- pageEnd{} },
		"daemon_stopping": func(s *meeting.Service, _ *fakeHost, _ *page) { go func() { _ = s.Shutdown(context.Background()) }() },
	}
	for reason, leave := range ways {
		for _, order := range []string{"while leaving the page", "silence while leaving the page", "together", "goodbye first"} {
			t.Run(reason+" "+order, func(t *testing.T) {
				t.Parallel()
				h := newFakeHost(t)
				p := newPort(t, h)
				p.Engine.Timing.Lasting, p.Engine.Timing.Redial = 0, time.Second
				pg := &page{done: make(chan error, 1), leave: func() {}}
				if text := map[string]string{"while leaving the page": "Call ended.", "silence while leaving the page": "Call ended after a long silence."}[order]; text != "" {
					p.Engine.Timing.Redial = 10 * time.Millisecond
					pg.leave = func() { h.hangs(text); time.Sleep(500 * time.Millisecond) }
				}
				s, err := meeting.New(context.Background(), meeting.Config{
					Host: "mac", Guest: p, Joiner: pg, Calls: p.Engine, Dir: t.TempDir(), RecoverGuest: p.Guests.Recover,
					Entry: func(context.Context, string) bool { return true }, Eligible: func(context.Context, string) bool { return true }, Emit: func(context.Context, string, any) error { return nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Start(context.Background(), "bot", "https://meet.invalid/x", "749183", "terms"); err != nil {
					t.Fatal(err)
				}
				wait := func(what string, ok func(meeting.Meeting) bool) meeting.Meeting {
					t.Helper()
					for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
						if v := s.Current(); ok(*v) {
							return *v
						} else if time.Now().After(end) {
							t.Fatalf("%s: %+v", what, v)
						}
					}
				}
				wait("not in the meeting", func(v meeting.Meeting) bool { return v.State == meeting.InMeeting })
				switch order {
				case "together":
					h.hangs("Call ended.")
				case "goodbye first":
					h.hangs("Call ended.")
					wait("not reconnecting", func(v meeting.Meeting) bool { return v.Reconnecting })
				}
				leave(s, h, pg)
				v := wait("not over", func(v meeting.Meeting) bool { return v.State == meeting.Ended || v.State == meeting.Failed })
				if v.EndReason != reason || v.Error != nil || h.calls() != 1 {
					t.Errorf("%+v, %d calls", v, h.calls())
				}
				if err := s.Shutdown(context.Background()); err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
		}
	}
}
