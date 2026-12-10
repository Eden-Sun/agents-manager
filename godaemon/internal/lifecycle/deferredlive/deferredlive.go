package deferredlive

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const IdleSettle = 1500 * time.Millisecond

var ErrMissingDeps = errors.New("deferredlive: missing deps")

type Applier interface {
	ApplyLiveSettingWithRevision(ctx context.Context, botID string, fields []string, baseline, target string) prompt.LiveApplyOutcome
}

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Deps struct {
	Apply  Applier
	Events Emitter
	Clock  ports.Clock
	Tasks  ports.BgTasks
}

type Pending struct {
	Fields      []string
	BaselineRev string
	TargetRev   string
	SingleField bool
}

type Service struct {
	d        Deps
	mu       sync.Mutex
	pending  map[string]Pending
	applying map[string]Pending
}

func New(d Deps) (*Service, error) {
	if d.Apply == nil || d.Events == nil || d.Clock == nil || d.Tasks == nil {
		return nil, ErrMissingDeps
	}
	return &Service{d: d, pending: map[string]Pending{}, applying: map[string]Pending{}}, nil
}

func IsBusyReason(reason string) bool {
	if reason == "slash_gate: agent_busy" || reason == "slash_gate: turn_in_flight" {
		return true
	}
	rest, ok := strings.CutPrefix(reason, "codex: ")
	return ok && rest == string(live.ReasonBusyNotReady)
}

func known(field string) bool { return field == "model" || field == "effort" || field == "fast" }

func (s *Service) Defer(botID string, fields []string, baseline, target string, single bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	incompatible := func(cur Pending, ok bool) bool {
		if !ok {
			return false
		}
		return cur.SingleField != single || (single && slices.ContainsFunc(cur.Fields, func(f string) bool { return !slices.Contains(fields, f) }))
	}
	p, queued := s.pending[botID]
	a, applying := s.applying[botID]
	if incompatible(p, queued) || incompatible(a, applying) {
		return false
	}
	if !queued {
		p = Pending{BaselineRev: baseline, SingleField: single}
	}
	p.TargetRev = target
	for _, f := range fields {
		if known(f) && !slices.Contains(p.Fields, f) {
			p.Fields = append(p.Fields, f)
		}
	}
	s.pending[botID] = p
	return true
}

func (s *Service) requeue(botID string, queued Pending) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.applying, botID)
	newer, ok := s.pending[botID]
	if !ok {
		s.pending[botID] = queued
		return
	}
	newer.BaselineRev = queued.BaselineRev
	for _, f := range queued.Fields {
		if !slices.Contains(newer.Fields, f) {
			newer.Fields = append(newer.Fields, f)
		}
	}
	s.pending[botID] = newer
}

func (s *Service) RetainBots(live []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.pending {
		if !slices.Contains(live, id) {
			delete(s.pending, id)
		}
	}
	for id := range s.applying {
		if !slices.Contains(live, id) {
			delete(s.applying, id)
		}
	}
}

func (s *Service) IsDeferred(botID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.pending[botID]
	return ok
}

func (s *Service) take(botID string) (Pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[botID]
	delete(s.pending, botID)
	return p, ok
}

func (s *Service) takeForApply(botID string) (Pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.applying[botID]; busy {
		return Pending{}, false
	}
	p, ok := s.pending[botID]
	if !ok {
		return Pending{}, false
	}
	delete(s.pending, botID)
	s.applying[botID] = Pending{Fields: slices.Clone(p.Fields), BaselineRev: p.BaselineRev, TargetRev: p.TargetRev, SingleField: p.SingleField}
	return p, true
}

func (s *Service) finish(botID string) {
	s.mu.Lock()
	delete(s.applying, botID)
	s.mu.Unlock()
}

func (s *Service) Schedule(ctx context.Context, botID string) {
	if !s.IsDeferred(botID) {
		return
	}
	s.d.Tasks.Go(context.WithoutCancel(ctx), "deferred live apply", func(task context.Context) {
		if err := s.d.Clock.Sleep(task, IdleSettle); err != nil {
			return
		}
		s.ApplyOnce(task, botID)
	})
}

func (s *Service) ApplyOnce(ctx context.Context, botID string) (prompt.LiveApplyOutcome, bool) {
	queued, ok := s.takeForApply(botID)
	if !ok {
		return prompt.LiveApplyOutcome{}, false
	}
	fields := slices.Clone(queued.Fields)
	outcome := s.d.Apply.ApplyLiveSettingWithRevision(ctx, botID, fields, queued.BaselineRev, queued.TargetRev)
	busy := outcome.Kind == prompt.LiveFailed && IsBusyReason(outcome.Reason)
	switch {
	case busy:
		s.requeue(botID, queued)
	case outcome.Kind == prompt.LiveBookkeepingPending:
		s.finish(botID)
		slog.Warn("deferred live apply is waiting for DB-only bookkeeping", "bot", botID, "fields", fields, "reason", outcome.Reason)
	case outcome.Kind == prompt.LiveFailed:
		s.finish(botID)
		slog.Info("deferred live apply failed; the restart badge stays", "bot", botID, "fields", fields, "reason", outcome.Reason)
	default:
		s.finish(botID)
	}
	if err := s.d.Events.Emit(ctx, "bot_changed", map[string]any{"bot_id": botID}); err != nil {
		slog.Warn("could not emit bot_changed", "bot", botID, "error", err)
	}
	if !busy && s.IsDeferred(botID) {
		s.Schedule(ctx, botID)
	}
	return outcome, true
}
