package releasetriage

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type IssueHint interface {
	ScheduleOpened(ctx context.Context, projectIDs []string, before []triageledger.IssueRef, after triageledger.Row)
}

type Options struct {
	Store  *db.CoreStore
	Config func() (config.Config, error)
	Gh     GhRunner
	Emit   func(kind string, payload map[string]any)
	Model  TriageModel
	Judge  IssueHint
	Gap    func() string
}

type Service struct {
	Options
	publishing chan struct{}
	analysing  chan struct{}
}

func New(o Options) *Service {
	return &Service{Options: o, publishing: make(chan struct{}, 1), analysing: make(chan struct{}, 1)}
}

func (s *Service) Ready() bool {
	return s != nil && s.Store != nil && s.Config != nil && s.Gh != nil && s.Emit != nil
}

func (s *Service) AnalysisGap() string {
	switch {
	case !s.Ready():
		return "release-triage service"
	case s.Model == nil:
		return "release-triage model"
	case s.Gap == nil:
		return "release-triage process gate"
	}
	return s.Gap()
}

func lock(ctx context.Context, held chan struct{}) (func(), error) {
	select {
	case held <- struct{}{}:
		return func() { <-held }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func upstream(err error) error {
	if Unavailable(err) {
		return &ports.LcError{Kind: ports.LcUnavailable, Message: err.Error(), Cause: err, Body: map[string]any{
			"error": "unavailable", "reason": "port_unavailable", "message": err.Error(), "retryable": false,
		}}
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func bad(message string) error {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func (s *Service) Cfg() (config.Config, error) {
	cfg, err := s.Config()
	if err != nil {
		return config.Config{}, upstream(err)
	}
	return cfg, nil
}

func (s *Service) hintAfterPublish(ctx context.Context, before []triageledger.IssueRef, kind, version string) {
	cfg, err := s.Config()
	if err != nil || !cfg.Judge.Enabled {
		return
	}
	if s.Judge == nil {
		slog.Warn("release-triage 開票後的撞題提示略過：judge 服務尚未接進 core", "kind", kind, "version", version)
		return
	}
	after, err := triageledger.Get(ctx, s.Store, kind, version)
	if err != nil || after == nil {
		return
	}
	s.Judge.ScheduleOpened(ctx, cfg.ReleaseTriage.ProjectIDs, before, *after)
}
