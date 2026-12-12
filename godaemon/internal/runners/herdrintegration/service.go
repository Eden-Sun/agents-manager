package herdrintegration

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	LoopName   = "herdr integration watcher"
	SweepEvery = 600 * time.Second
	FirstDelay = 60 * time.Second

	EventAutoInstall = "herdr_integration_auto_install"
)

type Hosts interface {
	Names() []string
	Connected(host string) bool
}

type Tools interface {
	Snapshot(host string) (tools.HostTools, bool)
}

type Deps struct {
	Hosts Hosts
	Tools Tools
	Ops   Ops
	Emit  func(ctx context.Context, kind string, payload any) error
	Clock ports.Clock
}

type Service struct {
	d     Deps
	watch *Watch
}

func New(d Deps) (*Service, error) {
	switch {
	case d.Hosts == nil:
		return nil, errors.New("herdrintegration: Hosts is required")
	case d.Tools == nil:
		return nil, errors.New("herdrintegration: Tools is required")
	case d.Ops == nil:
		return nil, errors.New("herdrintegration: Ops is required")
	case d.Emit == nil:
		return nil, errors.New("herdrintegration: Emit is required")
	case d.Clock == nil:
		return nil, errors.New("herdrintegration: Clock is required")
	}
	return &Service{d: d, watch: NewWatch()}, nil
}

func (s *Service) StatusJSON() map[string]any {
	return map[string]any{"hosts": s.watch.Snapshot()}
}

func (s *Service) loggedIn() map[Login]bool {
	out := map[Login]bool{}
	for _, host := range s.d.Hosts.Names() {
		ht, ok := s.d.Tools.Snapshot(host)
		if !ok {
			continue
		}
		for _, t := range AutoInstallTargets {
			if info, ok := ht.Tools[t.Tool]; ok && info.Installed && info.LoggedIn != nil && *info.LoggedIn {
				out[Login{host, t.Tool}] = true
			}
		}
	}
	return out
}

func (s *Service) Install(ctx context.Context, host, name string) (map[string]any, error) {
	if !slices.Contains(s.d.Hosts.Names(), host) {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	return s.watch.Install(ctx, s.d.Ops, host, name, s.loggedIn())
}

func (s *Service) Tick(ctx context.Context) {
	var list []Host
	for _, name := range s.d.Hosts.Names() {
		list = append(list, Host{Name: name, Connected: name == hosts.LocalHost || s.d.Hosts.Connected(name)})
	}
	s.watch.Sweep(ctx, s.d.Ops, list)
	for _, o := range s.watch.AutoInstall(ctx, s.d.Ops, list, s.loggedIn()) {
		payload := map[string]any{"host": o.Host, "name": o.Name, "ok": o.OK, "state": optional(o.State), "error": optional(o.Error)}
		if err := s.d.Emit(context.WithoutCancel(ctx), EventAutoInstall, payload); err != nil {
			slog.Warn("herdr_integration_auto_install not emitted", "host", o.Host, "integration", o.Name, "error", err)
		}
	}
}

func (s *Service) Run(ctx context.Context) {
	for delay := FirstDelay; s.d.Clock.Sleep(ctx, delay) == nil; delay = SweepEvery {
		s.Tick(ctx)
	}
}
