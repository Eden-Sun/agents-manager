package meeting

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

var lost = &Problem{"connection_lost", "會議連線中斷 / Meeting connection lost"}

func (s *Service) fail(r *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leave(r, lost)
}

func (s *Service) run(r *session, c credentials, slot *voicecall.MeetingReservation) {
	var workers sync.WaitGroup
	var recorded, joined, active bool
	defer func() {
		if recover() != nil || r.ctx.Err() == nil {
			s.fail(r)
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
		return
	}
	watch := func(fn func()) {
		workers.Go(func() {
			defer func() {
				if recover() != nil || r.ctx.Err() == nil {
					s.fail(r)
				}
			}()
			fn()
		})
	}
	monitor := func(a Audio) {
		watch(func() {
			select {
			case <-r.ctx.Done():
			case <-a.Done():
			}
		})
	}
	monitor(a)
	j := s.cfg.Joiner
	if j.Join(r.ctx, id, c.link, c.password) != nil {
		return
	}
	joined = true
	monitor(j)
	if !bounded(r.ctx, time.Second, func(ctx context.Context) error { return j.SetGates(ctx, false, false) }) || !s.check(r) {
		return
	}
	active = true
	watch(func() { s.pipe(r, j, a, true) })
	watch(func() { s.pipe(r, a, j, false) })
	watch(func() { s.listen(r, c) })
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			if !s.check(r) {
				return
			}
		}
	}
}

func (s *Service) check(r *session) bool {
	ctx, cancel := context.WithTimeout(r.ctx, 1500*time.Millisecond)
	defer cancel()
	n, err := s.cfg.Joiner.Participants(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil {
		return false
	}
	if err != nil || ctx.Err() != nil || n < 0 {
		r.view.Participants = nil
		s.leave(r, lost)
		return false
	}
	r.view.Participants = &n
	if n != 2 {
		s.leave(r, nil)
		return false
	}
	if r.view.State == Joining {
		r.view.State = InMeeting
		s.publish(r)
	}
	return true
}

func (s *Service) Gates(listen, speak bool) (Meeting, error) {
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
	if (listen || speak) && !s.check(r) {
		return Meeting{}, ErrState
	}
	s.mu.Lock()
	if r.ctx.Err() != nil {
		s.mu.Unlock()
		return Meeting{}, ErrState
	}
	r.epoch++
	r.view.Listen = r.view.Listen && listen
	r.view.Speak = r.view.Speak && speak
	s.mu.Unlock()
	ok := bounded(r.ctx, time.Second, func(ctx context.Context) error { return s.cfg.Joiner.SetGates(ctx, listen, speak) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || r.ctx.Err() != nil {
		s.leave(r, lost)
		return Meeting{}, ErrState
	}
	r.epoch++
	r.view.Listen, r.view.Speak = listen, speak
	s.publish(r)
	return r.view, nil
}

func (s *Service) pipe(r *session, from, to Audio, listen bool) {
	for r.ctx.Err() == nil {
		s.mu.Lock()
		epoch := r.epoch
		s.mu.Unlock()
		var frame Frame
		if from.ReadFrame(r.ctx, &frame) != nil {
			return
		}
		s.mu.Lock()
		open := r.view.Listen
		if !listen {
			open = r.view.Speak
		}
		if !open || epoch != r.epoch || !time.Now().Before(*r.view.EndsAt) {
			clear(frame[:])
		}
		s.mu.Unlock()
		if r.ctx.Err() != nil || to.WriteFrame(r.ctx, &frame) != nil {
			return
		}
	}
}

func spokenLeave(text string) bool {
	normalized := strings.Map(func(ch rune) rune {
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
		case '请':
			return '請'
		}
		return unicode.ToLower(ch)
	}, text)
	switch strings.TrimPrefix(normalized, "claude") {
	case "離開會議", "請離開會議", "請離開", "可以離開了", "leavethemeeting", "pleaseleavethemeeting":
		return true
	}
	return false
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
			if (cap.Who != "user" && cap.Who != "claude") || cap.Text == "" || len(cap.Text) > 16384 || c.contains(cap.Text) {
				continue
			}
			s.caption(r, cap)
		}
	}
}

func (s *Service) caption(r *session, cap Caption) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	s.seq++
	cap.Seq = s.seq
	if cap.At.IsZero() {
		cap.At = time.Now().UTC()
	}
	r.captions = append(r.captions, cap)
	_ = s.cfg.Emit(r.ctx, "meeting_caption", cap)
	if cap.Who == "user" && spokenLeave(cap.Text) {
		s.leave(r, nil)
	}
}

func (s *Service) finish(r *session, c credentials, slot *voicecall.MeetingReservation, recorded, joined, active bool) {
	ctx := context.Background()
	id := r.view.ID
	clean := true
	var wishes []string
	if recorded {
		r.gateMu.Lock()
		if joined {
			bounded(ctx, time.Second, func(ctx context.Context) error { return s.cfg.Joiner.SetGates(ctx, false, false) })
		}
		r.gateMu.Unlock()
		left := bounded(ctx, 10*time.Second, func(ctx context.Context) error { return s.cfg.Joiner.Leave(ctx, id) })
		if active && left {
			wishes = s.collect(c)
		}
		clean = s.stop(ctx, id, left)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(r.done)
	if clean {
		slot.Release()
	} else {
		s.retryCleanup(slot, id, s.cfg.Host, time.Second)
		r.view.Error = &Problem{"cleanup_failed", "會議清理失敗 / Meeting cleanup failed"}
	}
	r.view.State = Ended
	if r.view.Error != nil {
		r.view.State = Failed
	}
	r.view.Briefing = ""
	r.view.Wishes = wishes
	s.publish(r)
	time.AfterFunc(24*time.Hour, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r := s.current; r != nil && r.view.ID == id {
			r.captions = nil
			if len(r.view.Wishes) > 0 {
				r.view.Wishes = nil
				s.publish(r)
			}
		}
	})
}

func (s *Service) collect(c credentials) []string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	result := make(chan []string, 1)
	go func() {
		defer close(result)
		defer func() { recover() }()
		text, err := s.cfg.Guest.Wishes(ctx)
		if err == nil && !slices.ContainsFunc(text, c.contains) {
			result <- text
		}
	}()
	select {
	case text := <-result:
		return text
	case <-ctx.Done():
		return nil
	}
}
