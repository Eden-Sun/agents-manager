package meeting

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

var recordID = regexp.MustCompile("^[0-7][0-9A-HJKMNP-TV-Z]{25}$")

func (s *Service) path() string { return filepath.Join(s.cfg.Dir, "meeting.active") }

func (s *Service) noticePath() string { return filepath.Join(s.cfg.Dir, "meeting.notice") }

func New(ctx context.Context, c Config) (*Service, error) {
	if c.Phone == nil || c.Joiner == nil || c.Calls == nil || c.Dir == "" || c.Entry == nil || c.Eligible == nil || c.Emit == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := &Service{cfg: c}
	if err := s.loadTicks(); err != nil {
		return nil, err
	}
	if id, err := s.readRecord(); !errors.Is(err, os.ErrNotExist) {
		s.retryCleanup(id, 0)
	}
	if c.Notices != nil {
		s.notices = newCourier(c.Notices, s.noticePath())
	}
	s.sweepSlides()
	return s, nil
}

func (s *Service) readRecord() (string, error) {
	raw, err := os.ReadFile(s.path())
	if err != nil {
		return "", err
	}
	id, _, _ := strings.Cut(string(raw), "\n")
	if !recordID.MatchString(id) {
		return "", ErrCleanup
	}
	return id, nil
}

func (s *Service) retryCleanup(id string, delay time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.retryCancel, s.retryDone = cancel, done
	if s.closed {
		cancel()
	}
	go func() {
		defer gosafe.Recover("meeting cleanup retries")
		defer close(done)
		defer cancel()
		for ctx.Err() == nil {
			t := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			if id == "" {
				var err error
				if id, err = s.readRecord(); errors.Is(err, os.ErrNotExist) {
					return
				}
			}
			if s.closePage(ctx, id) == nil {
				return
			}
			delay = min(30*time.Second, max(time.Second, 2*delay))
		}
	}()
}

func (s *Service) record(ctx context.Context, id string) error {
	if err := os.MkdirAll(s.cfg.Dir, 0700); err != nil {
		return ErrCleanup
	}
	return localfs.New().WriteFileAtomic(ctx, s.path(), []byte(id), 0600)
}

func bounded(parent context.Context, d time.Duration, fn func(context.Context) error) (ok bool) {
	ctx, cancel := context.WithTimeout(parent, d)
	defer cancel()
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return fn(ctx) == nil
}

func (s *Service) closePage(ctx context.Context, id string) error {
	if !bounded(ctx, 10*time.Second, func(ctx context.Context) error { return s.cfg.Joiner.Leave(ctx, id) }) {
		return ErrCleanup
	}
	if id == "" {
		return localfs.SetAside(s.path())
	}
	if err := os.Remove(s.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrCleanup
	}
	return nil
}
