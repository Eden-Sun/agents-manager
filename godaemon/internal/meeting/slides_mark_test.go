package meeting

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var testMark = SlideMark{Page: 1, Index: 3, X: 0.25, Y: 0.5, W: 0.125, H: 0.0625}

func markedDeck(t *testing.T) (*Service, *fake, *session, int) {
	t.Helper()
	s, f, r := sharedDeck(t)
	r.slides.deck, r.slides.shownDeck = 1, 1
	return s, f, r, 1
}

func placeMark(t *testing.T, s *Service, deck int, m SlideMark) {
	t.Helper()
	if out, err := s.MarkSlide(t.Context(), "", deck, m); err != nil || out != true {
		t.Fatalf("mark: %v %v", out, err)
	}
}

func stateMark(t *testing.T, s *Service) *SlideMark {
	t.Helper()
	out, err := s.Slides(t.Context(), "state", "", "")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := out.(map[string]any)
	mark, ok := m["mark"].(*SlideMark)
	if !ok {
		t.Fatalf("state carries no mark key: %v", m)
	}
	return mark
}

func wantReason(t *testing.T, out any, err error, reason string) {
	t.Helper()
	m, _ := out.(map[string]any)
	if err != nil || m["ok"] != false || m["reason"] != reason {
		t.Fatalf("answer: %v %v, want %s", out, err, reason)
	}
}

