package changelog

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type InstalledVersion func(ctx context.Context, host, kind string) (string, error)

type Service struct {
	http      ports.APIHTTPPort
	clock     ports.Clock
	installed InstalledVersion
	files     ports.LocalFS
	bg        ports.BgTasks
	life      context.Context
	dir       string

	mu       sync.Mutex
	entries  map[string]*entry
	loaded   map[string]bool
	inflight map[string]*flight
}

func New(life context.Context, http ports.APIHTTPPort, clock ports.Clock, installed InstalledVersion, files ports.LocalFS, bg ports.BgTasks, dir string) (*Service, error) {
	if life == nil || http == nil || clock == nil || installed == nil || files == nil || bg == nil || dir == "" {
		return nil, errors.New("changelog needs a lifetime, an HTTP port, a clock, a version probe, a file port, background tasks and a data dir")
	}
	return &Service{
		http: http, clock: clock, installed: installed, files: files, bg: bg, life: life, dir: dir,
		entries: map[string]*entry{}, loaded: map[string]bool{}, inflight: map[string]*flight{},
	}, nil
}

func (s *Service) Fetch(ctx context.Context, kind string) (string, error) {
	return s.read(ctx, kind, s.feed(kind), nil)
}

func (s *Service) feed(kind string) loader {
	return func(ctx context.Context) (string, error) { return s.fetchFeed(ctx, kind) }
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

func covers(all []Section, to string) bool {
	return len(Pick(all, nil, to)) > 0
}
