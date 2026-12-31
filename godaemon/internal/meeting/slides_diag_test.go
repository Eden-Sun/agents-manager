package meeting

import (
	"strings"
	"testing"
)

func diagSession(t *testing.T) (*Service, *fake, *session) {
	t.Helper()
	s, f := slidesService(t, true)
	installSlidesSession(s, 1)
	return s, f, s.current
}

func TestSlidesAskedCarriesItsOwnAttempt(t *testing.T) {
	s, f, r := diagSession(t)
	out := captureSlideLogs(t)
	f.slideOnShare = func() { s.handleSlidesEvent(r, `{"code":"asked","result":"granted"}`) }
	for range 3 {
		f.slideSharing, f.slidePhase = false, "idle"
		if _, err := s.Slides(t.Context(), "share", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	s.handleSlidesEvent(r, `{"code":"asked","result":"refused","why":"not_armed"}`)
	var got []string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "event=asked") {
			_, after, _ := strings.Cut(line, "attempt=")
			n, _, _ := strings.Cut(after, " ")
			got = append(got, n)
		}
	}
	if strings.Join(got, ",") != "1,2,3,3" {
		t.Fatalf("asked attempts: %v\n%s", got, out.String())
	}
}

func TestSlidesStopDiagnosticsStayInsideTheirLists(t *testing.T) {
	s, _, r := diagSession(t)
	out := captureSlideLogs(t)
	s.handleSlidesEvent(r, `{"code":"stop_info","stopAt":"SECRET:1","signaling":"SECRET","ice":"SECRET","connection":"SECRET","senders":-7,"grantAttachMs":-3,"attachStopMs":99999999999,"muted":true}`)
	s.handleSlidesEvent(r, `{"code":"stop_info","stopAt":"`+strings.Repeat("1", 81)+`"}`)
	s.handleSlidesEvent(r, `{"code":"stop_final","result":"SECRET","frames":5,"bytes":6}`)
	s.handleSlidesEvent(r, `{"code":"toast","kind":"SECRET","count":-1}`)
	s.handleSlidesEvent(r, `{"code":"stop_info","stopAt":"12:34,5:6","signaling":"stable","ice":"connected","connection":"connected","senders":1,"grantAttachMs":20,"attachStopMs":130,"grantStopMs":150}`)
	log := out.String()
	for _, forbidden := range []string{"SECRET", "99999999999", strings.Repeat("1", 81), "=-7", "=-3"} {
		if strings.Contains(log, forbidden) {
			t.Fatalf("log must not contain %q:\n%s", forbidden, log)
		}
	}
	for _, want := range []string{
		`stop_at="" signaling=other ice=other connection=other senders=-1 grant_attach_ms=-1 attach_stop_ms=1000000000 grant_stop_ms=-1 muted=true`,
		"result=other frames=-1 bytes=-1 senders=-1",
		"kind=other count=0",
		"stop_at=12:34,5:6 signaling=stable ice=connected connection=connected senders=1 grant_attach_ms=20 attach_stop_ms=130 grant_stop_ms=150 muted=false",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("log must contain %q:\n%s", want, log)
		}
	}
}

func TestSlidesEndLineFramesUnknownWithoutReading(t *testing.T) {
	for _, c := range []struct{ name, final, want string }{
		{"none", "", "frames_sent=-1 "},
		{"gone", `{"code":"stop_final","result":"gone","frames":0}`, "frames_sent=-1 "},
		{"zero", `{"code":"stop_final","result":"ok","frames":0,"bytes":0}`, "frames_sent=0 "},
		{"some", `{"code":"stop_final","result":"ok","frames":4,"bytes":90}`, "frames_sent=4 "},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, r := diagSession(t)
			out := captureSlideLogs(t)
			s.handleSlidesEvent(r, `{"code":"attached","connections":1}`)
			if c.final != "" {
				s.handleSlidesEvent(r, c.final)
			}
			s.handleSlidesEvent(r, `{"code":"stopped_by_page","connections":1}`)
			if !strings.Contains(out.String(), c.want) {
				t.Fatalf("want %q:\n%s", c.want, out.String())
			}
		})
	}
}

