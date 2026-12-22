package deferredlive

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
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

type inFlight struct {
	Pending
	gen uint64
}

type Service struct {
	modelHeld func(ctx context.Context, botID string) bool

	d        Deps
	mu       sync.Mutex
	gen      uint64
	pending  map[string]Pending
	applying map[string]inFlight
}

func New(d Deps) (*Service, error) {
	if missing(d.Apply, d.Events, d.Clock, d.Tasks) {
		return nil, ErrMissingDeps
	}
	return &Service{d: d, pending: map[string]Pending{}, applying: map[string]inFlight{}}, nil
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
	if incompatible(p, queued) || incompatible(a.Pending, applying) {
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

func (s *Service) requeue(botID string, gen uint64, queued Pending) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.applying[botID]; !ok || cur.gen != gen {
		return
	}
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

func (s *Service) takeForApply(botID string) (Pending, uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.applying[botID]; busy {
		return Pending{}, 0, false
	}
	p, ok := s.pending[botID]
	if !ok {
		return Pending{}, 0, false
	}
	delete(s.pending, botID)
	s.gen++
	s.applying[botID] = inFlight{Pending: Pending{Fields: slices.Clone(p.Fields), BaselineRev: p.BaselineRev, TargetRev: p.TargetRev, SingleField: p.SingleField}, gen: s.gen}
	return p, s.gen, true
}

func (s *Service) finish(botID string, gen uint64) {
	s.mu.Lock()
	if cur, ok := s.applying[botID]; ok && cur.gen == gen {
		delete(s.applying, botID)
	}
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
	queued, gen, ok := s.takeForApply(botID)
	if !ok {
		return prompt.LiveApplyOutcome{}, false
	}
	defer s.finish(botID, gen)
	fields := slices.Clone(queued.Fields)
	if s.modelHeld != nil && slices.Contains(fields, "model") && s.modelHeld(ctx, botID) {
		fields = slices.DeleteFunc(fields, func(f string) bool { return f == "model" })
		if len(fields) == 0 {
			s.finish(botID, gen)
			if err := s.d.Events.Emit(ctx, "bot_changed", map[string]any{"bot_id": botID}); err != nil {
				slog.Warn("could not emit bot_changed", "bot", botID, "error", err)
			}
			return prompt.LiveApplyOutcome{Kind: prompt.LiveFailed, Reason: "turbo_holds_model"}, true
		}
	}
	outcome := s.d.Apply.ApplyLiveSettingWithRevision(ctx, botID, fields, queued.BaselineRev, queued.TargetRev)
	busy := outcome.Kind == prompt.LiveFailed && IsBusyReason(outcome.Reason)
	switch {
	case busy:
		s.requeue(botID, gen, queued)
	case outcome.Kind == prompt.LiveBookkeepingPending:
		s.finish(botID, gen)
		slog.Warn("deferred live apply is waiting for DB-only bookkeeping", "bot", botID, "fields", fields, "reason", outcome.Reason)
	case outcome.Kind == prompt.LiveFailed:
		s.finish(botID, gen)
		slog.Info("deferred live apply failed; the restart badge stays", "bot", botID, "fields", fields, "reason", outcome.Reason)
	default:
		s.finish(botID, gen)
	}
	if err := s.d.Events.Emit(ctx, "bot_changed", map[string]any{"bot_id": botID}); err != nil {
		slog.Warn("could not emit bot_changed", "bot", botID, "error", err)
	}
	if !busy && s.IsDeferred(botID) {
		s.Schedule(ctx, botID)
	}
	return outcome, true
}

func (s *Service) SetModelHeld(held func(ctx context.Context, botID string) bool) {
	s.modelHeld = held
}

func missing(vs ...any) bool {
	for _, v := range vs {
		if v == nil {
			return true
		}
		r := reflect.ValueOf(v)
		if k := r.Kind(); (k == reflect.Pointer || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Interface || k == reflect.Slice) && r.IsNil() {
			return true
		}
	}
	return false
}
