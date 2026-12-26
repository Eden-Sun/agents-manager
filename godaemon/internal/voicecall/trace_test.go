package voicecall

import (
	"slices"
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
	tr.phone(20*time.Millisecond, ms(900), ms(-1), ms(40))
	if got := tr.attrs(); slices.Contains(got, any("phone_mic_ms")) || got[0] != "start_wait_ms" || got[1] != int64(20) {
		t.Fatalf("a negative client time was logged: %v", got)
	}
	tr.phone(0, ms(900), ms(30), nil)
	if slices.Contains(tr.attrs(), any("phone_mic_ms")) {
		t.Fatal("client times were logged with one missing")
	}
	tr.phone(0, ms(900), ms(30), ms(40))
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
