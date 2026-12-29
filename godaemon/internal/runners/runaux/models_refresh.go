package runaux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	MaxConcurrentRefreshes = 2
	MinRefreshInterval     = 60 * time.Second
	RefreshFetchTimeout    = 90 * time.Second
	backoffBase            = 60 * time.Second
	backoffCap             = 15 * time.Minute
	stuckAfter             = 10 * time.Minute
	refreshPollHint        = 5 * time.Second
	maxRefreshErrorRunes   = 300
)

func Backoff(failures uint32) time.Duration {
	shift := uint32(0)
	if failures > 0 {
		shift = failures - 1
	}
	if shift > 16 {
		shift = 16
	}
	d := backoffBase * time.Duration(uint64(1)<<shift)
	if d > backoffCap {
		return backoffCap
	}
	return d
}

func CacheKey(host, kind string, identity *string) string {
	id := ""
	if identity != nil {
		id = *identity
	}
	return host + "/" + kind + "/" + id
}

type RefreshState int

const (
	RefreshNone RefreshState = iota
	RefreshQueued
	RefreshRunning
	RefreshWaiting
	RefreshFailed
)

func (s RefreshState) name() string {
	switch s {
	case RefreshNone:
		return "none"
	case RefreshQueued:
		return "queued"
	case RefreshRunning:
		return "running"
	case RefreshWaiting:
		return "waiting"
	case RefreshFailed:
		return "failed"
	}
	return "none"
}

type RefreshStatus struct {
	State      RefreshState
	RetryAfter time.Duration
	HasRetry   bool
	Error      string
	HasError   bool
}

func (s RefreshStatus) JSON(host, kind string, identity *string) map[string]any {
	var retry any
	if s.HasRetry {
		retry = uint64(math.Ceil(s.RetryAfter.Seconds()))
	}
	var id any
	if identity != nil {
		id = *identity
	}
	var errText any
	if s.HasError {
		errText = s.Error
	}
	return map[string]any{
		"host":             host,
		"kind":             kind,
		"identity":         id,
		"state":            s.State.name(),
		"retry_after_secs": retry,
		"error":            errText,
	}
}

type refreshPhase int

const (
	phaseIdle refreshPhase = iota
	phaseQueued
	phaseRunning
)

type refreshSlot struct {
	phase       refreshPhase
	since       ports.MonoTime
	lastStarted ports.MonoTime
	hasStarted  bool
	failures    uint32
	retryAt     ports.MonoTime
	hasRetry    bool
	errMsg      string
	hasErr      bool
}

type Ledger struct {
	base         context.Context
	clock        ports.Clock
	bg           ports.BgTasks
	mu           sync.Mutex
	slots        map[string]*refreshSlot
	permits      chan struct{}
	minInterval  time.Duration
	fetchTimeout time.Duration
}

func NewLedger(base context.Context, clock ports.Clock, bg ports.BgTasks) *Ledger {
	return NewLedgerWithTimings(base, clock, bg, MinRefreshInterval, RefreshFetchTimeout)
}

func NewLedgerWithTimings(base context.Context, clock ports.Clock, bg ports.BgTasks, minInterval, fetchTimeout time.Duration) *Ledger {
	return &Ledger{
		base:         base,
		clock:        clock,
		bg:           bg,
		slots:        map[string]*refreshSlot{},
		permits:      make(chan struct{}, MaxConcurrentRefreshes),
		minInterval:  minInterval,
		fetchTimeout: fetchTimeout,
	}
}

func monoAdd(t ports.MonoTime, d time.Duration) ports.MonoTime {
	return ports.MonoTime(int64(t) + int64(d))
}

func monoSub(a, b ports.MonoTime) time.Duration {
	return time.Duration(int64(a) - int64(b))
}

func (l *Ledger) gate(s *refreshSlot, now ports.MonoTime) (RefreshState, time.Duration, bool) {
	if s.phase != phaseIdle && l.clock.Since(s.since) <= stuckAfter {
		if s.phase == phaseQueued {
			return RefreshQueued, refreshPollHint, true
		}
		return RefreshRunning, refreshPollHint, true
	}
	if s.hasRetry && s.retryAt > now {
		return RefreshFailed, monoSub(s.retryAt, now), true
	}
	if s.hasStarted {
		if next := monoAdd(s.lastStarted, l.minInterval); next > now {
			return RefreshWaiting, monoSub(next, now), true
		}
	}
	return RefreshNone, 0, false
}

