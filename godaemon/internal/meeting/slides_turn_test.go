package meeting

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func sharedDeck(t *testing.T) (*Service, *fake, *session) {
	t.Helper()
	s, f := slidesService(t, true)
	installSlidesSession(s, 3)
	f.slideSharing, f.slidePhase = true, "sharing"
	return s, f, s.current
}

func TestSlidesTurnNeverReportsOkWithoutDelivery(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		break_       func(*fake)
		cmds         []string
	}{
		{"state unreadable", "unconfirmed", func(f *fake) { f.slideStateErr = errors.New("SECRET") }, []string{"state"}},
		{"share gone", "not_sharing", func(f *fake) { f.slideSharing, f.slidePhase = false, "lost" }, []string{"state"}},
		{"load failed", "load_failed", func(f *fake) { f.slideFailPage = 2 }, []string{"state", "page:2", "invalidate", "page:1", "written"}},
		{"write failed", "write_failed", func(f *fake) { f.slideWriteFails = 1 }, []string{"state", "page:2", "written", "invalidate", "page:1", "written"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, r := sharedDeck(t)
			out := captureSlideLogs(t)
			c.break_(f)
			got, err := s.Slides(t.Context(), "next", "", "")
			m, _ := got.(map[string]any)
			if err != nil || m["ok"] != false || m["reason"] != c.reason {
				t.Fatalf("answer: %v %v", got, err)
			}
			if page := r.slides.currentNow(); page != 1 || r.slides.turns != 0 {
				t.Fatalf("page %d turns %d", page, r.slides.turns)
			}
			if !slices.Equal(f.slideCmds, c.cmds) {
				t.Fatalf("joiner calls: %v", f.slideCmds)
			}
			log := out.String()
			for _, want := range []string{"action=next result=" + c.reason, "page=1 ", "requested=2", "ok=false"} {
				if !strings.Contains(log, want) {
					t.Fatalf("log must contain %q:\n%s", want, log)
				}
			}
			if strings.Contains(log, "SECRET") {
				t.Fatal(log)
			}
		})
	}
}

func TestSlidesTurnLogsWhatWasDelivered(t *testing.T) {
	s, _, _ := sharedDeck(t)
	out := captureSlideLogs(t)
	if got, err := s.Slides(t.Context(), "next", "", ""); err != nil || got != true {
		t.Fatalf("turn: %v %v", got, err)
	}
	for _, want := range []string{"action=next result=ok", "page=2 ", "requested=2", "load=ok frames_after=3"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("log must contain %q:\n%s", want, out.String())
		}
	}
}

func TestSlidesStaleDeckIsRefusedAndOldClientsStillWork(t *testing.T) {
	s, f, _ := sharedDeck(t)
	upload := func() int {
		deck, err := s.BeginSlidesPages("")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PutSlidesPage(1, slideJPEGBytes(t, 32, 18), "", deck); err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishSlidesPages(t.Context(), "", deck); err != nil {
			t.Fatal(err)
		}
		return deck
	}
	old := upload()
	next, err := s.BeginSlidesPages("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(t.Context(), "state", "", "", old); err != nil {
		t.Fatalf("an unfinished upload must not stale the shown deck: %v", err)
	}
	if err := s.PutSlidesPage(1, slideJPEGBytes(t, 32, 18), "", next); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSlidesPages(t.Context(), "", next); err != nil {
		t.Fatal(err)
	}
	f.slideCmds = nil
	for _, cmd := range []string{"state", "share", "next", "previous"} {
		if _, err := s.Slides(t.Context(), cmd, "", "", old); err != ErrDeckChanged {
			t.Fatalf("%s with the old deck: %v", cmd, err)
		}
	}
	if len(f.slideCmds) != 0 {
		t.Fatalf("a stale tab reached the joiner: %v", f.slideCmds)
	}
	for _, deck := range []int{0, next} {
		if _, err := s.Slides(t.Context(), "state", "", "", deck); err != nil {
			t.Fatalf("deck %d: %v", deck, err)
		}
	}
	if _, err := s.Slides(t.Context(), "stop", "", "", old); err != nil {
		t.Fatalf("stop is never refused for an old deck: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/meeting/slides", s)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/meeting/slides?deck="+strconv.Itoa(old), strings.NewReader(`{"command":"next"}`)))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "deck_changed") {
		t.Fatalf("route: %d %s", w.Code, w.Body.String())
	}
}

func TestSlidesAttachedAfterTheEndOpensNoSecondShare(t *testing.T) {
	s, _, r := sharedDeck(t)
	out := captureSlideLogs(t)
	s.handleSlidesEvent(r, `{"code":"attached","connections":1}`)
	s.closeSlideShare(r, "meeting_ended", 0, slideControl{}, false, false)
	s.handleSlidesEvent(r, `{"code":"attached","connections":1}`)
	s.closeSlideShare(r, "meeting_ended", 0, slideControl{}, false, false)
	if n := strings.Count(out.String(), "action=end"); n != 1 {
		t.Fatalf("closing lines: %d\n%s", n, out.String())
	}
}

