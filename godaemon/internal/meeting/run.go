package meeting

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func (s *Service) run(r *session, c credentials, slot *voicecall.MeetingReservation) {
	var workers sync.WaitGroup
	var recorded, joined, active bool
	defer func() {
		if recover() != nil || r.ctx.Err() == nil {
			s.fail(r, nil)
		}
		workers.Wait()
		s.finish(r, c, slot, recorded, joined, active)
	}()
	id := r.view.ID
	if s.record(r.ctx, id) != nil {
		return
	}
	recorded = true
	a, err := s.cfg.Guest.Start(r.ctx, id, r.view.BotID, r.view.Briefing)
	if err != nil || a == nil || r.ctx.Err() != nil {
		s.fail(r, err)
		return
	}
	watch := func(fn func()) {
		workers.Go(func() {
			defer func() {
				if recover() != nil || r.ctx.Err() == nil {
					s.fail(r, nil)
				}
			}()
			fn()
		})
	}
	monitor := func(a Audio) {
		watch(func() {
			select {
			case <-r.ctx.Done():
			case err := <-a.Done():
				s.fail(r, err)
			}
		})
	}
	monitor(a)
	j := s.cfg.Joiner
	if err := j.Join(r.ctx, id, c.link, c.password); err != nil {
		s.fail(r, err)
		return
	}
	joined = true
	monitor(j)
	changes := j.Participants()
	if !s.syncPage(r) {
		return
	}
	active = true
	stream := func(fn func()) {
		watch(func() {
			fn()
			if r.ctx.Err() == nil {
				select {
				case <-r.ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
			}
		})
	}
	stream(func() { s.pipe(r, j, a) })
	stream(func() { s.speak(r, a, j) })
	stream(func() { s.listen(r, c) })
	watch(func() { s.redials(r) })
	for {
		select {
		case <-r.ctx.Done():
			return
		case _, ok := <-changes:
			if !ok {
				changes = nil
				continue
			}
			if !s.syncPage(r) {
				return
			}
		}
	}
}

func (s *Service) syncPage(r *session) bool {
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	if r.ctx.Err() != nil {
		return false
	}
	s.applyPage(r, s.cfg.Joiner.State(), "")
	return r.ctx.Err() == nil
}

func (s *Service) applyPage(r *session, p PageState, mode string) Meeting {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil {
		return r.view
	}
	v := &r.view
	if p.Participants != 2 {
		p.Listen, p.Speak = false, false
	}
	if v.Listen != p.Listen {
		r.epoch++
	}
	if mode == "" {
		mode = v.Speak
	}
	if !p.Speak {
		mode = SpeakOff
	}
	v.Listen, v.Speak = p.Listen, mode
	r.voice.set(mode, time.Now())
	if p.Participants < 0 {
		v.Participants = nil
	} else {
		v.Participants = &p.Participants
	}
	v.AloneUntil = nil
	if !p.AloneUntil.IsZero() {
		v.AloneUntil = &p.AloneUntil
	}
	v.Met = v.Met || p.Participants >= 2
	if v.JoinedAt == nil {
		now := time.Now().UTC()
		v.JoinedAt = &now
	}
	v.State = InMeeting
	s.publish(r)
	return *v
}

func (s *Service) Gates(listen bool, speak string) (Meeting, error) {
	if speak != SpeakOff && speak != SpeakCalled && speak != SpeakFree {
		return Meeting{}, ErrInvalid
	}
	s.mu.Lock()
	r := s.current
	if r == nil || r.view.State != InMeeting {
		s.mu.Unlock()
		return Meeting{}, ErrState
	}
	s.mu.Unlock()
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	if r.ctx.Err() != nil {
		return Meeting{}, ErrState
	}
	j := s.cfg.Joiner
	if p := j.State(); !p.AloneUntil.IsZero() || (listen || speak != SpeakOff) && p.Participants != 2 {
		s.applyPage(r, p, SpeakOff)
		return Meeting{}, ErrState
	}
	if speak == SpeakOff {
		s.mu.Lock()
		r.voice.set(SpeakOff, time.Now())
		s.mu.Unlock()
	}
	ok := bounded(r.ctx, time.Second, func(ctx context.Context) error { return j.SetGates(ctx, listen, speak != SpeakOff) })
	v := s.applyPage(r, j.State(), speak)
	if !ok || r.ctx.Err() != nil || v.Listen != listen || v.Speak != speak {
		return Meeting{}, ErrState
	}
	return v, nil
}

func (s *Service) pipe(r *session, from, to Audio) {
	for r.ctx.Err() == nil {
		s.mu.Lock()
		epoch := r.epoch
		s.mu.Unlock()
		var frame Frame
		if from.ReadFrame(r.ctx, &frame) != nil {
			return
		}
		s.mu.Lock()
		if !r.view.Listen || epoch != r.epoch {
			clear(frame[:])
		}
		s.mu.Unlock()
		if r.ctx.Err() != nil || to.WriteFrame(r.ctx, &frame) != nil {
			return
		}
	}
}

func (s *Service) speak(r *session, from, to Audio) {
	for r.ctx.Err() == nil {
		var frame Frame
		if from.ReadFrame(r.ctx, &frame) != nil {
			return
		}
		s.mu.Lock()
		if r.ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		frame = r.voice.next(&frame, time.Now())
		s.tellJudged(r, false)
		s.mu.Unlock()
		if to.WriteFrame(r.ctx, &frame) != nil {
			return
		}
	}
}

func (s *Service) redials(r *session) {
	redials := s.cfg.Guest.Redials()
	for {
		select {
		case <-r.ctx.Done():
			return
		case on, ok := <-redials:
			if !ok {
				redials = nil
				continue
			}
			s.mu.Lock()
			if r.ctx.Err() == nil {
				r.voice.restart(time.Now())
				if r.view.Reconnecting != on {
					r.view.Reconnecting = on
					s.publish(r)
				}
			}
			s.mu.Unlock()
		}
	}
}

func spokenLeave(text string, names ...nameMatcher) bool {
	normalize := func(text string) string {
		return strings.Map(func(ch rune) rune {
			if unicode.IsSpace(ch) || unicode.IsPunct(ch) {
				return -1
			}
			switch ch {
			case '离':
				return '離'
			case '开':
				return '開'
			case '会':
				return '會'
			case '议':
				return '議'
			case '这':
				return '這'
			case '场':
				return '場'
			case '请':
				return '請'
			}
			return unicode.ToLower(ch)
		}, text)
	}
	var name nameMatcher
	if len(names) == 0 {
		name = newNameMatcher(defaultName, nil)
	} else {
		name = names[0]
	}
	name.text = normalize(name.text)
	return leavePhrase(normalize(text), name)
}

func (s *Service) listen(r *session, c credentials) {
	captions := s.cfg.Guest.Captions()
	for {
		select {
		case <-r.ctx.Done():
			return
		case cap, ok := <-captions:
			if !ok {
				return
			}
			if (cap.Who != "user" && cap.Who != "claude") || cap.Text == "" || len(cap.Text) > 16384 {
				continue
			}
			s.caption(r, c, cap)
		}
	}
}

func (s *Service) caption(r *session, c credentials, cap Caption) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	said := cap.Text
	cap.Text = c.hide(said)
	now := time.Now()
	if cap.At.IsZero() {
		cap.At = now.UTC()
	}
	if cap.Who == "claude" {
		r.voice.claude(cap, now)
		s.tellJudged(r, false)
		time.AfterFunc(matchWait, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if r.ctx.Err() == nil {
				s.tellJudged(r, false)
			}
		})
		return
	}
	r.voice.user(said, now)
	s.tell(r, cap)
	if spokenLeave(said, r.voice.name) {
		s.leave(r, "left_by_voice", nil)
	}
}

