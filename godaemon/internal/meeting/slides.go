package meeting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"image"
	_ "image/jpeg"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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
	mu             sync.Mutex
	deck           int
	shownDeck      int
	closed         bool
	screenUnknown  bool
	pending        [][]byte
	pendingBytes   int
	shown          [][]byte
	current        int
	mark           *SlideMark
	markGen        uint64
	markUnknown    bool
	sharingSince   time.Time
	framesSent     int64
	turns          int
	active         bool
	lastConns      int64
	events         []time.Time
	dropped        int64
	attempts       int
	currentAttempt int
	pressing       bool
	finalFrames    int64
	share          int64
	shareAttempts  map[int64]int
	lastPhase      string
	confirmed      bool
	overAttempt    int
	revived        int
	queue          *slideEventQueue
}

type slideEventQueue struct {
	ch       chan string
	overflow atomic.Int64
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

func (p *slidePages) begin() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = nil
	p.pendingBytes = 0
	p.deck++
	return p.deck
}

func (p *slidePages) deckErr(deck int) error {
	if deck > 0 && deck != p.deck {
		return ErrDeckChanged
	}
	return nil
}

func (p *slidePages) put(n int, jpeg []byte, deck int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.deckErr(deck); err != nil {
		return err
	}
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

func (p *slidePages) finish(deck int) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.deckErr(deck); err != nil {
		return 0, err
	}
	if len(p.pending) == 0 {
		return 0, ErrInvalid
	}
	p.shown = p.pending
	p.pending = nil
	p.pendingBytes = 0
	p.current = 1
	return len(p.shown), nil
}

func (p *slidePages) markShown() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shownDeck = p.deck
}

func (p *slidePages) setScreenUnknown(v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.screenUnknown = v
}

func (p *slidePages) screenIsUnknown() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.screenUnknown
}

func (p *slidePages) staleDeck(deck int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return deck > 0 && deck != p.shownDeck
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
	p.deck = 0
	p.shownDeck = 0
	p.screenUnknown = false
	p.pending = nil
	p.pendingBytes = 0
	p.shown = nil
	p.current = 0
	p.dropMarkLocked()
}

func (p *slidePages) resetToFirst() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.shown) > 0 {
		p.current = 1
	}
}

func (s *Service) startSlidesQueue(r *session) {
	if r.slides.queue != nil {
		return
	}
	q := &slideEventQueue{ch: make(chan string, 256)}
	r.slides.queue = q
	s.slideQueue.Store(q)
	go s.pumpSlidesEvents(q, r)
}

func (s *Service) pumpSlidesEvents(q *slideEventQueue, r *session) {
	defer gosafe.Recover("meeting slides events")
	for {
		select {
		case payload := <-q.ch:
			s.handleSlidesEventSafely(r, payload)
		case <-r.done:
			for {
				select {
				case payload := <-q.ch:
					s.handleSlidesEventSafely(r, payload)
				default:
					return
				}
			}
		}
	}
}

func (s *Service) handleSlidesEventSafely(r *session, payload string) {
	defer gosafe.Recover("meeting slides events")
	s.handleSlidesEventMode(r, payload, true)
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
		s.startSlidesQueue(r)
	}
	return r, nil
}

