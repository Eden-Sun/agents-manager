package meeting

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
)

type SlideMark = struct {
	Page  int     `json:"page"`
	Index int     `json:"index"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

func validSlideMark(m SlideMark) bool {
	const slack, least = 1e-6, 0.01
	for _, v := range []float64{m.X, m.Y, m.W, m.H} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return m.Page >= 1 && m.Index >= 0 && m.X >= -slack && m.Y >= -slack && m.W >= least-slack && m.H >= least-slack &&
		m.X+m.W <= 1+slack && m.Y+m.H <= 1+slack
}

func parseSlideMark(page, index, box json.RawMessage) (SlideMark, bool) {
	var m SlideMark
	if json.Unmarshal(page, &m.Page) != nil {
		return m, false
	}
	if len(index) > 0 && json.Unmarshal(index, &m.Index) != nil {
		return m, false
	}
	var b struct{ X, Y, W, H *float64 }
	d := json.NewDecoder(bytes.NewReader(box))
	d.DisallowUnknownFields()
	if d.Decode(&b) != nil || b.X == nil || b.Y == nil || b.W == nil || b.H == nil {
		return m, false
	}
	m.X, m.Y, m.W, m.H = *b.X, *b.Y, *b.W, *b.H
	return m, validSlideMark(m)
}

func (p *slidePages) dropMarkLocked() {
	p.mark = nil
	p.markGen++
}

func (p *slidePages) dropMark() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropMarkLocked()
}

func (p *slidePages) markOn(page int) *SlideMark {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.mark == nil || p.mark.Page != page {
		return nil
	}
	m := *p.mark
	return &m
}

func (p *slidePages) markGeneration() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.markGen
}

func (p *slidePages) setMark(m SlideMark, gen uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.markGen != gen {
		return false
	}
	p.mark = &m
	return true
}

func (s *Service) MarkSlide(ctx context.Context, meetingID string, deck int, mark SlideMark) (any, error) {
	if deck <= 0 || !validSlideMark(mark) {
		return nil, ErrInvalid
	}
	unlock := s.lockSlides(false)
	defer unlock()
	r, err := s.slidesSession(false)
	if err != nil {
		return nil, err
	}
	if err := slidesMeetingErr(r, meetingID); err != nil {
		return nil, err
	}
	pages := r.slides
	if pages.staleDeck(deck) {
		return nil, ErrDeckChanged
	}
	done := func(reason string) (any, error) {
		result := reason
		if result == "" {
			result = "ok"
		}
		s.slideLog(r, "mark", result, nil, false, false, "", []any{"index", mark.Index})
		if reason != "" {
			return map[string]any{"ok": false, "reason": reason}, nil
		}
		return true, nil
	}
	if mark.Page != pages.currentNow() {
		return done("page_changed")
	}
	if err := s.turnAllowed(ctx, r); err == ErrChanged {
		return nil, ErrChanged
	} else if err != nil {
		return done(err.Error())
	}
	gen := pages.markGeneration()
	payload, err := json.Marshal(mark)
	if err != nil {
		return nil, err
	}
	out, err := s.cfg.Joiner.Slides(ctx, r.view.ID, "mark", string(payload))
	if slidesJoinerErr(err) == ErrChanged {
		return nil, ErrChanged
	}
	if err == nil && (out == "page_changed" || out == "not_sharing") {
		return done(out.(string))
	}
	if ok, _ := out.(bool); err != nil || !ok {
		return done(errSlideUnconfirmed.Error())
	}
	if !pages.setMark(mark, gen) {
		return done(errSlideNotSharing.Error())
	}
	return done("")
}

func (s *Service) clearScriptMark(ctx context.Context, meetingID string) error {
	out, err := s.cfg.Joiner.Slides(ctx, meetingID, "clear_mark", "")
	if slidesJoinerErr(err) == ErrChanged {
		return ErrChanged
	}
	if ok, _ := out.(bool); err != nil || !ok {
		return errSlideUnconfirmed
	}
	return nil
}