func (l *Ledger) statusOf(s *refreshSlot, now ports.MonoTime) RefreshStatus {
	state, wait, held := l.gate(s, now)
	if !held {
		return RefreshStatus{State: RefreshNone}
	}
	st := RefreshStatus{State: state, RetryAfter: wait, HasRetry: true}
	if state == RefreshFailed && s.hasErr {
		st.Error, st.HasError = s.errMsg, true
	}
	return st
}

func (l *Ledger) Schedule(key string, fetch func(context.Context) error) RefreshStatus {
	st, _ := l.schedule(key, fetch)
	return st
}

func (l *Ledger) schedule(key string, fetch func(context.Context) error) (RefreshStatus, bool) {
	now := l.clock.MonoNow()
	l.mu.Lock()
	s, ok := l.slots[key]
	if !ok {
		s = &refreshSlot{since: now}
		l.slots[key] = s
	}
	if _, _, held := l.gate(s, now); held {
		st := l.statusOf(s, now)
		l.mu.Unlock()
		return st, false
	}
	s.phase = phaseQueued
	s.since = now
	s.lastStarted = now
	s.hasStarted = true
	l.mu.Unlock()
	l.bg.Go(l.base, "models-refresh", func(ctx context.Context) {
		l.run(ctx, key, fetch)
	})
	return RefreshStatus{State: RefreshQueued, RetryAfter: refreshPollHint, HasRetry: true}, true
}

func (l *Ledger) Status(key string) RefreshStatus {
	now := l.clock.MonoNow()
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.slots[key]
	if !ok {
		return RefreshStatus{State: RefreshNone}
	}
	return l.statusOf(s, now)
}

func (l *Ledger) run(ctx context.Context, key string, fetch func(context.Context) error) {
	select {
	case l.permits <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-l.permits }()
	l.setPhase(key, phaseRunning)
	fctx, cancel := context.WithTimeout(ctx, l.fetchTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer gosafe.Recover("runaux.Ledger.run")
		done <- fetch(fctx)
	}()
	var err error
	select {
	case err = <-done:
	case <-fctx.Done():
		err = fmt.Errorf("refresh timed out after %ds", int64(l.fetchTimeout.Seconds()))
		if !errors.Is(fctx.Err(), context.DeadlineExceeded) {
			err = fctx.Err()
		}
	}
	l.finish(key, err)
}

func (l *Ledger) setPhase(key string, phase refreshPhase) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s, ok := l.slots[key]; ok {
		s.phase = phase
		s.since = l.clock.MonoNow()
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (l *Ledger) finish(key string, err error) {
	now := l.clock.MonoNow()
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.slots[key]
	if !ok {
		return
	}
	s.phase = phaseIdle
	s.since = now
	if err == nil {
		s.failures = 0
		s.hasRetry = false
		s.hasErr = false
		s.errMsg = ""
		return
	}
	s.failures++
	wait := Backoff(s.failures)
	s.retryAt = monoAdd(now, wait)
	s.hasRetry = true
	s.errMsg = truncateRunes(err.Error(), maxRefreshErrorRunes)
	s.hasErr = true
	slog.Warn("model list refresh failed", "key", key, "failures", s.failures, "retry_in_s", int64(wait.Seconds()), "error", s.errMsg)
}

type Refresher struct {
	ledger *Ledger
	models *Models
	prefs  KindPrefs
	tools  ToolLookup
}

func NewRefresher(ledger *Ledger, models *Models, prefs KindPrefs, tools ToolLookup) *Refresher {
	return &Refresher{ledger: ledger, models: models, prefs: prefs, tools: tools}
}

func (r *Refresher) OnCacheMiss(ctx context.Context, host, kind string, identity *string) map[string]any {
	status := RefreshStatus{State: RefreshNone}
	if !r.prefs.KindDisabled(ctx, host, kind) && r.identityKnown(ctx, host, kind, identity) {
		var id *string
		if identity != nil {
			s := *identity
			id = &s
		}
		status = r.ledger.Schedule(CacheKey(host, kind, id), func(fctx context.Context) error {
			_, err := r.models.List(fctx, host, kind, id, true)
			return err
		})
	}
	return status.JSON(host, kind, identity)
}

func (r *Refresher) identityKnown(ctx context.Context, host, kind string, identity *string) bool {
	if identity == nil {
		return true
	}
	idn, ok := r.tools.Identity(ctx, host, *identity)
	return ok && idn.Kind == kind
}
