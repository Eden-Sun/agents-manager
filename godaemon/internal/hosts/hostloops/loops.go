package hostloops

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	DetectLoop   = "tools-detect"
	AliasLoop    = "tools-alias-poller"
	BaselineLoop = "host-baseline-poller"
	VersionLoop  = "herdr-version-poller"
	PermsLoop    = "remote-perms-poller"

	AliasEvery    = 60 * time.Second
	BaselineEvery = 6 * time.Hour
	VersionEvery  = 60 * time.Second
	VersionBudget = 45 * time.Second
	PermsEvery    = 300 * time.Second
)

type Loop struct {
	Name string
	Run  func(context.Context)
}

type Hosts interface {
	Names() []string
	Fence(ctx context.Context, host string) (*ports.HostFence, error)
	Connected(host string) bool
}

type Detector interface {
	Detect(ctx context.Context, host string, fence ports.HostFence) (checkedAt string, err error)
}

type DetectHooks interface {
	HostChanged(ctx context.Context, fence ports.HostFence)
	BaselineDetected(ctx context.Context, host string, fence ports.HostFence, checkedAt string)
}

type Aliases interface {
	Cached(host string) ([]tools.Identity, bool)
	Poll(ctx context.Context, host string, fence ports.HostFence) ([]tools.Identity, bool)
}

type Versions interface {
	ProbeCLI(ctx context.Context, host string, fence ports.HostFence) *string
	Refresh(ctx context.Context, host string, fence ports.HostFence, cli *string) bool
}

type Deps struct {
	Hosts       Hosts
	Detector    Detector
	DetectHooks DetectHooks
	Aliases     Aliases
	Versions    Versions
	Exec        ports.HostExecPort
	Instance    string

	AliasEvery    time.Duration
	BaselineEvery time.Duration
	VersionEvery  time.Duration
	VersionBudget time.Duration
	PermsEvery    time.Duration
}

type Set struct {
	d Deps

	detects  *jobQueue
	tightens *jobQueue

	owedMu sync.Mutex
	owed   map[string]struct{}
}

func New(d Deps) (*Set, error) {
	switch {
	case d.Hosts == nil:
		return nil, errors.New("hostloops: Hosts is required")
	case d.Detector == nil:
		return nil, errors.New("hostloops: Detector is required")
	case d.DetectHooks == nil:
		return nil, errors.New("hostloops: DetectHooks is required")
	case d.Aliases == nil:
		return nil, errors.New("hostloops: Aliases is required")
	case d.Versions == nil:
		return nil, errors.New("hostloops: Versions is required")
	case d.Exec == nil:
		return nil, errors.New("hostloops: Exec is required")
	}
	return &Set{d: d, detects: newJobQueue(), tightens: newJobQueue(), owed: map[string]struct{}{}}, nil
}

func or(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

func (s *Set) Loops() []Loop {
	return []Loop{
		{DetectLoop, s.runDetect},
		{AliasLoop, func(ctx context.Context) { every(ctx, or(s.d.AliasEvery, AliasEvery), s.pollAliases) }},
		{BaselineLoop, func(ctx context.Context) { every(ctx, or(s.d.BaselineEvery, BaselineEvery), s.recheckBaseline) }},
		{VersionLoop, func(ctx context.Context) { every(ctx, or(s.d.VersionEvery, VersionEvery), s.RefreshVersions) }},
		{PermsLoop, s.runPerms},
	}
}

func every(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	t := time.NewTimer(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		fn(ctx)
		t.Reset(interval)
	}
}

func (s *Set) Detect(host string) { s.detects.push(host) }

func (s *Set) runDetect(ctx context.Context) {
	defer s.detects.stop()
	for {
		for _, host := range s.detects.take() {
			s.detects.start(ctx, host, s.detectOnce)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.detects.wake:
		}
	}
}

func (s *Set) detectOnce(ctx context.Context, host string) {
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	checkedAt, err := s.d.Detector.Detect(ctx, host, *fence)
	switch {
	case err == nil:
		s.d.DetectHooks.HostChanged(ctx, *fence)
		s.d.DetectHooks.BaselineDetected(ctx, host, *fence, checkedAt)
	case errors.Is(err, tools.ErrSuperseded):
		slog.Info(err.Error(), "host", host)
	default:
		slog.Warn("tool detection failed", "host", host, "error", err)
	}
}

func (s *Set) pollAliases(ctx context.Context) {
	for _, name := range s.d.Hosts.Names() {
		cached, ok := s.d.Aliases.Cached(name)
		if !ok || (name != hosts.LocalHost && !s.d.Hosts.Connected(name)) {
			continue
		}
		fence, err := s.d.Hosts.Fence(ctx, name)
		if err != nil || fence == nil {
			continue
		}
		now, ok := s.d.Aliases.Poll(ctx, name, *fence)
		if !ok || identitiesEqual(now, cached) {
			continue
		}
		slog.Info("ccN aliases changed; re-detecting", "host", name, "before", identityNames(cached), "after", identityNames(now))
		s.Detect(name)
	}
}

func identitiesEqual(a, b []tools.Identity) bool {
	return slices.EqualFunc(a, b, func(x, y tools.Identity) bool {
		return x.Name == y.Name && x.Kind == y.Kind && x.Host == y.Host && mapsEqual(x.Env, y.Env) && slices.Equal(x.Args, y.Args)
	})
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func identityNames(list []tools.Identity) []string {
	out := make([]string, 0, len(list))
	for _, i := range list {
		out = append(out, i.Name)
	}
	return out
}

func (s *Set) recheckBaseline(context.Context) {
	for _, name := range s.d.Hosts.Names() {
		if s.d.Hosts.Connected(name) {
			s.Detect(name)
		}
	}
}

func (s *Set) RefreshVersions(ctx context.Context) {
	var wg sync.WaitGroup
	budget := or(s.d.VersionBudget, VersionBudget)
	for _, name := range s.d.Hosts.Names() {
		wg.Add(1)
		go func() {
			defer gosafe.Recover("hostloops.Set.RefreshVersions")
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, budget)
			defer cancel()
			s.refreshVersion(pctx, name)
			if ctx.Err() == nil && errors.Is(pctx.Err(), context.DeadlineExceeded) {
				slog.Warn("herdr version probe ran past its budget; skipped this round", "host", name)
			}
		}()
	}
	wg.Wait()
}

func (s *Set) refreshVersion(ctx context.Context, host string) {
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	cli := s.d.Versions.ProbeCLI(ctx, host, *fence)
	if ctx.Err() != nil {
		return
	}
	s.d.Versions.Refresh(ctx, host, *fence, cli)
}