func TestSlideMarkRoute(t *testing.T) {
	s, f, r, deck := markedDeck(t)
	mux := http.NewServeMux()
	mux.Handle("POST /api/meeting/slides", s)
	post := func(query, body string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/meeting/slides"+query, strings.NewReader(body)))
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	box := func(x, y, w, h string) string {
		return `{"command":"mark","page":1,"mark":{"x":` + x + `,"y":` + y + `,"w":` + w + `,"h":` + h + `}}`
	}
	q := "?deck=" + strconv.Itoa(deck)
	for name, body := range map[string]string{
		"negative x": box("-0.001", "0", "0.5", "0.5"), "negative y": box("0", "-0.001", "0.5", "0.5"),
		"thin": box("0", "0", "0.009", "0.5"), "flat": box("0", "0", "0.5", "0.009"),
		"past right": box("0.6", "0", "0.401", "0.5"), "past bottom": box("0", "0.6", "0.5", "0.401"),
		"huge": box("0", "0", "1e999", "0.5"), "nan string": box(`"NaN"`, "0", "0.5", "0.5"), "null": box("null", "0", "0.5", "0.5"),
		"missing side": `{"command":"mark","page":1,"mark":{"x":0,"y":0,"w":0.5}}`,
		"extra key":    `{"command":"mark","page":1,"mark":{"x":0,"y":0,"w":0.5,"h":0.5,"label":"a"}}`,
		"no mark":      `{"command":"mark","page":1}`,
		"no page":      `{"command":"mark","mark":{"x":0,"y":0,"w":0.5,"h":0.5}}`,
		"page zero":    `{"command":"mark","page":0,"mark":{"x":0,"y":0,"w":0.5,"h":0.5}}`,
		"bad index":    `{"command":"mark","page":1,"index":-1,"mark":{"x":0,"y":0,"w":0.5,"h":0.5}}`,
	} {
		if code, got := post(q, body); code != 400 || !strings.Contains(got, "invalid_meeting") {
			t.Errorf("%s: %d %s", name, code, got)
		}
	}
	good := box("0", "0", "1", "1")
	for _, query := range []string{"", "?deck=0"} {
		if code, got := post(query, good); code != 400 || !strings.Contains(got, "invalid_meeting") {
			t.Errorf("deck %q: %d %s", query, code, got)
		}
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		for _, m := range []SlideMark{{Page: 1, X: v, W: .5, H: .5}, {Page: 1, Y: v, W: .5, H: .5}, {Page: 1, W: v, H: .5}, {Page: 1, W: .5, H: v}} {
			if _, err := s.MarkSlide(t.Context(), "", deck, m); err != ErrInvalid {
				t.Errorf("%v: %v", m, err)
			}
		}
	}
	if len(f.slideMarkSent) != 0 || r.slides.mark != nil {
		t.Fatalf("a refused mark reached the page: %v", f.slideMarkSent)
	}
	if code, got := post("?deck=9", good); code != 409 || !strings.Contains(got, "deck_changed") {
		t.Errorf("old deck: %d %s", code, got)
	}
	if code, got := post("?deck=9", `{"command":"clear_mark"}`); code != 409 {
		t.Errorf("old deck clear: %d %s", code, got)
	}
	if code, got := post(q, `{"command":"mark","page":2,"mark":{"x":0,"y":0,"w":0.5,"h":0.5}}`); code != 200 || got != `{"result":{"ok":false,"reason":"page_changed"}}` {
		t.Errorf("other page: %d %s", code, got)
	}
	for _, body := range []string{good, box("0.99", "0.99", "0.01", "0.01"), `{"command":"clear_mark"}`, `{"command":"clear_mark"}`} {
		if code, got := post(q, body); code != 200 || got != `{"result":true}` {
			t.Errorf("%s: %d %s", body, code, got)
		}
	}
	for _, body := range []string{`{"command":"next","x":1}`, `{"command":`, `{"command":1}`, ``, `{"command":"next"}{}`} {
		if code, got := post(q, body); code != 400 || !strings.Contains(got, "invalid_meeting") {
			t.Errorf("bad body %q: %d %s", body, code, got)
		}
	}
	if code, got := post("", `{"command":"clear_mark"}`); code != 200 || got != `{"result":true}` {
		t.Errorf("clear without a deck: %d %s", code, got)
	}
}

func TestSlideMarkStateAndLog(t *testing.T) {
	s, f, _, deck := markedDeck(t)
	out := captureSlideLogs(t)
	if stateMark(t, s) != nil {
		t.Fatal("mark before any")
	}
	placeMark(t, s, deck, testMark)
	second := SlideMark{Page: 1, X: 0.1, Y: 0.1, W: 0.2, H: 0.2}
	placeMark(t, s, deck, second)
	if got := stateMark(t, s); got == nil || *got != second {
		t.Fatalf("state: %v", got)
	}
	if want := `{"deck":1,"page":1,"index":0,"x":0.1,"y":0.1,"w":0.2,"h":0.2}`; f.slideMarkSent[1] != want {
		t.Fatalf("page got %s", f.slideMarkSent[1])
	}
	placeMark(t, s, deck, testMark)
	if _, err := s.Slides(t.Context(), "clear_mark", "", ""); err != nil {
		t.Fatal(err)
	}
	log := out.String()
	for _, want := range []string{"action=mark result=ok", "action=clear_mark result=ok", "page=1 ", "index=3"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log must contain %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "0.25") || strings.Contains(log, "0.125") {
		t.Fatal("coordinates in the log:\n" + log)
	}
}

func TestSlideMarkFailedAnswerKeepsTheOldOne(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		break_       func(*fake)
	}{
		{"script error", "unconfirmed", func(f *fake) { f.slideMarkErr = errors.New("SECRET") }},
		{"script false", "unconfirmed", func(f *fake) { f.slideMarkReply = false }},
		{"script page", "page_changed", func(f *fake) { f.slideMarkReply = "page_changed" }},
		{"script share", "not_sharing", func(f *fake) { f.slideMarkReply = "not_sharing" }},
		{"not sharing", "not_sharing", func(f *fake) { f.slideSharing, f.slidePhase = false, "idle" }},
		{"state unreadable", "unconfirmed", func(f *fake) { f.slideStateErr = errors.New("SECRET") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, r, deck := markedDeck(t)
			placeMark(t, s, deck, testMark)
			c.break_(f)
			out, err := s.MarkSlide(t.Context(), "", deck, SlideMark{Page: 1, W: 1, H: 1})
			wantReason(t, out, err, c.reason)
			if got := r.slides.markOn(1); got == nil || *got != testMark {
				t.Fatalf("mark: %v", got)
			}
		})
	}
	s, f, r, deck := markedDeck(t)
	placeMark(t, s, deck, testMark)
	f.slideClearErr = errors.New("SECRET")
	out, err := s.Slides(t.Context(), "clear_mark", "", "")
	wantReason(t, out, err, "unconfirmed")
	if r.slides.markOn(1) == nil {
		t.Fatal("a failed clear dropped the mark")
	}
}