func (s *Service) tellJudged(r *session, all bool) {
	for _, c := range r.voice.judged(time.Now(), all) {
		s.tell(r, c)
	}
}

func (s *Service) tell(r *session, cap Caption) {
	s.seq++
	cap.Seq = s.seq
	r.captions = append(r.captions, cap)
	_ = s.cfg.Emit(r.ctx, "meeting_caption", cap)
}

func (s *Service) finish(r *session, c credentials, slot *voicecall.MeetingReservation, recorded, joined, active bool) {
	ctx := context.Background()
	id := r.view.ID
	var unclean error
	var wishes []string
	var wishError *Problem
	if recorded {
		r.gateMu.Lock()
		if joined {
			bounded(ctx, time.Second, func(ctx context.Context) error { return s.cfg.Joiner.SetGates(ctx, false, false) })
		}
		r.gateMu.Unlock()
		left := bounded(ctx, 10*time.Second, func(ctx context.Context) error { return s.cfg.Joiner.Leave(ctx, id) })
		if active && left && r.view.EndReason != "daemon_stopping" {
			wishes, wishError = s.collect(c)
		}
		unclean = s.stop(ctx, id, left)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(r.done)
	if r.view.Error == nil {
		r.view.Error = wishError
	}
	if unclean == nil {
		slot.Release()
	} else {
		s.retryCleanup(slot, id, s.cfg.Host, time.Second)
		if r.view.Error == nil && unclean != ErrUnfinished {
			r.view.Error = &Problem{"cleanup_failed", "會議清理失敗 / Meeting cleanup failed"}
		}
	}
	r.view.State = Ended
	if r.view.Error != nil {
		r.view.State = Failed
	}
	r.view.Briefing = ""
	r.view.Wishes = wishes
	r.expires = time.Now().UTC().Add(wishesKept)
	if len(wishes) > 0 && s.storeWishes(r.view, r.expires) != nil {
		slog.Warn("meeting wishes could not be stored")
	}
	s.publish(r)
	s.expire(r)
}

func (s *Service) collect(c credentials) ([]string, *Problem) {
	select {
	case <-s.quit:
		return nil, problem(nil, "wishes_failed")
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	type answer struct {
		list []string
		err  error
	}
	result := make(chan answer, 1)
	go func() {
		defer close(result)
		defer func() { recover() }()
		text, err := s.cfg.Guest.Wishes(ctx)
		for i := range text {
			text[i] = c.hide(text[i])
		}
		result <- answer{text, err}
	}()
	select {
	case v, ok := <-result:
		if !ok || v.err != nil {
			return nil, problem(v.err, "wishes_failed")
		}
		return v.list, nil
	case <-s.quit:
	case <-ctx.Done():
	}
	return nil, problem(nil, "wishes_failed")
}