func TestSlidesPhaseChangesAndNoShare(t *testing.T) {
	s, f, _ := diagSession(t)
	out := captureSlideLogs(t)
	for _, phase := range []string{"idle", "starting", "starting", "SECRET", "lost"} {
		f.slidePhase = phase
		if _, err := s.Slides(t.Context(), "state", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	f.slideCmds = nil
	if _, err := s.Slides(t.Context(), "no_share", "", ""); err != nil {
		t.Fatal(err)
	}
	log := out.String()
	for _, want := range []string{"from=idle to=starting", "from=starting to=other", "from=other to=lost", "action=no_share result=ok"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log must contain %q:\n%s", want, log)
		}
	}
	if strings.Count(log, "action=phase") != 3 || strings.Contains(log, "SECRET") || len(f.slideCmds) != 0 {
		t.Fatalf("unexpected lines or joiner calls %v:\n%s", f.slideCmds, log)
	}
}

func TestSlidesLateStopReadingStaysWithItsGrant(t *testing.T) {
	s, _, r := diagSession(t)
	out := captureSlideLogs(t)
	grant := func(share string, attempt int) {
		r.slides.mu.Lock()
		r.slides.attempts, r.slides.currentAttempt = attempt, attempt
		r.slides.mu.Unlock()
		s.handleSlidesEvent(r, `{"code":"asked","result":"granted","share":`+share+`}`)
		s.handleSlidesEvent(r, `{"code":"attached","connections":1}`)
	}
	grant("1", 1)
	s.handleSlidesEvent(r, `{"code":"stopped_by_page","connections":1}`)
	grant("2", 2)
	s.handleSlidesEvent(r, `{"code":"stop_final","result":"ok","frames":9,"bytes":90,"share":1}`)
	s.handleSlidesEvent(r, `{"code":"stopped_by_page","connections":1}`)
	log := out.String()
	if !strings.Contains(log, "attempt=1 event=stop_final result=ok frames=9") {
		t.Fatalf("late reading must keep its own attempt:\n%s", log)
	}
	if !strings.Contains(log, "attempt=2 action=end result=stopped_by_page") || strings.Contains(log, "frames_sent=9 ") {
		t.Fatalf("late reading must not count for the next share:\n%s", log)
	}
}

func TestSlidesStopReadingBeforeTheNextGrantStaysWithItsAttempt(t *testing.T) {
	s, f, r := diagSession(t)
	out := captureSlideLogs(t)
	f.slideOnShare = func() {
		if r.slides.currentAttempt == 0 {
			s.handleSlidesEvent(r, `{"code":"asked","result":"granted","share":1}`)
		}
	}
	press := func() {
		f.slideSharing, f.slidePhase = false, "idle"
		if _, err := s.Slides(t.Context(), "share", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	press()
	s.handleSlidesEvent(r, `{"code":"attached","connections":1}`)
	press()
	s.handleSlidesEvent(r, `{"code":"stop_info","share":1}`)
	s.handleSlidesEvent(r, `{"code":"stop_final","result":"ok","frames":9,"bytes":90,"share":1}`)
	s.handleSlidesEvent(r, `{"code":"toast","kind":"alert","count":1,"share":1}`)
	s.handleSlidesEvent(r, `{"code":"toast","kind":"alert","count":1,"share":7}`)
	s.handleSlidesEvent(r, `{"code":"stopped_by_page","connections":1}`)
	log := out.String()
	for _, want := range []string{"attempt=1 event=stop_info", "attempt=1 event=stop_final result=ok frames=9", "attempt=1 event=toast", "attempt=0 event=toast", "frames_sent=-1 "} {
		if !strings.Contains(log, want) {
			t.Fatalf("log must contain %q:\n%s", want, log)
		}
	}
}
