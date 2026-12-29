package config

import (
	"context"
	"log/slog"
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (s *Store) Fresh(ctx context.Context) (Config, error) {
	if err := s.lockCtx(ctx, "config read"); err != nil {
		return Config{}, err
	}
	defer s.unlock()
	if ctx.Err() == nil {
		path := s.link
		if runtime.GOOS == "windows" && !s.live {
			var err error
			path, err = s.target()
			if err != nil {
				return Config{}, err
			}
		}
		s.refreshHotLocked(ctx, path)
	}
	return s.fresh()
}

func (s *Store) refreshHotLocked(ctx context.Context, path string) {
	raw, parsed := s.disk.reload(ctx, s.fs, path)
	if parsed == nil {
		return
	}
	logHotChanges(s.link, s.cfg, *parsed)
	copyHotSections(&s.cfg, *parsed)
	s.hot = raw
}

func (s *Store) settleLocked(text []byte) {
	s.hot = nil
	s.disk.settle(text)
}

func logHotChanges(path string, old, next Config) {
	for _, c := range []struct {
		section string
		changed bool
	}{
		{"[build]", !sameValue(old.Build, next.Build)},
		{"[agents]", !sameValue(old.Agents, next.Agents)},
		{"[updates]", !sameValue(old.Updates, next.Updates)},
		{"[quota]", !sameValue(old.Quota, next.Quota)},
		{"[[executor_rules]]", !sameValue(old.ExecutorRules, next.ExecutorRules)},
		{"executor_rule_order", !sameValue(old.PickRuleOrder, next.PickRuleOrder)},
		{"[openai_api]", !sameValue(old.OpenAIAPI, next.OpenAIAPI)},
		{"[gemini_api]", !sameValue(old.GeminiAPI, next.GeminiAPI)},
		{"[claude_api] uses/groups or [changelog_translate]", !sameValue(hotClaude(old), hotClaude(next))},
	} {
		if c.changed {
			slog.Info("config.toml "+c.section+" changed on disk; using the new values", "path", path)
		}
	}
}

type hotClaudeCfg struct {
	Enabled          bool
	Uses, Groups     map[string]ClaudeAPIUseCfg
	TranslateEnabled bool
	Model, Effort    string
	MaxPerHour       uint32
}

func hotClaude(c Config) hotClaudeCfg {
	t := c.ChangelogTranslate
	return hotClaudeCfg{c.ClaudeAPI.Enabled, c.ClaudeAPI.Uses, c.ClaudeAPI.Groups, t.Enabled, t.Model, t.Effort, t.MaxPerHour}
}

func copyHotSections(dst *Config, src Config) {
	dst.Build, dst.Agents, dst.Updates, dst.Quota, dst.OpenAIAPI = src.Build, src.Agents, src.Updates, src.Quota, src.OpenAIAPI
	dst.ExecutorRules = src.ExecutorRules
	dst.PickRuleOrder = src.PickRuleOrder
	dst.ClaudeAPI.Enabled, dst.ClaudeAPI.Uses, dst.ClaudeAPI.Groups = src.ClaudeAPI.Enabled, src.ClaudeAPI.Uses, src.ClaudeAPI.Groups
	t := &dst.ChangelogTranslate
	t.Enabled, t.Model, t.Effort, t.MaxPerHour = src.ChangelogTranslate.Enabled, src.ChangelogTranslate.Model, src.ChangelogTranslate.Effort, src.ChangelogTranslate.MaxPerHour
}

type StoreReader struct{ Store *Store }

var _ ports.ConfigReader = StoreReader{}

func (StoreReader) PortMode() ports.Mode { return ports.ModeLive }

func (r StoreReader) Path() string { return r.Store.link }

func (r StoreReader) get(ctx context.Context, what string) (Config, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, &ports.PortError{Kind: ports.PortUnavailable, Message: what + " canceled", Cause: err}
	}
	return r.Store.Get()
}

func (r StoreReader) Snapshot(ctx context.Context) (ports.ConfigSnapshot, error) {
	cfg, err := r.get(ctx, "config snapshot")
	if err != nil {
		return ports.ConfigSnapshot{}, err
	}
	return configToSnapshot(cfg), nil
}

func (r StoreReader) AgentsFresh(ctx context.Context) (ports.AgentsConfig, error) {
	if err := ctx.Err(); err != nil {
		return ports.AgentsConfig{}, &ports.PortError{Kind: ports.PortUnavailable, Message: "agents_fresh canceled", Cause: err}
	}
	cfg, err := r.Store.Fresh(ctx)
	if err != nil {
		return ports.AgentsConfig{}, err
	}
	return cfg.Agents.ToPort(), nil
}

func (r StoreReader) Identity(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error) {
	cfg, err := r.get(ctx, "config identity")
	if err != nil {
		return nil, err
	}
	return identityIn(cfg, host, name), nil
}

func (r StoreReader) Host(ctx context.Context, name ports.HostID) (*ports.HostCfgInfo, error) {
	cfg, err := r.get(ctx, "config host")
	if err != nil {
		return nil, err
	}
	return hostIn(cfg, name), nil
}
