package meeting

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func commandsBut(f *fake, skip string) []string {
	var out []string
	for _, cmd := range f.slideCmds {
		if cmd != skip {
			out = append(out, cmd)
		}
	}
	return out
}

func TestSlideMarkIsNotPutBackOverAChange(t *testing.T) {
	failed := errors.New("timed out")
	for name, c := range map[string]struct {
		clear   bool
		during  int
		replies []any
		calls   []string
	}{
		"lost during the mark":      {during: 1, replies: []any{failed}, calls: []string{"mark", "clear_mark"}},
		"lost during the put-back":  {during: 2, replies: []any{failed, true}, calls: []string{"mark", "mark", "clear_mark"}},
		"lost, mark still answered": {during: 1, replies: []any{true}, calls: []string{"mark", "clear_mark"}},
		"lost during the clear":     {clear: true, during: 1, calls: []string{"clear_mark", "clear_mark"}},
		"lost during its put-back":  {clear: true, during: 2, replies: []any{true}, calls: []string{"clear_mark", "mark", "clear_mark"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, r, deck := markedDeck(t)
			placeMark(t, s, deck, testMark)
			f.slideCmds, f.slideMarkQueue = nil, c.replies
			seen := 0
			lose := func() {
				if seen++; seen == c.during {
					s.handleSlidesEvent(r, `{"code":"lost"}`)
				}
			}
			f.slideOnMark = lose
			if c.clear {
				f.slideOnClear, f.slideClearErr = lose, failed
				_, _ = s.Slides(t.Context(), "clear_mark", "", "")
			} else {
				_, _ = s.MarkSlide(t.Context(), "", deck, SlideMark{Page: 1, W: 1, H: 1})
			}
			if got := commandsBut(f, "state"); !slices.Equal(got, c.calls) {
				t.Fatalf("calls %v, want %v", got, c.calls)
			}
			if r.slides.markOn(1) != nil || r.slides.markIsUnknown() {
				t.Fatalf("mark %v unknown %v", r.slides.markOn(1), r.slides.markIsUnknown())
			}
		})
	}
}

func TestSlideOldGoneAnswerIsDiscarded(t *testing.T) {
	for _, phase := range []string{"idle", "lost"} {
		for name, read := range map[string]func(*testing.T, *Service, *session){
			"state": func(t *testing.T, s *Service, _ *session) { _ = stateMark(t, s) },
			"read":  func(_ *testing.T, s *Service, r *session) { s.readShare(r) },
		} {
			for _, late := range []bool{true, false} {
				t.Run(phase+" "+name+map[bool]string{true: " arrives late", false: " arrives first"}[late], func(t *testing.T) {
					s, f, r, deck := markedDeck(t)
					r.ctx = context.Background()
					r.slides.currentAttempt, r.slides.attempts, r.slides.confirmed = 1, 1, true
					shareAgain := func() {
						f.slideSharing, f.slidePhase = false, "idle"
						if _, err := s.Slides(t.Context(), "share", "", ""); err != nil {
							t.Fatal(err)
						}
						f.slideSharing, f.slidePhase = true, "sharing"
						placeMark(t, s, deck, testMark)
						r.slides.mu.Lock()
						r.slides.confirmed = true
						r.slides.mu.Unlock()
					}
					f.slideSharing, f.slidePhase = false, phase
					if late {
						f.slideOnState = func() {
							f.slideOnState = nil
							shareAgain()
							f.slideSharing, f.slidePhase = false, phase
						}
						read(t, s, r)
					} else {
						read(t, s, r)
						if r.slides.confirmed || r.slides.markOn(1) != nil {
							t.Fatal("a current answer was not used")
						}
						shareAgain()
					}
					if r.slides.markOn(1) == nil || !r.slides.confirmed {
						t.Fatalf("mark %v confirmed %v", r.slides.markOn(1), r.slides.confirmed)
					}
				})
			}
		}
	}
}

func TestSlidesFinishDoesNotTrustAnOvertakenAnswer(t *testing.T) {
	for _, overtaken := range []bool{true, false} {
		s, f, r, _ := markedDeck(t)
		deck, err := s.BeginSlidesPages("")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PutSlidesPage(1, slideJPEGBytes(t, 32, 18), "", deck); err != nil {
			t.Fatal(err)
		}
		f.slideSharing, f.slidePhase, f.slideCmds = false, "idle", nil
		if overtaken {
			f.slideOnState = func() { s.handleSlidesEvent(r, `{"code":"lost"}`) }
		}
		if _, err := s.FinishSlidesPages(t.Context(), "", deck); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(f.slideCmds, "page:1"); got != overtaken {
			t.Fatalf("overtaken %v, pushed %v: %v", overtaken, got, f.slideCmds)
		}
	}
}

func TestSlideMarkSurvivesAGoneAnswerFromBeforeAReattachment(t *testing.T) {
	for name, read := range map[string]func(*testing.T, *Service, *session){
		"state": func(t *testing.T, s *Service, _ *session) { _ = stateMark(t, s) },
		"read":  func(_ *testing.T, s *Service, r *session) { s.readShare(r) },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, r, deck := markedDeck(t)
			r.ctx = context.Background()
			r.slides.currentAttempt, r.slides.confirmed = 1, true
			f.slideSharing, f.slidePhase = false, "lost"
			f.slideOnState = func() {
				f.slideOnState = nil
				f.slideSharing, f.slidePhase = true, "sharing"
				placeMark(t, s, deck, testMark)
				f.slideSharing, f.slidePhase = false, "lost"
			}
			read(t, s, r)
			if r.slides.currentAttempt != 1 || r.slides.markOn(1) == nil || !r.slides.confirmed {
				t.Fatalf("attempt %d mark %v confirmed %v", r.slides.currentAttempt, r.slides.markOn(1), r.slides.confirmed)
			}
		})
	}
}
