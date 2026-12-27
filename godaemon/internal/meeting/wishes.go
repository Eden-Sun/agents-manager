package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const wishesKept = 24 * time.Hour

type storedWishes struct {
	Meeting
	Expires time.Time `json:"expires"`
}

func (s *Service) wishesPath() string { return filepath.Join(s.cfg.Dir, "meeting.wishes") }

func (s *Service) storeWishes(v Meeting, expires time.Time) error {
	raw, err := json.Marshal(storedWishes{v, expires})
	if err != nil {
		return err
	}
	return localfs.New().WriteFileAtomic(context.Background(), s.wishesPath(), raw, 0600)
}

func (s *Service) dropWishes() error {
	if err := os.Remove(s.wishesPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Service) loadWishes() {
	raw, err := os.ReadFile(s.wishesPath())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var v storedWishes
	if err != nil || json.Unmarshal(raw, &v) != nil || !recordID.MatchString(v.ID) || len(v.Wishes) == 0 || v.State != Ended && v.State != Failed {
		slog.Warn("stored meeting wishes are unreadable")
		return
	}
	if !time.Now().Before(v.Expires) {
		if s.dropWishes() != nil {
			slog.Warn("expired meeting wishes could not be removed")
		}
		return
	}
	marks := []int{}
	for i := range v.Wishes {
		if slices.Contains(v.WishesHandled, i) {
			marks = append(marks, i)
		}
	}
	v.WishesHandled = marks
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &session{view: v.Meeting, ctx: ctx, cancel: cancel, done: make(chan struct{}), expires: v.Expires, voice: newVoice(nameMatcher{})}
	close(r.done)
	s.current = r
	s.expire(r)
}

func (s *Service) expire(r *session) {
	time.AfterFunc(time.Until(r.expires), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		r.captions = nil
		if s.current != r || len(r.view.Wishes) == 0 {
			return
		}
		if s.dropWishes() != nil {
			slog.Warn("expired meeting wishes could not be removed")
		}
		r.view.Wishes, r.view.WishesHandled = nil, []int{}
		s.publish(r)
	})
}

func (s *Service) Handled(id string, index *int) (Meeting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.current
	if r == nil || r.view.ID != id {
		return Meeting{}, ErrState
	}
	count := max(len(r.view.Wishes), r.cleared)
	if count == 0 || index == nil && r.cleared > 0 {
		return Meeting{}, ErrState
	}
	marks := r.view.WishesHandled
	if index != nil {
		if *index < 0 || *index >= count {
			return Meeting{}, ErrInvalid
		}
		if r.cleared > 0 || slices.Contains(marks, *index) {
			return r.view, nil
		}
		marks = append(slices.Clone(marks), *index)
		slices.Sort(marks)
	}
	next := r.view
	next.WishesHandled = marks
	if index == nil || len(marks) == count {
		next.Wishes, next.WishesHandled = nil, []int{}
		if s.dropWishes() != nil {
			return Meeting{}, ErrCleanup
		}
		r.cleared = count
	} else if s.storeWishes(next, r.expires) != nil {
		return Meeting{}, ErrCleanup
	}
	r.view = next
	s.publish(r)
	return r.view, nil
}