func TestSlideMarkClearedBy(t *testing.T) {
	cmd := func(name string) func(*testing.T, *Service, *fake, *session) {
		return func(t *testing.T, s *Service, _ *fake, _ *session) {
			if _, err := s.Slides(t.Context(), name, "", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	event := func(payload string) func(*testing.T, *Service, *fake, *session) {
		return func(_ *testing.T, s *Service, _ *fake, r *session) { s.handleSlidesEvent(r, payload) }
	}
	upload := func(fail bool) func(*testing.T, *Service, *fake, *session) {
		return func(t *testing.T, s *Service, f *fake, _ *session) {
			deck, err := s.BeginSlidesPages("")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutSlidesPage(1, slideJPEGBytes(t, 32, 18), "", deck); err != nil {
				t.Fatal(err)
			}
			f.slideShowFail = fail
			if _, err := s.FinishSlidesPages(t.Context(), "", deck); (err != nil) != fail {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		kept bool
		do   func(*testing.T, *Service, *fake, *session)
	}{
		"turn":            {false, cmd("next")},
		"edge turn":       {true, cmd("previous")},
		"stop":            {false, cmd("stop")},
		"failed stop":     {true, func(t *testing.T, s *Service, f *fake, r *session) { f.slideStopFails = true; cmd("stop")(t, s, f, r) }},
		"new deck":        {false, upload(false)},
		"failed deck":     {true, upload(true)},
		"idle new deck":   {false, func(t *testing.T, s *Service, f *fake, r *session) { f.slideSharing = false; upload(false)(t, s, f, r) }},
		"page stopped":    {false, event(`{"code":"stopped_by_page"}`)},
		"user stopped":    {false, event(`{"code":"stopped_by_user"}`)},
		"ended otherwise": {false, event(`{"code":"ended_other"}`)},
		"lost":            {false, event(`{"code":"lost","reason":"detached"}`)},
		"detached only":   {true, event(`{"code":"detached"}`)},
		"new share": {false, func(t *testing.T, s *Service, f *fake, r *session) {
			f.slideSharing, f.slidePhase = false, "idle"
			cmd("share")(t, s, f, r)
		}},
		"press while sharing": {false, cmd("share")},
		"already sharing": {true, func(t *testing.T, s *Service, f *fake, r *session) {
			f.slideShareReply = map[string]any{"ok": true, "already": true}
			cmd("share")(t, s, f, r)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, r, deck := markedDeck(t)
			placeMark(t, s, deck, testMark)
			c.do(t, s, f, r)
			r.slides.mu.Lock()
			kept := r.slides.mark != nil
			r.slides.mu.Unlock()
			if kept != c.kept {
				t.Fatalf("mark kept %v, want %v", kept, c.kept)
			}
		})
	}
}

func TestSlideMarkSurvivesAFailedTurn(t *testing.T) {
	for name, c := range map[string]struct {
		restored bool
		break_   func(*fake)
	}{
		"state unreadable": {false, func(f *fake) { f.slideStateErr = errors.New("x") }},
		"load failed":      {true, func(f *fake) { f.slideFailPage = 2 }},
		"write failed":     {true, func(f *fake) { f.slideWriteFails = 1 }},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, r, deck := markedDeck(t)
			placeMark(t, s, deck, testMark)
			c.break_(f)
			f.slideShown = nil
			if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
				t.Fatal(err)
			}
			if got := r.slides.markOn(1); got == nil || *got != testMark {
				t.Fatalf("mark: %v", got)
			}
			if !c.restored {
				return
			}
			last := f.slideShown[len(f.slideShown)-1]
			if last == nil || *last != testMark {
				t.Fatalf("the old page came back without its mark: %v", f.slideShown)
			}
		})
	}
}

func TestSlideMarkLosesToAShareLostWhileInFlight(t *testing.T) {
	s, f, r, deck := markedDeck(t)
	f.slideOnMark = func() { s.handleSlidesEvent(r, `{"code":"lost"}`) }
	out, err := s.MarkSlide(t.Context(), "", deck, testMark)
	wantReason(t, out, err, "not_sharing")
	if r.slides.mark != nil {
		t.Fatal("stale mark stored")
	}
}

func TestSlideMarkAndTurnAtTheSameTime(t *testing.T) {
	s, _, r, deck := markedDeck(t)
	for i := range 200 {
		r.slides.mu.Lock()
		r.slides.current, r.slides.mark = 1, nil
		r.slides.mu.Unlock()
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); _, _ = s.MarkSlide(t.Context(), "", deck, testMark) }()
		go func() { defer wg.Done(); _, _ = s.Slides(t.Context(), "next", "", "") }()
		go func() { defer wg.Done(); r.slides.markOn(r.slides.currentNow()) }()
		wg.Wait()
		r.slides.mu.Lock()
		page, mark := r.slides.current, r.slides.mark
		r.slides.mu.Unlock()
		if page != 2 || mark != nil {
			t.Fatalf("round %d: page %d mark %v", i, page, mark)
		}
	}
}

