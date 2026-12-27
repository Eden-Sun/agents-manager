package meeting

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

var recordID = regexp.MustCompile("^[0-7][0-9A-HJKMNP-TV-Z]{25}$")

func (s *Service) path() string { return filepath.Join(s.cfg.Dir, "meeting.active") }

func New(ctx context.Context, c Config) (*Service, error) {
	if c.Guest == nil || c.Joiner == nil || c.Calls == nil || c.Dir == "" || c.Eligible == nil || c.Emit == nil {
		return nil, ErrInvalid
	}
	s := &Service{cfg: c}
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	slot, ok := c.Calls.ReserveMeeting()
	if !ok {
		return nil, ErrBusy
	}
	if err != nil || !recordID.Match(raw) {
		return nil, ErrCleanup
	}
	left := bounded(ctx, 10*time.Second, func(ctx context.Context) error { return c.Joiner.Leave(ctx, string(raw)) })
	if !s.stop(ctx, string(raw), left) {
		return nil, ErrCleanup
	}
	slot.Release()
	return s, nil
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

func (s *Service) stop(ctx context.Context, id string, left bool) bool {
	stopped := bounded(ctx, 15*time.Second, func(ctx context.Context) error { return s.cfg.Guest.Stop(ctx, id) })
	return stopped && left && os.Remove(s.path()) == nil
}
