package consolebalance

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	ClaudeLoopName = "claude-console-balance"
	OpenAILoopName = "openai-console-balance"

	statusOK          = "ok"
	statusLoggedOut   = "logged_out"
	statusParseFailed = "parse_failed"
	statusError       = "error"

	minIntervalMinutes = 5
	idleWait           = 300 * time.Second
	shadowRefusal      = "影子模式不讀 console 登入態"
)

type snapshot struct {
	status    string
	fetchedAt string
	reason    string
	data      map[string]any
}

type slot struct {
	mu   sync.Mutex
	last *snapshot
}

func (s *slot) set(v *snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = v
}

func (s *slot) body(configured bool) map[string]any {
	if !configured {
		return map[string]any{"status": "not_configured"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return map[string]any{"status": statusError, "error": "pending"}
	}
	out := map[string]any{"status": s.last.status, "fetched_at": s.last.fetchedAt}
	if s.last.status == statusOK {
		for key, value := range s.last.data {
			out[key] = value
		}
	}
	if s.last.reason != "" {
		out["error"] = s.last.reason
	}
	return out
}

type Service struct {
	Config func() (config.Config, error)
	Files  ports.LocalFS
	Exec   ports.HostExecPort
	Fence  func(context.Context) (ports.HostFence, error)
	HTTP   ports.APIHTTPPort
	Clock  ports.Clock

	claude slot
	openai slot

	mu            sync.Mutex
	refreshFailed string
}

type target struct {
	statePath string
	every     time.Duration
	orgID     string
	zone      *time.Location
}

func absoluteStatePath(stateFile string) (string, error) {
	if stateFile == "" {
		return "", os.ErrNotExist
	}
	return filepath.Abs(config.ExpandHome(stateFile, os.Getenv("HOME")))
}

func (s *Service) target(ctx context.Context, enabled bool, stateFile string, minutes uint64) *target {
	if !enabled {
		return nil
	}
	path, err := absoluteStatePath(stateFile)
	if err != nil {
		return nil
	}
	if st, err := s.Files.Stat(ctx, path); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	return &target{statePath: path, every: interval(minutes)}
}

func interval(minutes uint64) time.Duration {
	const longest = uint64(1<<63-1) / uint64(time.Minute)
	return time.Duration(min(max(minutes, minIntervalMinutes), longest)) * time.Minute
}

func (s *Service) claudeTarget(ctx context.Context, cfg config.Config) *target {
	c := cfg.ClaudeAPI
	return s.target(ctx, c.ConsoleBalanceEnabled, c.ConsoleStateFile, c.ConsoleBalanceIntervalMinutes)
}

func (s *Service) openAITarget(ctx context.Context, cfg config.Config) *target {
	c := cfg.OpenAIAPI
	t := s.target(ctx, c.Enabled && c.ConsoleBalanceEnabled, c.ConsoleStateFile, c.ConsoleBalanceIntervalMinutes)
	if t == nil {
		return nil
	}
	if c.ConsoleOrgID != nil {
		t.orgID = *c.ConsoleOrgID
	}
	t.zone = zoneOf(cfg.Agents.TimeZone())
	return t
}

func zoneOf(name string) *time.Location {
	for _, candidate := range []string{name, ports.DefaultUserTimeZone} {
		if candidate == "" || candidate == "Local" {
			continue
		}
		if loc, err := time.LoadLocation(candidate); err == nil {
			return loc
		}
	}
	return time.UTC
}

func (s *Service) ClaudeBody(ctx context.Context, cfg config.Config) map[string]any {
	return s.claude.body(s.claudeTarget(ctx, cfg) != nil)
}

func (s *Service) OpenAIBody(ctx context.Context, cfg config.Config) map[string]any {
	return s.openai.body(s.openAITarget(ctx, cfg) != nil)
}

func (s *Service) ClaudeLive() bool {
	return s.Exec.PortMode() == ports.ModeLive && s.Files.PortMode() == ports.ModeLive
}

func (s *Service) OpenAILive() bool {
	return s.HTTP.PortMode() == ports.ModeLive && s.Files.PortMode() == ports.ModeLive
}

func (s *Service) RunClaude(ctx context.Context) {
	s.loop(ctx, "claude", &s.claude, s.ClaudeLive, func(c config.Config) string { return c.ClaudeAPI.ConsoleStateFile }, s.claudeTarget, s.fetchClaude)
}

func (s *Service) RunOpenAI(ctx context.Context) {
	s.loop(ctx, "openai", &s.openai, s.OpenAILive, func(c config.Config) string { return c.OpenAIAPI.ConsoleStateFile }, s.openAITarget, s.fetchOpenAI)
}

func (s *Service) loop(ctx context.Context, vendor string, kept *slot, live func() bool, stateFile func(config.Config) string, pick func(context.Context, config.Config) *target, fetch func(context.Context, target) snapshot) {
	for ctx.Err() == nil {
		wait := idleWait
		if cfg, err := s.Config(); err != nil {
			slog.Warn("console balance: config unreadable", "vendor", vendor, "error", err)
		} else {
			if s.Files.PortMode() == ports.ModeLive {
				if path, err := absoluteStatePath(stateFile(cfg)); err == nil {
					s.cleanStale(ctx, path, vendor == "openai")
				}
			}
			wait = s.refresh(ctx, vendor, kept, live, pick(ctx, cfg), fetch)
		}
		if s.Clock.Sleep(ctx, wait) != nil {
			return
		}
	}
}

func (s *Service) refresh(ctx context.Context, vendor string, kept *slot, live func() bool, t *target, fetch func(context.Context, target) snapshot) time.Duration {
	if t == nil {
		kept.set(nil)
		return idleWait
	}
	got := snapshot{status: statusError, reason: shadowRefusal}
	reached := live()
	if reached {
		got = fetch(ctx, *t)
	}
	if ctx.Err() == nil {
		got.fetchedAt = rstime.Time{Instant: s.Clock.Now()}.ISOMillis()
		if reached && got.status != statusOK {
			slog.Warn("console balance: fetch did not succeed", "vendor", vendor, "status", got.status, "error", got.reason)
		}
		kept.set(&got)
	}
	return t.every
}
