package changelog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	cacheTTL               = 600 * time.Second
	maxConsecutiveFailures = 3
	maxFailureDuration     = 6 * time.Hour
)

type entry struct {
	text                string
	fetchedAt           time.Time
	lastSuccessAt       time.Time
	consecutiveFailures int
}

type InstalledVersion func(ctx context.Context, host, kind string) (string, error)

type Service struct {
	http      ports.APIHTTPPort
	clock     ports.Clock
	installed InstalledVersion

	mu      sync.Mutex
	entries map[string]*entry
}

func New(http ports.APIHTTPPort, clock ports.Clock, installed InstalledVersion) (*Service, error) {
	if http == nil || clock == nil || installed == nil {
		return nil, errors.New("changelog needs an HTTP port, a clock and a version probe")
	}
	return &Service{http: http, clock: clock, installed: installed, entries: map[string]*entry{}}, nil
}

func (s *Service) Fetch(ctx context.Context, kind string) (string, error) {
	if text, ok := s.cached(kind); ok {
		return text, nil
	}
	text, err := s.fetchFeed(ctx, kind)
	if err != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	return s.settle(kind, text, err)
}

func (s *Service) cached(kind string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[kind]
	if e == nil || e.consecutiveFailures != 0 || s.clock.Now().Sub(e.fetchedAt) >= cacheTTL {
		return "", false
	}
	return e.text, true
}

func (s *Service) settle(kind, text string, err error) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	if err == nil {
		s.entries[kind] = &entry{text: text, fetchedAt: now, lastSuccessAt: now}
		return text, nil
	}
	e := s.entries[kind]
	if e == nil {
		return "", err
	}
	e.consecutiveFailures++
	e.fetchedAt = now
	age := now.Sub(e.lastSuccessAt)
	about := []any{"kind", kind, "error", err, "consecutive", e.consecutiveFailures, "last_success_secs", int64(age.Seconds())}
	if e.consecutiveFailures <= maxConsecutiveFailures && age <= maxFailureDuration {
		slog.Warn("抓 CHANGELOG 暫時性失敗，沿用上次成功快取", about...)
		return e.text, nil
	}
	slog.Error("抓 CHANGELOG 連續失敗超過門檻，通知使用者", about...)
	return "", err
}

type Reply struct {
	Kind             string    `json:"kind"`
	Host             string    `json:"host"`
	InstalledVersion *string   `json:"installed_version"`
	FromVersion      *string   `json:"from_version"`
	Found            bool      `json:"found"`
	Sections         []Section `json:"sections"`
	SourceURL        string    `json:"source_url"`
	Error            *string   `json:"error"`
}

func versionOf(raw string) *string {
	if v, ok := triageledger.VersionString(raw); ok {
		return &v
	}
	return nil
}

func (s *Service) Lookup(ctx context.Context, host, kind, from, to string) Reply {
	reply := Reply{Kind: kind, Host: host, FromVersion: versionOf(from), Sections: []Section{}, SourceURL: sourceURL(kind)}
	failed := func(text string) Reply {
		reply.Error = &text
		return reply
	}
	if !HasFeed(kind) {
		return failed(kind + " 沒有 changelog 來源")
	}
	reply.InstalledVersion = versionOf(to)
	if reply.InstalledVersion == nil {
		v, err := s.installed(ctx, host, kind)
		if err != nil {
			return failed(err.Error())
		}
		reply.InstalledVersion = &v
	}
	target := *reply.InstalledVersion
	all, err := s.TargetSections(ctx, kind, target)
	if err != nil {
		return failed(err.Error())
	}
	if kind == "grok" {
		if v, ok := newest(all); ok {
			reply.SourceURL = SourceURLFor(kind, v)
		}
	}
	picked := Pick(all, reply.FromVersion, target)
	if len(picked) == 0 {
		return failed(fmt.Sprintf("CHANGELOG 裡沒有 %s 這一版的段落", target))
	}
	reply.Found, reply.Sections = true, picked
	return reply
}
