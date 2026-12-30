package meeting

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	"sync"
	"unicode/utf8"
)

const (
	maxSlidePages     = 100
	maxSlidePageBytes = 1 << 20
	maxSlideTotal     = 60 << 20
	maxSlideWidth     = 1280
	maxSlideHeight    = 720
)

type slidePages struct {
	mu           sync.Mutex
	pending      [][]byte
	pendingBytes int
	shown        [][]byte
	current      int
}

func newSlidePages() *slidePages {
	return &slidePages{}
}

func validSlideJPEG(jpeg []byte) bool {
	if len(jpeg) < 4 || len(jpeg) > maxSlidePageBytes {
		return false
	}
	if jpeg[0] != 0xFF || jpeg[1] != 0xD8 || jpeg[2] != 0xFF {
		return false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(jpeg))
	if err != nil || format != "jpeg" {
		return false
	}
	return cfg.Width > 0 && cfg.Width <= maxSlideWidth && cfg.Height > 0 && cfg.Height <= maxSlideHeight
}

func (p *slidePages) begin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = nil
	p.pendingBytes = 0
}

func (p *slidePages) put(n int, jpeg []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n != len(p.pending)+1 || n > maxSlidePages || !validSlideJPEG(jpeg) {
		return ErrInvalid
	}
	if p.pendingBytes+len(jpeg) > maxSlideTotal {
		return ErrInvalid
	}
	cp := make([]byte, len(jpeg))
	copy(cp, jpeg)
	p.pending = append(p.pending, cp)
	p.pendingBytes += len(cp)
	return nil
}

func (p *slidePages) finish() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pending) == 0 {
		return 0, ErrInvalid
	}
	p.shown = p.pending
	p.pending = nil
	p.pendingBytes = 0
	p.current = 1
	return len(p.shown), nil
}

func (p *slidePages) snapshot() ([][]byte, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shown, p.current
}

func (p *slidePages) restore(shown [][]byte, current int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shown = shown
	p.current = current
	if p.current < 1 {
		p.current = 1
	}
	if len(p.shown) == 0 {
		p.current = 0
	}
}

func (p *slidePages) page() ([]byte, int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.shown) == 0 || p.current < 1 || p.current > len(p.shown) {
		return nil, 0, false
	}
	return p.shown[p.current-1], p.current, true
}

func (p *slidePages) turn(delta int) ([]byte, int, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.shown) == 0 {
		return nil, 0, false, ErrInvalid
	}
	next := p.current + delta
	if next < 1 {
		next = 1
	}
	if next > len(p.shown) {
		next = len(p.shown)
	}
	if next == p.current {
		return p.shown[p.current-1], p.current, false, nil
	}
	p.current = next
	return p.shown[next-1], next, true, nil
}

func (p *slidePages) revert(to int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if to >= 1 && to <= len(p.shown) {
		p.current = to
	}
}

func (p *slidePages) counts() (pages int, current int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.shown), p.current
}

func (p *slidePages) clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = nil
	p.pendingBytes = 0
	p.shown = nil
	p.current = 0
}

func (p *slidePages) resetToFirst() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.shown) > 0 {
		p.current = 1
	}
}

func (s *Service) slidesSession(forState bool) (*session, error) {
	if !s.cfg.Slides {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.current
	if r == nil || r.view.State == Ended || r.view.State == Failed {
		return nil, ErrState
	}
	if !forState && (r.view.State != InMeeting || !r.view.Ready) {
		return nil, ErrState
	}
	if r.slides == nil {
		r.slides = newSlidePages()
	}
	return r, nil
}

func (s *Service) BeginSlidesPages() error {
	r, err := s.slidesSession(false)
	if err != nil {
		return err
	}
	r.slides.begin()
	return nil
}

func (s *Service) PutSlidesPage(n int, jpeg []byte) error {
	r, err := s.slidesSession(false)
	if err != nil {
		return err
	}
	return r.slides.put(n, jpeg)
}

func (s *Service) FinishSlidesPages(ctx context.Context) (int, error) {
	r, err := s.slidesSession(false)
	if err != nil {
		return 0, err
	}
	prevShown, prevCurrent := r.slides.snapshot()
	n, err := r.slides.finish()
	if err != nil {
		return 0, err
	}
	sharing, serr := s.slidesSharing(ctx)
	if serr != nil {
		r.slides.restore(prevShown, prevCurrent)
		return 0, ErrInvalid
	}
	if sharing {
		jpeg, cur, ok := r.slides.page()
		loaded, loadErr := false, error(nil)
		if ok {
			loaded, loadErr = s.cfg.Joiner.ShowSlide(ctx, cur, jpeg)
		}
		if !ok || loadErr != nil || !loaded {
			r.slides.restore(prevShown, prevCurrent)
			return 0, ErrInvalid
		}
	}
	return n, nil
}

func (s *Service) slidesSharing(ctx context.Context) (bool, error) {
	out, err := s.cfg.Joiner.Slides(ctx, "state", "")
	if err != nil {
		return false, err
	}
	m, _ := out.(map[string]any)
	sharing, _ := m["sharing"].(bool)
	return sharing, nil
}

func (s *Service) Slides(ctx context.Context, cmd string, label string) (any, error) {
	r, err := s.slidesSession(cmd == "state")
	if err != nil {
		return nil, err
	}
	pages := r.slides
	switch cmd {
	case "next", "previous":
		delta := 1
		if cmd == "previous" {
			delta = -1
		}
		current := pages.currentNow()
		jpeg, cur, moved, terr := pages.turn(delta)
		if terr != nil {
			return nil, terr
		}
		if moved {
			sharing, serr := s.slidesSharing(ctx)
			if serr != nil {
				pages.revert(current)
				return map[string]any{"ok": false, "reason": "load_failed"}, nil
			}
			if sharing {
				loaded, serr := s.cfg.Joiner.ShowSlide(ctx, cur, jpeg)
				if serr != nil || !loaded {
					pages.revert(current)
					return map[string]any{"ok": false, "reason": "load_failed"}, nil
				}
			}
		}
		return true, nil
	case "share":
		if label != "" && utf8.RuneCountInString(label) > 200 {
			return nil, ErrInvalid
		}
		if _, _, ok := pages.page(); !ok {
			return nil, ErrInvalid
		}
		pages.resetToFirst()
		jpeg, cur, ok := pages.page()
		if !ok {
			return nil, ErrInvalid
		}
		loaded, serr := s.cfg.Joiner.ShowSlide(ctx, cur, jpeg)
		if serr != nil || !loaded {
			return map[string]any{"ok": false, "reason": "load_failed"}, nil
		}
		return s.cfg.Joiner.Slides(ctx, "share", label)
	case "stop", "buttons":
		return s.cfg.Joiner.Slides(ctx, cmd, label)
	case "state":
		out, serr := s.cfg.Joiner.Slides(ctx, "state", "")
		if serr != nil {
			return nil, serr
		}
		m, _ := out.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		count, current := pages.counts()
		m["pages"] = count
		m["page"] = current
		return m, nil
	default:
		return nil, ErrInvalid
	}
}

func (p *slidePages) currentNow() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current
}