func TestSlideMarkClearedByLeave(t *testing.T) {
	s, f := slidesService(t, true)
	startRealSlidesMeeting(t, s)
	s.mu.Lock()
	r := s.current
	s.mu.Unlock()
	if _, err := s.slidesSession(false); err != nil {
		t.Fatal(err)
	}
	r.slides.setMark(testMark, r.slides.markGeneration())
	release := make(chan struct{})
	f.onLeave = func() { <-release }
	if _, err := s.Leave(); err != nil {
		t.Fatal(err)
	}
	if r.slides.markOn(1) != nil {
		t.Fatal("mark kept while leaving")
	}
	close(release)
	waitForMeetingState(t, s, Ended)
}

func TestSlideMarkCarriesTheShownDeck(t *testing.T) {
	s, f, r, deck := markedDeck(t)
	f.slideShown, f.slideDecks = nil, nil
	if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
		t.Fatal(err)
	}
	f.slideFailPage = 3
	if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
		t.Fatal(err)
	}
	f.slideSharing, f.slidePhase = false, "idle"
	if _, err := s.Slides(t.Context(), "share", "", ""); err != nil {
		t.Fatal(err)
	}
	if want := []int{deck, deck, deck}; !slices.Equal(f.slideDecks, want) || r.slides.deckShown() != deck {
		t.Fatalf("decks %v, want %v", f.slideDecks, want)
	}
}

func unknownInState(t *testing.T, s *Service) bool {
	t.Helper()
	out, err := s.Slides(t.Context(), "state", "", "")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := out.(map[string]any)
	v, there := m["mark_unknown"]
	if there && v != true {
		t.Fatalf("mark_unknown: %v", v)
	}
	return there
}

