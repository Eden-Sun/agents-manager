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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

var recordID = regexp.MustCompile("^[0-7][0-9A-HJKMNP-TV-Z]{25}$")

func (s *Service) path() string { return filepath.Join(s.cfg.Dir, "meeting.active") }

func New(ctx context.Context, c Config) (*Service, error) {
	if c.Guest == nil || c.Joiner == nil || c.Calls == nil || c.Dir == "" || c.Host == "" || c.RecoverGuest == nil || c.Entry == nil || c.Eligible == nil || c.Emit == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := &Service{cfg: c, quit: make(chan struct{})}
	s.loadWishes()
	id, host, err := s.readRecord()
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	slot, ok := c.Calls.ReserveMeeting()
	if !ok {
		return nil, ErrBusy
	}
	s.retryCleanup(slot, id, host, 0)
	return s, nil
}

func (s *Service) readRecord() (string, string, error) {
	raw, err := os.ReadFile(s.path())
	if err != nil {
		return "", s.cfg.Host, err
	}
	id, host, _ := strings.Cut(string(raw), "\n")
	if host == "" {
		host = s.cfg.Host
	}
	if !recordID.MatchString(id) {
		return "", s.cfg.Host, ErrCleanup
	}
	return id, host, nil
}

func (s *Service) retryCleanup(slot *voicecall.MeetingReservation, id, host string, delay time.Duration) {
	slot.Cleanup(host)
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
				id, host, err = s.readRecord()
				if errors.Is(err, os.ErrNotExist) {
					slot.Release()
					return
				}
				if err == nil {
					slot.Cleanup(host)
				}
			}
			left := bounded(ctx, 10*time.Second, func(ctx context.Context) error { return s.cfg.Joiner.Leave(ctx, id) })
			if s.stop(ctx, id, left) == nil {
				slot.Release()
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
	return localfs.New().WriteFileAtomic(ctx, s.path(), []byte(id+"\n"+s.cfg.Host), 0600)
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

func (s *Service) stop(ctx context.Context, id string, left bool) error {
	err := ErrCleanup
	bounded(ctx, 15*time.Second, func(ctx context.Context) error {
		err = s.cfg.Guest.Stop(ctx, id)
		return err
	})
	if err != nil || !left {
		if left && errors.Is(err, ErrUnfinished) {
			return ErrUnfinished
		}
		return ErrCleanup
	}
	if !bounded(ctx, 15*time.Second, func(ctx context.Context) error {
		if !s.cfg.RecoverGuest(ctx) {
			return ErrCleanup
		}
		return nil
	}) {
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