func TestSlidesEventsBetweenLeaveAndTheEndAreLogged(t *testing.T) {
	s, f := slidesService(t, true)
	out := captureSlideLogs(t)
	startRealSlidesMeeting(t, s)
	s.SlidesEvent(`{"code":"attached","connections":1}`)
	waitForSlideLog(t, out, "event=attached")
	release := make(chan struct{})
	f.onLeave = func() { <-release }
	if _, err := s.Leave(); err != nil {
		t.Fatal(err)
	}
	s.SlidesEvent(`{"code":"stop_final","result":"gone"}`)
	waitForSlideLog(t, out, "event=stop_final")
	close(release)
	waitForMeetingState(t, s, Ended)
}

func TestSlidesAskedIsRateLimited(t *testing.T) {
	s, _, r := sharedDeck(t)
	out := captureSlideLogs(t)
	for range 70 {
		s.handleSlidesEvent(r, `{"code":"asked","result":"refused","why":"not_armed"}`)
	}
	if n := strings.Count(out.String(), "event=asked"); n != 60 {
		t.Fatalf("asked lines: %d", n)
	}
}

func TestSlidesRestoreFailureSaysSo(t *testing.T) {
	for name, break_ := range map[string]func(*fake){
		"old page does not load":  func(f *fake) { f.slideShowFail = true },
		"old page is not written": func(f *fake) { f.slideWriteFails = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, r := sharedDeck(t)
			out := captureSlideLogs(t)
			break_(f)
			got, err := s.Slides(t.Context(), "next", "", "")
			m, _ := got.(map[string]any)
			if err != nil || m["ok"] != false || m["reason"] != "restore_failed" || r.slides.currentNow() != 1 {
				t.Fatalf("answer: %v %v", got, err)
			}
			if !strings.Contains(out.String(), "restored=false") {
				t.Fatal(out.String())
			}
			state, _ := s.Slides(t.Context(), "state", "", "")
			if sm, _ := state.(map[string]any); sm["screen_unknown"] != true {
				t.Fatalf("state: %v", state)
			}
			f.slideShowFail = false
			if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
				t.Fatal(err)
			}
			state, _ = s.Slides(t.Context(), "state", "", "")
			if sm, _ := state.(map[string]any); sm["screen_unknown"] != nil {
				t.Fatalf("state after a good turn: %v", state)
			}
		})
	}
}

func TestSlidesTurnWithoutRisingFramesKeepsTheNewPage(t *testing.T) {
	for _, unsent := range []int{3, 4} {
		s, f, r := sharedDeck(t)
		f.slideUnsent = unsent
		got, err := s.Slides(t.Context(), "next", "", "")
		m, _ := got.(map[string]any)
		if err != nil || m["ok"] != true || m["sent"] != false || r.slides.currentNow() != 2 {
			t.Fatalf("answer: %v %v page %d", got, err, r.slides.currentNow())
		}
	}
}

func TestSlidesTwoQuickTurns(t *testing.T) {
	s, _, r := sharedDeck(t)
	done := make(chan any, 2)
	for range 2 {
		go func() {
			got, _ := s.Slides(t.Context(), "next", "", "")
			done <- got
		}()
	}
	if a, b := <-done, <-done; a != true || b != true || r.slides.currentNow() != 3 {
		t.Fatalf("turns: %v %v page %d", a, b, r.slides.currentNow())
	}
}

func TestSlidesUnknownScreenIsClearedOnlyWhenTheShareEnded(t *testing.T) {
	for name, end := range map[string]func(*Service, *session){
		"confirmed stop": func(s *Service, _ *session) { _, _ = s.Slides(t.Context(), "stop", "", "") },
		"page stopped":   func(s *Service, r *session) { s.handleSlidesEvent(r, `{"code":"stopped_by_page","connections":1}`) },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, r := sharedDeck(t)
			f.slideShowFail, f.slideStopFails = true, true
			if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Slides(t.Context(), "stop", "", ""); err != nil {
				t.Fatal(err)
			}
			if !r.slides.screenIsUnknown() {
				t.Fatal("a failed stop cleared the unknown screen")
			}
			f.slideStopFails = false
			end(s, r)
			if r.slides.screenIsUnknown() {
				t.Fatal("still unknown after the share ended")
			}
		})
	}
}

