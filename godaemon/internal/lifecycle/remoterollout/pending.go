package remoterollout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	ReadTimeout        = 2 * time.Second
	PendingExecTimeout = time.Second
	FreshFor           = 20 * time.Second
	MaxSlots           = 256
)

type pendingSlot struct {
	lock  chan struct{}
	refs  int
	set   bool
	at    time.Time
	value []codexasync.AsyncQuestion
	ok    bool
}

func (r *Reader) now() time.Time {
	if r.d.Now != nil {
		return r.d.Now()
	}
	return time.Now()
}

func (r *Reader) fresh(s *pendingSlot) bool {
	return s.set && r.now().Sub(s.at) < FreshFor
}

func (r *Reader) acquire(key string) (*pendingSlot, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.slots) >= MaxSlots {
		for k, s := range r.slots {
			if s.refs > 0 {
				continue
			}
			select {
			case s.lock <- struct{}{}:
				keep := r.fresh(s)
				<-s.lock
				if !keep {
					delete(r.slots, k)
				}
			default:
			}
		}
		if _, ok := r.slots[key]; len(r.slots) >= MaxSlots && !ok {
			return nil, false
		}
	}
	s := r.slots[key]
	if s == nil {
		s = &pendingSlot{lock: make(chan struct{}, 1)}
		r.slots[key] = s
	}
	s.refs++
	return s, true
}

func (r *Reader) release(s *pendingSlot) {
	r.mu.Lock()
	s.refs--
	r.mu.Unlock()
}

func (r *Reader) readThrough(ctx context.Context, s *pendingSlot, fetch func(context.Context) ([]codexasync.AsyncQuestion, bool)) ([]codexasync.AsyncQuestion, bool) {
	select {
	case s.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, false
	}
	defer func() { <-s.lock }()
	if r.fresh(s) {
		return slices.Clone(s.value), s.ok
	}
	s.set, s.at, s.value, s.ok = true, r.now(), nil, false
	done := make(chan fetched, 1)
	r.d.Tasks.Go(ctx, "codex remote pending read", func(context.Context) {
		var res fetched
		defer func() { done <- res }()
		value, ok := fetch(ctx)
		res = fetched{value, ok}
	})
	var got fetched
	select {
	case got = <-done:
	case <-ctx.Done():
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, false
	}
	s.at, s.value, s.ok = r.now(), got.value, got.ok
	return slices.Clone(got.value), got.ok
}

type fetched struct {
	value []codexasync.AsyncQuestion
	ok    bool
}

func optDebug(s *string) string {
	if s == nil {
		return "None"
	}
	return fmt.Sprintf("Some(%q)", *s)
}

func (r *Reader) RemotePending(ctx context.Context, bot db.Bot, run db.Run, host, session string) ([]codexasync.AsyncQuestion, bool) {
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	if !validSession(session) {
		return nil, false
	}
	fence, ok, err := r.d.Hosts.Fence(ctx, host)
	if err != nil || !ok || ctx.Err() != nil {
		return nil, false
	}
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%s#%d\x00%s", run.ID, run.StartedAt, optDebug(run.PaneID), fence.HostID, fence.Generation, session)
	s, ok := r.acquire(key)
	if !ok {
		return nil, false
	}
	defer r.release(s)
	value, ok := r.readThrough(ctx, s, func(ctx context.Context) ([]codexasync.AsyncQuestion, bool) {
		return r.fetchPending(ctx, fence, bot, run, host, session)
	})
	if !r.d.Hosts.IsCurrent(ctx, fence) || !r.current(ctx, bot, run, host, session) || ctx.Err() != nil {
		return nil, false
	}
	return value, ok
}

func (r *Reader) fetchPending(ctx context.Context, fence ports.HostFence, bot db.Bot, run db.Run, host, session string) ([]codexasync.AsyncQuestion, bool) {
	if !r.d.Hosts.Connected(ctx, fence) || !r.current(ctx, bot, run, host, session) {
		return nil, false
	}
	home, ok := r.homeSetting(ctx, bot, run, host)
	if !ok {
		return nil, false
	}
	script := hosts.RemotePathPrefix(r.d.Hosts.RemotePath(ctx, fence)) + Script(home, session)
	ectx, cancel := context.WithTimeout(ctx, PendingExecTimeout)
	res, err := r.d.Exec.Exec(ports.WithExecOutputLimit(ectx, int64(TailBytes)+1), fence, script, nil)
	expired := ectx.Err() != nil
	cancel()
	if err != nil || expired || res.ExitCode != 0 || res.StdoutTruncated {
		return nil, false
	}
	log := res.Stdout
	if log == "" || uint64(len(log)) > TailBytes {
		return nil, false
	}
	value := codexasync.PendingAsyncQuestions(log)
	if !r.d.Hosts.IsCurrent(ctx, fence) || !r.current(ctx, bot, run, host, session) {
		return nil, false
	}
	return value, true
}