func TestSlideMarkUnconfirmed(t *testing.T) {
	lost := errors.New("timed out")
	second := SlideMark{Page: 1, W: 1, H: 1}
	for name, c := range map[string]struct {
		held, clear, unknown bool
		replies              []any
		calls                []string
	}{
		"mark, put back":           {held: true, replies: []any{lost, true}, calls: []string{"mark", "mark"}},
		"mark, put back fails":     {held: true, unknown: true, replies: []any{lost, lost}, calls: []string{"mark", "mark"}},
		"mark, put back refused":   {held: true, unknown: true, replies: []any{false, "page_changed"}, calls: []string{"mark", "mark"}},
		"first mark, cleared":      {replies: []any{lost}, calls: []string{"mark", "clear_mark"}},
		"first mark, clear fails":  {unknown: true, replies: []any{lost}, calls: []string{"mark", "clear_mark"}},
		"clear, put back":          {held: true, clear: true, replies: []any{true}, calls: []string{"clear_mark", "mark"}},
		"clear, put back fails":    {held: true, clear: true, unknown: true, replies: []any{lost}, calls: []string{"clear_mark", "mark"}},
		"clear of nothing, failed": {clear: true, unknown: true, calls: []string{"clear_mark", "clear_mark"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, r, deck := markedDeck(t)
			if c.held {
				placeMark(t, s, deck, testMark)
			}
			f.slideCmds, f.slideMarkSent, f.slideMarkQueue = nil, nil, c.replies
			if c.clear || name == "first mark, clear fails" {
				f.slideClearErr = lost
			}
			var out any
			var err error
			if c.clear {
				out, err = s.Slides(t.Context(), "clear_mark", "", "")
			} else {
				out, err = s.MarkSlide(t.Context(), "", deck, second)
			}
			wantReason(t, out, err, "unconfirmed")
			var calls []string
			for _, cmd := range f.slideCmds {
				if cmd != "state" {
					calls = append(calls, cmd)
				}
			}
			if !slices.Equal(calls, c.calls) {
				t.Fatalf("calls %v, want %v", calls, c.calls)
			}
			if got := r.slides.markOn(1); (got != nil) != c.held || got != nil && *got != testMark {
				t.Fatalf("held mark: %v", got)
			}
			if got := unknownInState(t, s); got != c.unknown {
				t.Fatalf("mark_unknown %v, want %v", got, c.unknown)
			}
		})
	}
}

func TestSlideMarkUnknownEnds(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *Service, int){
		"mark":  func(t *testing.T, s *Service, deck int) { placeMark(t, s, deck, testMark) },
		"clear": func(t *testing.T, s *Service, _ int) { _, _ = s.Slides(t.Context(), "clear_mark", "", "") },
		"turn":  func(t *testing.T, s *Service, _ int) { _, _ = s.Slides(t.Context(), "next", "", "") },
		"stop":  func(t *testing.T, s *Service, _ int) { _, _ = s.Slides(t.Context(), "stop", "", "") },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, _, deck := markedDeck(t)
			f.slideMarkQueue = []any{false}
			f.slideClearErr = errors.New("x")
			if _, err := s.MarkSlide(t.Context(), "", deck, testMark); err != nil || !unknownInState(t, s) {
				t.Fatal("not unknown", err)
			}
			f.slideClearErr = nil
			end(t, s, deck)
			if unknownInState(t, s) {
				t.Fatal("still unknown")
			}
		})
	}
}

func TestSlideMarkUnknownAfterRestoreFailed(t *testing.T) {
	s, f, _, _ := markedDeck(t)
	f.slideWriteFails = 2
	if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
		t.Fatal(err)
	}
	if !unknownInState(t, s) {
		t.Fatal("restore_failed must leave the mark unknown")
	}
}

func TestSlideMarkDroppedWhenTheShareIsFoundGone(t *testing.T) {
	for _, phase := range []string{"idle", "lost"} {
		for name, look := range map[string]func(*testing.T, *Service, *session){
			"state": func(t *testing.T, s *Service, _ *session) { _ = stateMark(t, s) },
			"read": func(_ *testing.T, s *Service, r *session) {
				r.ctx = context.Background()
				r.slides.currentAttempt = 1
				s.readShare(r)
			},
		} {
			t.Run(phase+" "+name, func(t *testing.T) {
				s, f, r, deck := markedDeck(t)
				placeMark(t, s, deck, testMark)
				f.slideSharing, f.slidePhase = false, phase
				look(t, s, r)
				if r.slides.markOn(1) != nil {
					t.Fatal("mark kept")
				}
			})
		}
	}
}