func TestSlidesUnknownScreenSurvivesALostShare(t *testing.T) {
	for _, lost := range []string{"detached", "replaced"} {
		s, f, r := sharedDeck(t)
		f.slideShowFail = true
		if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
			t.Fatal(err)
		}
		f.slideShowFail = false
		s.handleSlidesEvent(r, `{"code":"`+lost+`","connections":1}`)
		s.handleSlidesEvent(r, `{"code":"attached","connections":1}`)
		state, _ := s.Slides(t.Context(), "state", "", "")
		if m, _ := state.(map[string]any); m["screen_unknown"] != true {
			t.Fatalf("%s: %v", lost, state)
		}
		s.handleSlidesEvent(r, `{"code":"stopped_by_page","connections":1}`)
		if r.slides.screenIsUnknown() {
			t.Fatalf("%s: still unknown after stopped_by_page", lost)
		}
	}
}

func TestSlidesEdgeTurnAnswersLikeAnyOtherTurn(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		break_       func(*fake)
	}{
		{"sharing", "", func(*fake) {}},
		{"starting", "", func(f *fake) { f.slideSharing, f.slidePhase = false, "starting" }},
		{"unknown", "", func(f *fake) { f.slidePhase = "unknown" }},
		{"stopped", "not_sharing", func(f *fake) { f.slideSharing, f.slidePhase = false, "idle" }},
		{"lost", "not_sharing", func(f *fake) { f.slideSharing, f.slidePhase = false, "lost" }},
		{"state unreadable", "unconfirmed", func(f *fake) { f.slideStateErr = errors.New("SECRET") }},
	} {
		for cmd, page := range map[string]int{"previous": 1, "next": 3} {
			t.Run(c.name+" "+cmd, func(t *testing.T) {
				s, f, r := sharedDeck(t)
				r.slides.current = page
				out := captureSlideLogs(t)
				c.break_(f)
				got, err := s.Slides(t.Context(), cmd, "", "")
				result := "edge"
				if c.reason == "" {
					if err != nil || got != true {
						t.Fatalf("answer: %v %v", got, err)
					}
				} else {
					result = c.reason
					if m, _ := got.(map[string]any); err != nil || m["ok"] != false || m["reason"] != c.reason {
						t.Fatalf("answer: %v %v", got, err)
					}
				}
				if now := r.slides.currentNow(); now != page || !slices.Equal(f.slideCmds, []string{"state"}) {
					t.Fatalf("page %d joiner calls %v", now, f.slideCmds)
				}
				if log := out.String(); !strings.Contains(log, "action="+cmd+" result="+result) || strings.Contains(log, "SECRET") {
					t.Fatal(log)
				}
			})
		}
	}
}

func TestANewDeckThatDoesNotLoadWhileSharingGivesTheOldPageBack(t *testing.T) {
	for _, c := range []struct {
		name     string
		break_   func(*fake)
		restored bool
	}{
		{"old page comes back", func(*fake) {}, true},
		{"old page does not load", func(f *fake) { f.slideShowFail = true }, false},
		{"old page is not written", func(f *fake) { f.slideWriteFails = 1 }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, r := sharedDeck(t)
			r.slides.deck, r.slides.shownDeck = 7, 7
			if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
				t.Fatal(err)
			}
			if got, err := s.MarkSlide(t.Context(), "", 7, SlideMark{Page: 2, X: 0.1, Y: 0.1, W: 0.2, H: 0.2}); err != nil || got != true {
				t.Fatal(got, err)
			}
			deck, err := s.BeginSlidesPages("")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutSlidesPage(1, slideJPEGBytes(t, 32, 18), "", deck); err != nil {
				t.Fatal(err)
			}
			out := captureSlideLogs(t)
			f.slideCmds, f.slideShown, f.slideDecks, f.slideFailPage = nil, nil, nil, 1
			c.break_(f)
			if _, err := s.FinishSlidesPages(t.Context(), "", deck); err != ErrInvalid {
				t.Fatal(err)
			}
			if len(f.slideCmds) < 4 || !slices.Equal(f.slideCmds[:4], []string{"state", "page:1", "invalidate", "page:2"}) {
				t.Fatalf("joiner calls: %v", f.slideCmds)
			}
			if !strings.Contains(out.String(), "restored="+strconv.FormatBool(c.restored)) {
				t.Fatal(out.String())
			}
			got, err := s.Slides(t.Context(), "state", "", "", 7)
			m, _ := got.(map[string]any)
			if err != nil || m["page"] != 2 || m["pages"] != 3 || (m["screen_unknown"] == true) == c.restored || (m["mark_unknown"] == true) == c.restored {
				t.Fatalf("state: %v %v", got, err)
			}
			if c.restored && (!slices.Equal(f.slideDecks, []int{7}) || f.slideShown[0] == nil || f.slideShown[0].Page != 2) {
				t.Fatalf("old page: decks %v marks %v", f.slideDecks, f.slideShown)
			}
		})
	}
}
