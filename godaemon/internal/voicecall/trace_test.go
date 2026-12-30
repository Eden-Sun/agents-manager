package voicecall

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTraceKeepsFirstMarkAndSaneClientTimes(t *testing.T) {
	tr := &trace{start: time.Now().Add(-50 * time.Millisecond)}
	tr.mark(stepTyped)
	first := tr.at[stepTyped]
	time.Sleep(5 * time.Millisecond)
	tr.mark(stepTyped)
	if tr.at[stepTyped] != first || first < 50 {
		t.Fatalf("typed mark = %d, first %d", tr.at[stepTyped], first)
	}
	ms := func(v int64) *int64 { return &v }
	tr.phone(tr.start, 20*time.Millisecond, ms(900), ms(-1), ms(40))
	if got := tr.attrs(); slices.Contains(got, any("phone_mic_ms")) || got[0] != "start_wait_ms" || got[1] != int64(20) {
		t.Fatalf("a negative client time was logged: %v", got)
	}
	tr.phone(tr.start, 0, ms(900), ms(30), nil)
	if slices.Contains(tr.attrs(), any("phone_mic_ms")) {
		t.Fatal("client times were logged with one missing")
	}
	tr.phone(tr.start, 0, ms(900), ms(30), ms(40))
	got := tr.attrs()
	i := slices.Index(got, any("phone_mic_ms"))
	if i < 0 || got[i+1] != int64(900) || !slices.Contains(got, any("typed_ms")) || slices.Contains(got, any("footer_ms")) {
		t.Fatalf("attrs = %v", got)
	}
}

func TestCallTypesAtOnceWhenTheComposerIsReadable(t *testing.T) {
	b := newBots()
	s, _ := newService(b)
	s.Timing.Dial, s.Timing.Settle = 400*time.Millisecond, 400*time.Millisecond
	began := time.Now()
	_, link, no := s.Start(t.Context(), "bot")
	if no != nil {
		t.Fatal(no.Reason)
	}
	waitState(t, link, func(v View) bool { return v.State == StateListening })
	if took := time.Since(began); took >= 1200*time.Millisecond {
		t.Fatalf("connected after %v: the call waited before reading the composer or the typed command", took)
	}
	s.HangUp("bot")
	<-link.Closed
}

func TestTapToSoundAddsPhoneDurationsToTheDaemonsOwn(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	for _, c := range []struct {
		mic, socket, want int64
	}{{900, 40, 900 + 30 + 2000}, {40, 900, 900 + 30 + 2000}} {
		tr := &trace{start: time.Now()}
		tr.seen[stepBotSound], tr.at[stepBotSound] = true, 2000
		tr.phone(tr.start.Add(-30*time.Millisecond), 700*time.Millisecond, ms(c.mic), ms(10), ms(c.socket))
		got := tr.attrs()
		if i := slices.Index(got, any("tap_to_sound_ms")); i < 0 || got[i+1] != c.want {
			t.Fatalf("%v", got)
		}
	}
	tr := &trace{start: time.Now()}
	tr.seen[stepBotSound] = true
	tr.phone(tr.start, 700*time.Millisecond, nil, nil, nil)
	if slices.Contains(tr.attrs(), any("tap_to_sound_ms")) {
		t.Fatal("a tap time without the phone's figures")
	}
}

func TestPlayedIsLoggedOnceFromTheCallsOwnLink(t *testing.T) {
	logged := &logBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	link := &Link{}
	c := &Call{ID: "c-played", link: link}
	c.trace.told, c.trace.client = true, [3]int64{900, 10, 40}
	c.trace.seen[stepBotSound], c.trace.at[stepBotSound] = true, 2000
	c.Played(&Link{}, 5000)
	c.Played(link, -1)
	c.Played(link, 600_001)
	c.Played(link, 3100)
	c.Played(link, 3200)
	got := logged.b.String()
	if strings.Count(got, "voice call played") != 1 || !strings.Contains(got, "call=c-played played_ms=3100 after_tap_to_sound_ms=200") {
		t.Fatal(got)
	}
}

func TestPlayedWithoutThePhonesFiguresHasNoDifference(t *testing.T) {
	logged := &logBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	link := &Link{}
	(&Call{ID: "c-bare", link: link}).Played(link, 0)
	if got := logged.b.String(); !strings.Contains(got, "played_ms=0") || strings.Contains(got, "after_tap") {
		t.Fatal(got)
	}
}
