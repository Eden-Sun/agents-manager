package ws

import (
	"context"
	"crypto/subtle"
	"sync"
	"time"
)

type sessionWatch struct {
	token string
	gone  chan struct{}
	refs  int
	ended bool

	checking  sync.Mutex
	checked   uint64
	checkedAt time.Time
}

var closedSession = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

type sessions struct {
	mu      sync.Mutex
	current *sessionWatch
}

func (h *Handler) joinSession(presented string) (*sessionWatch, func()) {
	s := &h.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.current
	if w != nil && subtle.ConstantTimeCompare([]byte(w.token), []byte(presented)) != 1 {
		if !h.tokenOK(presented) {
			return &sessionWatch{token: presented, gone: closedSession, ended: true}, func() {}
		}
		s.end(w)
		w = nil
	}
	if w == nil {
		w = &sessionWatch{token: presented, gone: make(chan struct{})}
		s.current = w
		h.o.Background.Go(context.Background(), "ws-session", func(task context.Context) { h.watchSession(task, w) })
	}
	w.refs++
	return w, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if w.refs--; w.refs == 0 {
			s.end(w)
		}
	}
}

func (s *sessions) end(w *sessionWatch) {
	if w.ended {
		return
	}
	w.ended = true
	close(w.gone)
	if s.current == w {
		s.current = nil
	}
}

func (h *Handler) watchSession(task context.Context, w *sessionWatch) {
	ticker := time.NewTicker(h.o.SessionCheckEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if h.tokenOK(w.token) && h.o.CheckSession(task) {
				continue
			}
		case <-w.gone:
			return
		case <-task.Done():
		}
		h.sessions.mu.Lock()
		h.sessions.end(w)
		h.sessions.mu.Unlock()
		return
	}
}

func (h *Handler) frameOK(ctx context.Context, w *sessionWatch, seq uint64) bool {
	w.checking.Lock()
	defer w.checking.Unlock()
	select {
	case <-w.gone:
		return false
	default:
	}
	if seq != 0 && seq == w.checked && time.Since(w.checkedAt) < h.o.SessionCheckEvery {
		return true
	}
	if h.tokenOK(w.token) && h.o.CheckSession(ctx) {
		w.checked, w.checkedAt = seq, time.Now()
		return true
	}
	if ctx.Err() == nil {
		h.sessions.mu.Lock()
		h.sessions.end(w)
		h.sessions.mu.Unlock()
	}
	return false
}
