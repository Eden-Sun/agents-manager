package trust

import (
	"context"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	localHost    = "local"
	remoteBudget = 8 * time.Second
)

type Authority interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type Deps struct {
	Files       ports.LocalFS
	Exec        ports.HostExecPort
	Auth        Authority
	IdentityEnv func(ctx context.Context, host, name string) map[string]string
	LocalHome   func() string
	Now         func() time.Time
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Files == nil || d.Exec == nil || d.Auth == nil || d.IdentityEnv == nil || d.LocalHome == nil || d.Now == nil {
		return nil, errors.New("trust: a dependency is not wired")
	}
	return &Service{d: d}, nil
}

func (s *Service) merged(kind, existing string, paths []string) (string, bool, error) {
	switch kinds.Harness(kind) {
	case "claude":
		return ClaudeMerge(existing, paths)
	case "codex":
		return CodexMerge(existing, paths)
	case "grok":
		return GrokMerge(existing, paths, s.d.Now().Unix())
	case "agy":
		return AgyMerge(existing, paths)
	}
	return "", false, nil
}

func botEnv(bot db.Bot) map[string]string {
	var out map[string]string
	if err := serdejson.UnmarshalString(bot.EnvJSON, &out); err != nil {
		return nil
	}
	return out
}

func (s *Service) configEnv(ctx context.Context, bot db.Bot, host, home string) map[string]string {
	env := map[string]string{}
	if bot.Identity != nil && *bot.Identity != "" {
		for k, v := range s.d.IdentityEnv(ctx, host, *bot.Identity) {
			env[k] = config.ExpandHome(v, home)
		}
	}
	for k, v := range botEnv(bot) {
		env[k] = config.ExpandHome(v, home)
	}
	if bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		env["CLAUDE_CONFIG_DIR"] = muse.ClaudeAPIConfigDir(home)
	}
	return env
}

func (s *Service) ForStart(ctx context.Context, bot db.Bot, host, cwd string) []string {
	if host == localHost {
		return s.local(ctx, bot, cwd)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteBudget)
	defer cancel()
	done := make(chan []string, 1)
	go func() {
		defer gosafe.Recover("trust.Service.ForStart")
		done <- s.onHost(ctx, bot, host, cwd)
	}()
	select {
	case errs := <-done:
		return errs
	case <-ctx.Done():
		return []string{fmt.Sprintf("%s: pre-trusting the working directory took longer than %ds; left to the trust dialog", host, int(remoteBudget.Seconds()))}
	}
}

func (s *Service) local(ctx context.Context, bot db.Bot, cwd string) []string {
	home := s.d.LocalHome()
	if home == "" {
		return []string{"no home directory; cannot pre-trust the working directory"}
	}
	cwd = strings.TrimSpace(cwd)
	store, ok := StorePath(bot.Kind, s.configEnv(ctx, bot, localHost, home), home)
	if cwd == "" || !ok {
		return nil
	}
	paths := []string{Canonical(ctx, s.d.Files, cwd)}
	changed, err := UpdateFile(ctx, s.d.Files, store, func(existing string) (string, bool, error) { return s.merged(bot.Kind, existing, paths) })
	if err != nil {
		return []string{store + ": " + err.Error()}
	}
	if changed {
		slog.Info("pre-trusted agent workspace directories", "kind", bot.Kind, "store", store, "paths", paths)
	}
	return nil
}

func (s *Service) onHost(ctx context.Context, bot db.Bot, host, cwd string) []string {
	fence, err := s.d.Auth.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return []string{fmt.Sprintf("unknown host `%s`", host)}
	}
	home, err := s.d.Auth.Home(ctx, *fence)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot resolve the remote home: %v", host, err)}
	}
	cwd = strings.TrimSpace(cwd)
	store, ok := StorePath(bot.Kind, s.configEnv(ctx, bot, host, home), home)
	if cwd == "" || !ok {
		return nil
	}
	if err := s.markRemote(ctx, *fence, bot.Kind, store, cwd); err != nil {
		return []string{fmt.Sprintf("%s:%s: %v", host, store, err)}
	}
	return nil
}