func (s *Service) lockSlides(stop bool) func() {
	if !stop {
		s.slideMu.Lock()
		return s.slideMu.Unlock
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s.slideMu.TryLock() {
			return s.slideMu.Unlock
		}
		if time.Now().After(deadline) {
			return func() {}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func slideErrResult(err error) string {
	if errors.Is(err, ErrInvalid) {
		return "invalid"
	}
	if errors.Is(err, ErrState) {
		return "state"
	}
	if errors.Is(err, ErrChanged) {
		return "meeting_changed"
	}
	if errors.Is(err, ErrDeckChanged) {
		return "deck_changed"
	}
	return "other"
}

func slidesMeetingErr(r *session, meetingID string) error {
	if meetingID != "" && meetingID != r.view.ID {
		return ErrChanged
	}
	return nil
}

func slidesJoinerErr(err error) error {
	if err == nil {
		return nil
	}
	var coded interface{ Problem() (string, string) }
	if errors.As(err, &coded) {
		if code, _ := coded.Problem(); code == ErrChanged.Error() {
			return ErrChanged
		}
	}
	return err
}

func slideNum(m map[string]any, key string) int {
	if f, ok := m[key].(float64); ok {
		return int(f)
	}
	if i, ok := m[key].(int); ok {
		return i
	}
	return 0
}

func slideShareResult(out any, err error) (string, int, bool) {
	if err != nil {
		return "other", 0, false
	}
	m, _ := out.(map[string]any)
	if m == nil {
		return "other", 0, false
	}
	candidates := slideNum(m, "candidates")
	already, _ := m["already"].(bool)
	if okv, _ := m["ok"].(bool); okv {
		if already {
			return "already", candidates, already
		}
		return "ok", candidates, already
	}
	switch reason, _ := m["reason"].(string); reason {
	case "not_found", "not_unique", "disabled", "wait", "page_reset", "load_failed":
		return reason, candidates, already
	}
	return "other", candidates, already
}

func slideLogLine(id, action, result string, page, pages, attempt int, candidates *int, already, labelled bool, label string, extra []any) {
	attrs := []any{"meeting", id, "action", action, "result", result, "attempt", attempt, "page", page, "pages", pages, "labelled", labelled}
	if candidates != nil {
		attrs = append(attrs, "candidates", *candidates)
	}
	if action == "share" {
		attrs = append(attrs, "already", already)
	}
	attrs = append(attrs, extra...)
	slog.Info("meeting: slides", attrs...)
}

func (s *Service) slideLog(r *session, action, result string, candidates *int, already, labelled bool, rest ...any) {
	label := ""
	var extra []any
	if len(rest) > 0 {
		label, _ = rest[0].(string)
	}
	if len(rest) > 1 {
		extra, _ = rest[1].([]any)
	}
	count, current := r.slides.counts()
	r.slides.mu.Lock()
	attempt := r.slides.currentAttempt
	r.slides.mu.Unlock()
	slideLogLine(r.view.ID, action, result, current, count, attempt, candidates, already, labelled, label, extra)
}

func (s *Service) BeginSlidesPages(meetingID string) (int, error) {
	unlock := s.lockSlides(false)
	defer unlock()
	r, err := s.slidesSession(false)
	if err != nil {
		s.mu.Lock()
		id := ""
		if s.current != nil {
			id = s.current.view.ID
		}
		s.mu.Unlock()
		slideLogLine(id, "begin", slideErrResult(err), 0, 0, 0, nil, false, false, "", nil)
		return 0, err
	}
	if err := slidesMeetingErr(r, meetingID); err != nil {
		s.slideLog(r, "begin", slideErrResult(err), nil, false, false)
		return 0, err
	}
	deck := r.slides.begin()
	s.slideLog(r, "begin", "ok", nil, false, false)
	return deck, nil
}

func (s *Service) PutSlidesPage(n int, jpeg []byte, meetingID string, deck int) error {
	r, err := s.slidesSession(false)
	if err != nil {
		return err
	}
	if err := slidesMeetingErr(r, meetingID); err != nil {
		return err
	}
	return r.slides.put(n, jpeg, deck)
}

func (s *Service) FinishSlidesPages(ctx context.Context, meetingID string, deck int) (int, error) {
	unlock := s.lockSlides(false)
	defer unlock()
	r, err := s.slidesSession(false)
	if err != nil {
		s.mu.Lock()
		id := ""
		if s.current != nil {
			id = s.current.view.ID
		}
		s.mu.Unlock()
		slideLogLine(id, "finish", slideErrResult(err), 0, 0, 0, nil, false, false, "", nil)
		return 0, err
	}
	if err := slidesMeetingErr(r, meetingID); err != nil {
		s.slideLog(r, "finish", slideErrResult(err), nil, false, false)
		return 0, err
	}
	prevShown, prevCurrent := r.slides.snapshot()
	n, err := r.slides.finish(deck)
	if err != nil {
		s.slideLog(r, "finish", slideErrResult(err), nil, false, false)
		return 0, err
	}
	before := r.slides.stamp()
	sharing, phase, _, serr := s.slideStateInfo(ctx, r.view.ID)
	sharing = sharing || phase == "starting" || phase == "sharing" || phase == "unknown" || r.slides.stamp() != before
	if serr != nil {
		r.slides.restore(prevShown, prevCurrent)
		serr = slidesJoinerErr(serr)
		s.slideLog(r, "finish", slideErrResult(serr), nil, false, false)
		if serr == ErrChanged {
			return 0, ErrChanged
		}
		return 0, ErrInvalid
	}
	if sharing {
		jpeg, cur, ok := r.slides.page()
		loaded, loadErr := false, error(nil)
		if ok {
			loaded, loadErr = s.cfg.Joiner.ShowSlide(ctx, r.view.ID, cur, jpeg, SlideShow{Deck: r.slides.deckNewest()})
			loadErr = slidesJoinerErr(loadErr)
		}
		if !ok || loadErr != nil || !loaded {
			r.slides.restore(prevShown, prevCurrent)
			if loadErr == ErrChanged {
				s.slideLog(r, "finish", "meeting_changed", nil, false, false)
				return 0, ErrChanged
			}
			var extra []any
			if ok {
				extra = []any{"restored", s.restoreFinish(ctx, r)}
			}
			s.slideLog(r, "finish", "invalid", nil, false, false, "", extra)
			return 0, ErrInvalid
		}
	}
	stale := r.slides.markOn(prevCurrent) != nil
	r.slides.dropMark()
	if stale && !sharing {
		_ = s.clearScriptMark(ctx, r.view.ID)
	}
	r.slides.markShown()
	if sharing {
		r.slides.setScreenUnknown(false)
	}
	s.slideLog(r, "finish", "ok", nil, false, false)
	return n, nil
}

type slideTurn struct {
	requested int
	load      string
	frames    int
	decodeMs  int64
	restored  bool
}

func (t slideTurn) attrs(size int, ok bool) []any {
	return []any{"bytes", size, "decode_ms", t.decodeMs, "ok", ok, "requested", t.requested, "load", t.load, "frames_after", t.frames, "restored", t.restored}
}

var (
	errSlideUnconfirmed = errors.New("unconfirmed")
	errSlideNotSharing  = errors.New("not_sharing")
	errSlideLoad        = errors.New("load_failed")
	errSlideWrite       = errors.New("write_failed")
)

const slideTurnBudget = 1500 * time.Millisecond

func (s *Service) turnAllowed(ctx context.Context, r *session) error {
	sharing, phase, _, err := s.slideStateInfo(ctx, r.view.ID)
	if err == ErrChanged {
		return ErrChanged
	}
	if err != nil {
		return errSlideUnconfirmed
	}
	if !sharing && phase != "starting" && phase != "sharing" && phase != "unknown" {
		return errSlideNotSharing
	}
	return nil
}

func (s *Service) deliverSlide(ctx context.Context, r *session, jpeg []byte, turn *slideTurn) error {
	if err := s.turnAllowed(ctx, r); err != nil {
		return err
	}
	started := time.Now()
	loaded, err := s.cfg.Joiner.ShowSlide(ctx, r.view.ID, turn.requested, jpeg, SlideShow{Deck: r.slides.deckShown()})
	turn.decodeMs = time.Since(started).Milliseconds()
	turn.load = "ok"
	if err = slidesJoinerErr(err); err != nil || !loaded {
		turn.load = "failed"
		if err == ErrChanged {
			return ErrChanged
		}
		return errSlideLoad
	}
	frames, err := s.writeTurnFrame(ctx, r, slideTurnBudget-time.Since(started))
	turn.frames = frames
	return err
}

func (s *Service) writeTurnFrame(ctx context.Context, r *session, budget time.Duration) (int, error) {
	if budget <= 0 {
		return -1, errSlideWrite
	}
	out, err := s.cfg.Joiner.Slides(ctx, r.view.ID, "written", strconv.FormatInt(budget.Milliseconds(), 10))
	if err = slidesJoinerErr(err); err == ErrChanged {
		return -1, ErrChanged
	}
	m, _ := out.(map[string]any)
	if written, _ := m["written"].(bool); err != nil || !written {
		return -1, errSlideWrite
	}
	frames := -1
	if n, ok := m["frames"].(float64); ok {
		frames = int(max(-1, min(n, 1000000)))
	}
	return frames, nil
}

func (s *Service) restoreSlide(ctx context.Context, r *session, page int, jpeg []byte) bool {
	_, _ = s.cfg.Joiner.Slides(ctx, r.view.ID, "invalidate", "")
	loaded, err := s.cfg.Joiner.ShowSlide(ctx, r.view.ID, page, jpeg, SlideShow{Deck: r.slides.deckShown(), Mark: r.slides.markOn(page)})
	if err != nil || !loaded {
		return false
	}
	_, err = s.writeTurnFrame(ctx, r, slideTurnBudget)
	return err == nil
}

func (s *Service) restoreFinish(ctx context.Context, r *session) bool {
	jpeg, page, ok := r.slides.page()
	restored := ok && s.restoreSlide(ctx, r, page, jpeg)
	if !ok {
		_, _ = s.cfg.Joiner.Slides(ctx, r.view.ID, "invalidate", "")
	}
	if !restored {
		r.slides.setScreenUnknown(true)
	}
	r.slides.setMarkUnknown(!restored)
	return restored
}

func (s *Service) slideStateInfo(ctx context.Context, meetingID string) (bool, string, string, error) {
	out, err := s.cfg.Joiner.Slides(ctx, meetingID, "state", "")
	if err != nil {
		return false, "", "", slidesJoinerErr(err)
	}
	m, _ := out.(map[string]any)
	sharing, _ := m["sharing"].(bool)
	phase, _ := m["phase"].(string)
	ended, _ := m["ended"].(string)
	return sharing, phase, ended, nil
}

func (s *Service) Slides(ctx context.Context, cmd string, label string, meetingID string, deck ...int) (any, error) {
	switch cmd {
	case "share", "next", "previous":
		unlock := s.lockSlides(false)
		defer unlock()
	case "stop":
		unlock := s.lockSlides(true)
		defer unlock()
	case "clear_mark":
		unlock := s.lockSlides(false)
		defer unlock()
	}
	r, err := s.slidesSession(cmd == "state")
	if err != nil {
		return nil, err
	}
	if err := slidesMeetingErr(r, meetingID); err != nil {
		return nil, err
	}
	pages := r.slides
	if cmd != "stop" && cmd != "no_share" && len(deck) > 0 && pages.staleDeck(deck[0]) {
		return nil, ErrDeckChanged
	}
	switch cmd {
	case "next", "previous":
		delta := 1
		if cmd == "previous" {
			delta = -1
		}
		previous, current, _ := pages.page()
		jpeg, cur, moved, terr := pages.turn(delta)
		if terr != nil {
			s.slideLog(r, cmd, slideErrResult(terr), nil, false, false)
			return nil, terr
		}
		if !moved {
			if err := s.turnAllowed(ctx, r); err == ErrChanged {
				s.slideLog(r, cmd, "meeting_changed", nil, false, false)
				return nil, ErrChanged
			} else if err != nil {
				s.slideLog(r, cmd, err.Error(), nil, false, false)
				return map[string]any{"ok": false, "reason": err.Error()}, nil
			}
			s.slideLog(r, cmd, "edge", nil, false, false)
			return true, nil
		}
		turn := slideTurn{requested: cur, load: "none", frames: -1}
		if err := s.deliverSlide(ctx, r, jpeg, &turn); err != nil {
			pages.revert(current)
			result := err.Error()
			if err == ErrChanged {
				result = "meeting_changed"
			} else if turn.load != "none" {
				turn.restored = s.restoreSlide(ctx, r, current, previous)
				if !turn.restored {
					result = "restore_failed"
					pages.setScreenUnknown(true)
				}
				pages.setMarkUnknown(!turn.restored)
			}
			s.slideLog(r, cmd, result, nil, false, false, "", turn.attrs(len(jpeg), false))
			if err == ErrChanged {
				return nil, ErrChanged
			}
			return map[string]any{"ok": false, "reason": result}, nil
		}
		pages.mu.Lock()
		pages.turns++
		pages.screenUnknown = false
		pages.dropMarkLocked()
		pages.mu.Unlock()
		s.slideLog(r, cmd, "ok", nil, false, false, "", turn.attrs(len(jpeg), true))
		if turn.frames <= 0 {
			return map[string]any{"ok": true, "sent": false}, nil
		}
		return true, nil
	case "share":
		labelled := label != ""
		if labelled && utf8.RuneCountInString(label) > 200 {
			s.slideLog(r, "share", "invalid", nil, false, labelled, label)
			return nil, ErrInvalid
		}
		if _, _, ok := pages.page(); !ok {
			s.slideLog(r, "share", "invalid", nil, false, labelled, label)
			return nil, ErrInvalid
		}
		sharingNow, phase, ended, serr := s.slideStateInfo(ctx, r.view.ID)
		if serr == ErrChanged {
			s.slideLog(r, "share", "meeting_changed", nil, false, labelled, label)
			return nil, ErrChanged
		}
		bumpAttempt := func(result string, already bool) {
			pages.mu.Lock()
			defer pages.mu.Unlock()
			pages.pressing = false
			if result == "ok" && !already {
				pages.attempts++
				pages.currentAttempt = pages.attempts
				pages.dropMarkLocked()
			}
		}
		press := func() (any, error) {
			pages.mu.Lock()
			pages.pressing = true
			pages.mu.Unlock()
			return s.cfg.Joiner.Slides(ctx, r.view.ID, "share", label)
		}
		if serr == nil && (sharingNow || phase == "starting" || phase == "sharing" || phase == "unknown") {
			out, serr := press()
			serr = slidesJoinerErr(serr)
			result, candidates, already := slideShareResult(out, serr)
			bumpAttempt(result, already)
			s.slideLog(r, "share", result, &candidates, already, labelled, label)
			return out, serr
		}
		switch ended {
		case "stopped_by_page", "detached", "replaced", "ended_other":
		default:
			pages.resetToFirst()
		}
		jpeg, cur, ok := pages.page()
		if !ok {
			s.slideLog(r, "share", "invalid", nil, false, labelled, label)
			return nil, ErrInvalid
		}
		loaded, serr := s.cfg.Joiner.ShowSlide(ctx, r.view.ID, cur, jpeg, SlideShow{Deck: pages.deckShown()})
		serr = slidesJoinerErr(serr)
		if serr == ErrChanged {
			s.slideLog(r, "share", "meeting_changed", nil, false, labelled, label)
			return nil, ErrChanged
		}
		if serr != nil || !loaded {
			s.slideLog(r, "share", "load_failed", nil, false, labelled, label)
			return map[string]any{"ok": false, "reason": "load_failed"}, nil
		}
		pages.setScreenUnknown(false)
		pages.dropMark()
		out, serr := press()
		serr = slidesJoinerErr(serr)
		result, candidates, already := slideShareResult(out, serr)
		bumpAttempt(result, already)
		s.slideLog(r, "share", result, &candidates, already, labelled, label)
		return out, serr
	case "stop":
		out, serr := s.cfg.Joiner.Slides(ctx, r.view.ID, cmd, label)
		serr = slidesJoinerErr(serr)
		result := "ok"
		if serr != nil {
			result = "other"
		}
		if stopped, _ := out.(bool); stopped && serr == nil {
			pages.setScreenUnknown(false)
			pages.dropMark()
		}
		s.slideLog(r, "stop", result, nil, false, false)
		return out, serr
	case "clear_mark":
		gen := pages.markGeneration()
		held := pages.markOn(pages.currentNow())
		if err := s.clearScriptMark(ctx, r.view.ID); err == ErrChanged {
			return nil, ErrChanged
		} else if err != nil {
			s.putMarkBack(ctx, r, held, gen)
			s.slideLog(r, cmd, err.Error(), nil, false, false, "", []any{"index", 0})
			return map[string]any{"ok": false, "reason": err.Error()}, nil
		}
		index := 0
		if held != nil {
			index = held.Index
		}
		pages.dropMark()
		s.slideLog(r, cmd, "ok", nil, false, false, "", []any{"index", index})
		return true, nil
	case "no_share":
		s.slideLog(r, "no_share", "ok", nil, false, false)
		return true, nil
	case "buttons":
		out, serr := s.cfg.Joiner.Slides(ctx, r.view.ID, cmd, label)
		return out, slidesJoinerErr(serr)
	case "state":
		before := pages.stamp()
		out, serr := s.cfg.Joiner.Slides(ctx, r.view.ID, "state", "")
		if serr != nil {
			return nil, slidesJoinerErr(serr)
		}
		m, _ := out.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		s.slidePhaseLog(r, m["phase"], before)
		count, current := pages.counts()
		m["pages"] = count
		m["page"] = current
		m["mark"] = pages.markOn(current)
		if pages.markIsUnknown() {
			m["mark_unknown"] = true
		}
		if pages.screenIsUnknown() {
			m["screen_unknown"] = true
		}
		return m, nil
	default:
		return nil, ErrInvalid
	}
}

var (
	slidePhases        = map[string]bool{"idle": true, "starting": true, "sharing": true, "unknown": true, "lost": true}
	slideSignaling     = map[string]bool{"stable": true, "have-local-offer": true, "have-remote-offer": true, "have-local-pranswer": true, "have-remote-pranswer": true, "closed": true}
	slideICEStates     = map[string]bool{"new": true, "checking": true, "connected": true, "completed": true, "failed": true, "disconnected": true, "closed": true}
	slideConnStates    = map[string]bool{"new": true, "connecting": true, "connected": true, "disconnected": true, "failed": true, "closed": true}
	slideFinalResults  = map[string]bool{"ok": true, "gone": true, "timeout": true, "error": true, "no_rtp": true}
	slideToastRoleKind = map[string]bool{"alert": true, "status": true}
)

func slideAllowed(list map[string]bool, value string) string {
	if list[value] {
		return value
	}
	return "other"
}

func slideMeasure(p *int64, max int64) int64 {
	if p == nil || *p < 0 {
		return -1
	}
	return min(*p, max)
}

func slideStopAt(value string) string {
	if len(value) > 80 || strings.Trim(value, "0123456789:,") != "" {
		return ""
	}
	return value
}

func (s *Service) slidePhaseLog(r *session, value any, before slideStamp) {
	phase, ok := value.(string)
	if !ok {
		return
	}
	phase = slideAllowed(slidePhases, phase)
	p := r.slides
	p.mu.Lock()
	if p.stampLocked() != before {
		p.mu.Unlock()
		return
	}
	from := p.lastPhase
	if from == "" {
		from = "idle"
	}
	p.lastPhase = phase
	p.confirm(phase)
	attempt := p.currentAttempt
	p.mu.Unlock()
	if from != phase {
		slog.Info("meeting: slides", "meeting", r.view.ID, "attempt", attempt, "action", "phase", "from", from, "to", phase)
	}
}

func (p *slidePages) currentNow() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current
}

var slideEventCodes = map[string]bool{
	"asked": true, "attached": true, "detached": true, "replaced": true,
	"stopped_by_page": true, "stopped_by_user": true, "ended_other": true,
	"muted": true, "unmuted": true, "constraints_failed": true,
	"page_error": true, "sending": true, "conn": true, "clone_stopped": true, "lost": true, "reattached": true, "after_press": true,
	"stop_info": true, "stop_final": true, "toast": true,
}

var slideRateLimitedCodes = map[string]bool{
	"muted": true, "unmuted": true, "conn": true,
	"constraints_failed": true, "page_error": true, "sending": true, "asked": true,
}

var slideErrNames = map[string]bool{
	"NotAllowedError": true, "NotFoundError": true, "OverconstrainedError": true,
	"NotReadableError": true, "AbortError": true, "SecurityError": true,
	"TypeError": true, "InvalidStateError": true, "UnknownError": true,
}

type slideEventPayload struct {
	Code            string `json:"code"`
	Result          string `json:"result"`
	Why             string `json:"why"`
	Name            string `json:"name"`
	Frames          *int64 `json:"frames"`
	Width           *int64 `json:"width"`
	Height          *int64 `json:"height"`
	Connections     *int64 `json:"connections"`
	ControlExists   *bool  `json:"controlExists"`
	ControlDisabled *bool  `json:"controlDisabled"`
	ControlPressed  *bool  `json:"controlPressed"`
	Bytes           *int64 `json:"bytes"`
	Written         *int64 `json:"written"`
	WriteFailures   *int64 `json:"writeFailures"`
	WriteError      string `json:"writeError"`
	Visible         *bool  `json:"visible"`
	State           string `json:"state"`
	Reason          string `json:"reason"`
	Asked           *bool  `json:"asked"`
	Pressed         *bool  `json:"pressed"`
	PressedBefore   *bool  `json:"pressed_before"`
	ToolbarExists   *bool  `json:"toolbar_exists"`
	StopAt          string `json:"stopAt"`
	Signaling       string `json:"signaling"`
	ICE             string `json:"ice"`
	Connection      string `json:"connection"`
	Senders         *int64 `json:"senders"`
	GrantAttachMs   *int64 `json:"grantAttachMs"`
	AttachStopMs    *int64 `json:"attachStopMs"`
	GrantStopMs     *int64 `json:"grantStopMs"`
	Muted           *bool  `json:"muted"`
	Kind            string `json:"kind"`
	Count           *int64 `json:"count"`
	Share           *int64 `json:"share"`
}

type slideControl struct {
	exists, disabled, pressed bool
}

func slideClamp(p *int64, max int64) int64 {
	if p == nil || *p < 0 {
		return 0
	}
	if *p > max {
		return max
	}
	return *p
}

func slideBool(p *bool) bool {
	return p != nil && *p
}

func (s *Service) closeSlideShare(r *session, reason string, conns int64, ctrl slideControl, presentation, reconnecting bool) {
	p := r.slides
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = p.closed || reason == "meeting_ended"
	p.dropMarkLocked()
	if reason != "detached" && reason != "replaced" {
		p.screenUnknown = false
	}
	if !p.active {
		p.mu.Unlock()
		return
	}
	p.active = false
	var shown int64
	if !p.sharingSince.IsZero() {
		shown = time.Since(p.sharingSince).Milliseconds()
	}
	frames, turns, dropped, attempt := p.framesSent, p.turns, p.dropped, p.currentAttempt
	if frames == 0 {
		frames = p.finalFrames
	}
	if p.queue != nil {
		dropped += p.queue.overflow.Load()
	}
	p.mu.Unlock()
	slog.Info("meeting: slides", "meeting", r.view.ID, "attempt", attempt, "action", "end", "result", reason,
		"shown_ms", shown, "frames_sent", frames, "turns", turns,
		"presentation", presentation, "reconnecting", reconnecting, "connections", conns,
		"control_exists", ctrl.exists, "control_disabled", ctrl.disabled, "control_pressed", ctrl.pressed,
		"dropped_events", dropped)
}

func (s *Service) SlidesEvent(payload string) {
	if len(payload) > 512 {
		return
	}
	q := s.slideQueue.Load()
	if q == nil {
		return
	}
	select {
	case q.ch <- payload:
	default:
		q.overflow.Add(1)
	}
}

func (s *Service) handleSlidesEvent(r *session, payload string) {
	s.handleSlidesEventMode(r, payload, false)
}

func (s *Service) handleSlidesEventMode(r *session, payload string, drain bool) {
	if len(payload) > 512 || r == nil || r.slides == nil {
		return
	}
	s.mu.Lock()
	ended := r.view.State == Ended || r.view.State == Failed
	s.mu.Unlock()
	if ended && !drain {
		return
	}
	var ev slideEventPayload
	if json.Unmarshal([]byte(payload), &ev) != nil || !slideEventCodes[ev.Code] {
		return
	}
	p := r.slides
	now := time.Now()
	p.mu.Lock()
	attempt := p.currentAttempt
	if ev.Code == "asked" && p.pressing {
		attempt = p.attempts + 1
	}
	if ev.Code == "attached" || ev.Code == "reattached" || ev.Code == "asked" && ev.Result == "granted" {
		p.overAttempt = 0
		p.revived++
	}
	share, current := slideClamp(ev.Share, 1000000), true
	switch ev.Code {
	case "asked":
		if ev.Result == "granted" {
			if p.shareAttempts == nil {
				p.shareAttempts = map[int64]int{}
			}
			p.share, p.shareAttempts[share] = share, attempt
		}
	case "stop_info", "stop_final", "toast":
		attempt = p.shareAttempts[share]
		current = share == p.share && attempt == p.currentAttempt
	}
	if slideRateLimitedCodes[ev.Code] {
		cutoff := now.Add(-time.Minute)
		kept := p.events[:0]
		for _, t := range p.events {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		p.events = kept
		if len(p.events) >= 60 {
			p.dropped++
			p.mu.Unlock()
			return
		}
		p.events = append(p.events, now)
	}
	p.mu.Unlock()

	s.mu.Lock()
	id, presentation, reconnecting := r.view.ID, r.view.Presentation != "", r.view.Reconnecting
	s.mu.Unlock()

	name := "other"
	if slideErrNames[ev.Name] {
		name = ev.Name
	}
	conns := slideClamp(ev.Connections, 1000)
	ctrl := slideControl{exists: slideBool(ev.ControlExists), disabled: slideBool(ev.ControlDisabled), pressed: slideBool(ev.ControlPressed)}
	attrs := []any{"meeting", id, "attempt", attempt, "event", ev.Code}
	switch ev.Code {
	case "asked":
		result := ev.Result
		if result != "granted" && result != "refused" {
			result = "other"
		}
		attrs = append(attrs, "result", result)
		if result == "refused" {
			why := ev.Why
			switch why {
			case "not_armed", "expired", "no_generator":
			default:
				why = "other"
			}
			attrs = append(attrs, "why", why)
		}
	case "constraints_failed", "page_error":
		attrs = append(attrs, "name", name)
	case "sending":
		writeErr := ""
		if slideClamp(ev.WriteFailures, 1000000000) > 0 {
			writeErr = "other"
			if slideErrNames[ev.WriteError] {
				writeErr = ev.WriteError
			}
		}
		attrs = append(attrs, "frames", slideClamp(ev.Frames, 1000000000), "bytes", slideClamp(ev.Bytes, 1000000000000), "width", slideClamp(ev.Width, 16384), "height", slideClamp(ev.Height, 16384), "connections", conns, "written", slideClamp(ev.Written, 1000000000), "write_failures", slideClamp(ev.WriteFailures, 1000000000), "write_error", writeErr, "visible", slideBool(ev.Visible))
	case "lost":
		reason := ev.Reason
		if reason != "detached" && reason != "replaced" {
			reason = "detached"
		}
		attrs = append(attrs, "reason", reason, "connections", conns)
	case "conn":
		connState := "other"
		switch ev.State {
		case "new", "connecting", "connected", "disconnected", "failed", "closed":
			connState = ev.State
		}
		attrs = append(attrs, "state", connState, "connections", conns)
	case "attached":
		attrs = append(attrs, "connections", conns)
	case "after_press":
		attrs = append(attrs, "asked", slideBool(ev.Asked), "control_exists", slideBool(ev.ControlExists), "pressed", slideBool(ev.Pressed), "pressed_before", slideBool(ev.PressedBefore), "toolbar_exists", slideBool(ev.ToolbarExists))
	case "stop_info":
		attrs = append(attrs, "stop_at", slideStopAt(ev.StopAt), "signaling", slideAllowed(slideSignaling, ev.Signaling), "ice", slideAllowed(slideICEStates, ev.ICE), "connection", slideAllowed(slideConnStates, ev.Connection), "senders", slideMeasure(ev.Senders, 1000), "grant_attach_ms", slideMeasure(ev.GrantAttachMs, 1000000000), "attach_stop_ms", slideMeasure(ev.AttachStopMs, 1000000000), "grant_stop_ms", slideMeasure(ev.GrantStopMs, 1000000000), "muted", slideBool(ev.Muted))
	case "stop_final":
		result, frames, sent := slideAllowed(slideFinalResults, ev.Result), int64(-1), int64(-1)
		if result == "ok" {
			frames, sent = slideMeasure(ev.Frames, 1000000000), slideMeasure(ev.Bytes, 1000000000000)
			if current {
				p.mu.Lock()
				p.finalFrames = frames
				p.mu.Unlock()
			}
		}
		attrs = append(attrs, "result", result, "frames", frames, "bytes", sent, "senders", slideMeasure(ev.Senders, 1000))
	case "toast":
		attrs = append(attrs, "kind", slideAllowed(slideToastRoleKind, ev.Kind), "count", slideClamp(ev.Count, 1000))
	}
	slog.Info("meeting: slides", attrs...)
	if ended {
		return
	}

	p.mu.Lock()
	switch ev.Code {
	case "attached":
		if !p.active && !p.closed {
			p.active = true
			p.sharingSince = now
			p.framesSent = 0
			p.finalFrames = -1
			p.turns = 0
		}
		p.lastConns = conns
	case "sending":
		p.framesSent += slideClamp(ev.Frames, 1000000000)
		if ev.Connections != nil {
			p.lastConns = conns
		}
	}
	p.mu.Unlock()

	switch ev.Code {
	case "stopped_by_page", "stopped_by_user", "ended_other":
		s.closeSlideShare(r, ev.Code, conns, ctrl, presentation, reconnecting)
	case "lost":
		reason := ev.Reason
		if reason != "detached" && reason != "replaced" {
			reason = "detached"
		}
		s.closeSlideShare(r, reason, conns, ctrl, presentation, reconnecting)
	}
}
