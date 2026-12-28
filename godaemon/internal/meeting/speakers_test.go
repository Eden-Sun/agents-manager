package meeting

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type speakerFake struct {
	*fake
	speakers chan SpeakerEvent
	call     *speakerCall
}

func (f *speakerFake) Speakers() <-chan SpeakerEvent { return f.speakers }

func (f *speakerFake) Dial(ctx context.Context, slot *voicecall.MeetingReservation, bot, name, style string) (Call, error) {
	if _, err := f.fake.Dial(ctx, slot, bot, name, style); err != nil {
		return nil, err
	}
	return f.call, nil
}

type speakerCall struct {
	*fakeCall
	mu     sync.Mutex
	starts []string
	stops  []string
}

func (c *speakerCall) SpeakerStart(name string, _ time.Time) {
	c.mu.Lock()
	c.starts = append(c.starts, name)
	c.mu.Unlock()
}

func (c *speakerCall) SpeakerStop(name string, _ time.Time) {
	c.mu.Lock()
	c.stops = append(c.stops, name)
	c.mu.Unlock()
}

func TestMeetingSpeakerAttributionPrivacyAndRules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(prev)

		base := &fake{changes: make(chan PageState, 1), fakeAudio: audio(), captions: make(chan Caption), redials: make(chan bool)}
		base.call = &fakeCall{fakeAudio: audio(), captions: base.captions, redials: base.redials}
		base.count.Store(2)
		sc := &speakerCall{fakeCall: base.call}
		sf := &speakerFake{fake: base, speakers: make(chan SpeakerEvent, 16), call: sc}

		s, err := New(t.Context(), Config{
			Phone:    sf,
			Joiner:   sf,
			Calls:    &voicecall.Service{},
			Dir:      t.TempDir(),
			Entry:    func(context.Context, string) bool { return true },
			Eligible: func(context.Context, string) bool { return true },
			Emit:     func(context.Context, string, any) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Shutdown(t.Context())

		start(t, s)
		s.awake()
		if _, err := s.press(true, SpeakCalled); err != nil {
			t.Fatal(err)
		}

		now := time.Now().UTC()
		sf.speakers <- SpeakerEvent{Kind: "start", Name: "SecretGuestAlice", At: now.Add(-2 * time.Second)}
		sf.speakers <- SpeakerEvent{Kind: "stop", Name: "SecretGuestAlice", At: now.Add(-200 * time.Millisecond)}
		synctest.Wait()
		if sc.mu.Lock(); len(sc.stops) != 1 || sc.stops[0] != "SecretGuestAlice" {
			t.Fatalf("forwarded stops = %v", sc.stops)
		}
		sc.mu.Unlock()

		sf.captions <- Caption{Who: "user", Text: "弱雞，今天進度如何？", At: now}
		synctest.Wait()
		caps := s.Captions(0)
		if len(caps) != 1 || caps[0].Speaker != "SecretGuestAlice" {
			t.Fatalf("captions = %+v, want SecretGuestAlice", caps)
		}

		sf.speakers <- SpeakerEvent{Kind: "unavailable", At: now}
		sf.redials <- true
		synctest.Wait()
		if !s.Current().Reconnecting {
			t.Fatal("expected reconnecting")
		}
		sf.redials <- false
		synctest.Wait()
		if s.Current().Reconnecting {
			t.Fatal("expected reconnected")
		}

		advance(5 * time.Second)
		after := time.Now().UTC()
		sf.speakers <- SpeakerEvent{Kind: "start", Name: "GuestBob", At: after.Add(-2 * time.Second)}
		sf.speakers <- SpeakerEvent{Kind: "stop", Name: "GuestBob", At: after.Add(-100 * time.Millisecond)}
		synctest.Wait()

		sf.captions <- Caption{Who: "user", Text: "弱雞，請離開會議", At: after}
		synctest.Wait()
		if s.Current().State != Ended {
			t.Fatalf("state = %s, want ended (speaker label must not block spoken leave)", s.Current().State)
		}
		caps = s.Captions(0)
		if len(caps) < 2 || caps[1].Speaker != "GuestBob" {
			t.Fatalf("post-redial captions = %+v, want GuestBob", caps)
		}
		if strings.Contains(logs.String(), "SecretGuestAlice") || strings.Contains(logs.String(), "GuestBob") || strings.Contains(logs.String(), "今天進度如何") {
			t.Fatalf("logs leaked speaker name or transcript text: %s", logs.String())
		}
	})
}
