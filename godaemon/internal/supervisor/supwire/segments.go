package supwire

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/idlesleep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/rolefaults"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type Segments struct {
	Store  *db.CoreStore
	Faults *rolefaults.Table
	Dog    *health.WatchdogRuntime
	Sleep  idlesleep.Deps
	Spawn  func(func())
	Emit   maint.Emit
	Log    *slog.Logger

	mu          sync.Mutex
	unavailable string
	skipped     sync.Map
	keepWarm    sync.Once
}

var _ controller.Segments = (*Segments)(nil)

func (s *Segments) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Segments) skip(segment, missing string) {
	if _, seen := s.skipped.LoadOrStore(segment, struct{}{}); !seen {
		s.log().Warn("supervisor tick segment is skipped: the Go daemon cannot run it yet", "segment", segment, "missing", missing)
	}
}

func (s *Segments) Skipped() []string {
	var out []string
	s.skipped.Range(func(k, _ any) bool {
		out = append(out, k.(string))
		return true
	})
	return out
}

func (s *Segments) ClassifyRoles(ctx context.Context) error {
	_, err := health.Classify(ctx, s.Store)
	return err
}

func (s *Segments) CoalescePatrol(ctx context.Context) error {
	_, err := store.CoalescePatrol(ctx, s.Store)
	return err
}

func (s *Segments) ResponderUnavailable(ctx context.Context) bool {
	reason := maint.ResponderUnavailable(ctx, s.Store, s.Faults.Reason)
	s.mu.Lock()
	s.unavailable = reason
	s.mu.Unlock()
	return reason != ""
}

func (s *Segments) ReassignStaleApprovals(ctx context.Context, responderUnavailable bool) {
	s.mu.Lock()
	reason := s.unavailable
	s.mu.Unlock()
	if !responderUnavailable {
		reason = ""
	} else if reason == "" {
		reason = maint.ResponderUnavailable(ctx, s.Store, s.Faults.Reason)
	}
	if _, err := maint.ReassignStaleApprovals(ctx, s.Store, reason, s.Emit); err != nil {
		s.log().Warn("could not reassign stale approvals", "error", err)
	}
}

func (s *Segments) ResponderNotify(context.Context) {
	s.skip("responder_notify", "responder.Notify upstream (quota, prompter, login probe) is not wired")
}

func (s *Segments) Watchdog(ctx context.Context) {
	if s.Dog == nil || s.Dog.StartManager == nil {
		s.skip("watchdog", "supervisor::start_manager")
		return
	}
	health.WatchdogTick(ctx, s.Store, *s.Dog)
}

func (s *Segments) ResponderWatchdog(context.Context) {
	s.skip("responder_watchdog", "responder.WatchdogTick upstream (lifecycle, quota) is not wired")
}

func (s *Segments) IdleSleep(ctx context.Context) {
	if s.Spawn == nil {
		s.skip("idle_sleep", "background spawner not wired")
		return
	}
	s.Sleep.Tick(ctx, s.Spawn)
}

func (s *Segments) PrimaryKeepWarm(context.Context) {
	s.keepWarm.Do(func() {
		s.log().Info("the keep-warm loop drives the primary keep-warm sweep; the supervisor tick does not run it again")
	})
}
