package joiner

import (
	"strings"
	"testing"
	"time"
)

func TestFromPageParsesSpeakerEvents(t *testing.T) {
	s := newSession(nil)
	s.fromPage("spk:reset")
	s.fromPage("spk:+Alice\n\x00")
	s.fromPage("spk:-Alice")
	s.fromPage("spk:none")
	s.fromPage("spk:+   ")
	s.fromPage("spk:unknown")

	want := []struct{ kind, name string }{
		{"reset", ""},
		{"start", "Alice"},
		{"stop", "Alice"},
		{"unavailable", ""},
	}
	for i, w := range want {
		select {
		case ev := <-s.speakers:
			if ev.Kind != w.kind || ev.Name != w.name {
				t.Fatalf("event %d = %+v, want %+v", i, ev, w)
			}
		default:
			t.Fatalf("missing event %d (%+v)", i, w)
		}
	}
	select {
	case ev := <-s.speakers:
		t.Fatalf("unexpected extra event: %+v", ev)
	default:
	}
}

func TestSpeakerChannelOverflowEmitsReset(t *testing.T) {
	s := newSession(nil)
	for i := 0; i < cap(s.speakers)+1; i++ {
		s.fromPage("spk:+Alice")
	}
	select {
	case ev := <-s.speakers:
		if ev.Kind != "reset" {
			t.Fatalf("overflow event = %+v, want reset", ev)
		}
	default:
		t.Fatal("missing reset event after overflow")
	}
	select {
	case ev := <-s.speakers:
		t.Fatalf("unexpected extra event after overflow reset: %+v", ev)
	default:
	}
}

func TestGoodbyeCallsQuitBeforeClearSpeakers(t *testing.T) {
	i := strings.Index(pageJS, "const goodbye =")
	if i < 0 {
		t.Fatal("goodbye not found")
	}
	line, _, _ := strings.Cut(pageJS[i:], "\n")
	q := strings.Index(line, "quit()")
	c := strings.Index(line, "clearSpeakers()")
	if q < 0 || c < 0 || q > c {
		t.Fatalf("goodbye must call quit() before clearSpeakers(): %s", line)
	}
}

func TestSpeakerTilesEmitDebouncedEventsAndExcludeSelf(t *testing.T) {
	r := newRoom(t)
	j := newJoiner(t)
	j.timing.speakerDebounce = 150 * time.Millisecond
	s := joined(t, r, j)
	defer s.Leave()

	select {
	case ev := <-s.speakers:
		if ev.Kind != "reset" {
			t.Fatalf("initial event = %+v, want reset", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial reset")
	}

	r.send("meet", map[string]any{"speaking": []string{"tile-self", "tile-alice"}})
	time.Sleep(50 * time.Millisecond)
	r.send("meet", map[string]any{"speaking": []string{"tile-self"}})
	time.Sleep(250 * time.Millisecond)
	select {
	case ev := <-s.speakers:
		t.Fatalf("short burst or self tile emitted: %+v", ev)
	default:
	}

	r.send("meet", map[string]any{"speaking": []string{"tile-alice", "tile-self"}})
	var ev SpeakerEvent
	select {
	case ev = <-s.speakers:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Alice start")
	}
	if ev.Kind != "start" || ev.Name != "Alice" {
		t.Fatalf("got %+v, want start Alice", ev)
	}

	r.send("meet", map[string]any{"speaking": []string{"tile-bob"}})
	got := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for len(got) < 2 {
		select {
		case ev = <-s.speakers:
			got[ev.Kind+":"+ev.Name] = true
		case <-deadline:
			t.Fatalf("timed out waiting for Alice stop and Bob start, got %v", got)
		}
	}
	if !got["stop:Alice"] || !got["start:Bob"] {
		t.Fatalf("got %v, want stop:Alice and start:Bob", got)
	}
}

func TestMissingSpeakerTilesReportUnavailableOnce(t *testing.T) {
	r := newRoom(t)
	r.join2(t)
	j := newJoiner(t)
	j.timing.speakerGrace = 200 * time.Millisecond
	s, err := j.open(t.Context(), r.link("notiles"), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Leave()

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-s.speakers:
			if ev.Kind == "reset" {
				continue
			}
			if ev.Kind != "unavailable" {
				t.Fatalf("got %+v, want unavailable", ev)
			}
			goto gotUnavailable
		case <-deadline:
			t.Fatal("timed out waiting for unavailable")
		}
	}
gotUnavailable:
	select {
	case ev := <-s.speakers:
		t.Fatalf("unexpected second event: %+v", ev)
	case <-time.After(500 * time.Millisecond):
	}
}
