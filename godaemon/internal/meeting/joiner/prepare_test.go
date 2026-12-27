package joiner

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParticipantName(t *testing.T) {
	j := &Joiner{}
	if j.participant() != guestName {
		t.Fatal("changed default")
	}
	for input, want := range map[string]string{
		"":                      guestName,
		"\n'\u202e\" ":          guestName,
		"  “A”\x00B\n'C'  ":     "ABC (AI)",
		strings.Repeat("界", 50): strings.Repeat("界", 35) + " (AI)",
	} {
		j.cfg.Name = func() string { return input }
		if got := j.participant(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func bothStarts(t *testing.T, test func(*testing.T, *Joiner)) {
	for _, mode := range []string{"cold", "prepared"} {
		t.Run(mode, func(t *testing.T) {
			j := newJoiner(t)
			if mode == "prepared" {
				if err := j.Prepare(t.Context()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(j.Discard)
			}
			test(t, j)
		})
	}
}

func TestPrepareIsEmptyAndSingleUse(t *testing.T) {
	j := newJoiner(t)
	ctx := t.Context()
	var calls int
	j.cfg.Name = func() string { calls++; return "‘River’" }
	if err := j.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	defer j.Discard()
	if err := j.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	j.warmMu.Lock()
	warm := j.warm
	j.warmMu.Unlock()
	var all struct{ TargetInfos []struct{ Type string } }
	if err := warm.page.call(ctx, "", "Target.getTargets", nil, &all); err != nil {
		t.Fatal(err)
	}
	for _, target := range all.TargetInfos {
		if target.Type == "page" {
			t.Fatal("page before Join")
		}
	}
	if calls != 0 || j.current() != nil || j.cleanup() == nil {
		t.Fatal("preparation must hold only the browser slot")
	}
	r := newRoom(t)
	r.solo, r.people = true, 1
	if err := j.Join(ctx, "test", r.link(""), testPassword); err != nil {
		t.Fatal(err)
	}
	defer j.Leave(context.Background(), "test")
	j.Discard()
	if err := j.Prepare(ctx); err == nil {
		t.Fatal("prepared over a meeting")
	}
	left := time.Until(j.State().AloneUntil)
	if left < 9*time.Minute+50*time.Second || left > 10*time.Minute {
		t.Fatalf("unexpected deadline in %v", left)
	}
	m := j.Timing()
	if j.current() != warm || !m.Prepared || m.Browser <= 0 || m.Total < m.AloneGrace || m.AloneGrace < 2*time.Second || j.State().Participants != 1 {
		t.Fatal(m)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if calls != 1 || len(r.entered) != 1 || r.entered[0]["name"] != "River (AI)" {
		t.Fatal("wrong display name")
	}
}

func TestDiscardAndExpiryReleaseTheSlot(t *testing.T) {
	j := newJoiner(t)
	defer j.Discard()
	for _, ttl := range []time.Duration{time.Minute, 300 * time.Millisecond} {
		if err := j.prepare(t.Context(), ttl); err != nil {
			t.Fatal(err)
		}
		profile, _ := record(t, j.cfg.Dir)
		if ttl == time.Minute {
			j.Discard()
		}
		waitFor(t, 5*time.Second, "browser cleanup", func() bool {
			_, err := os.Stat(profile)
			return errors.Is(err, os.ErrNotExist) && j.cleanup() == nil
		})
	}
}

func TestPageWatchdogWithoutHeartbeats(t *testing.T) {
	bothStarts(t, func(t *testing.T, j *Joiner) {
		j.timing.poll = 7 * time.Second
		r := newRoom(t)
		r.solo, r.people = true, 1
		s, err := j.open(t.Context(), r.link(""), testPassword)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Leave()
		profile, _ := record(t, j.cfg.Dir)
		profiles.Store(s, profile)
		waitFor(t, 6500*time.Millisecond, "page watchdog", func() bool { return !r.leftAt().IsZero() })
		ended(t, s, 5*time.Second, CodeWatchdog)
	})
}
