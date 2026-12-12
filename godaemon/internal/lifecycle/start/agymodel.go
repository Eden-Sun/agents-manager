package start

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type ModelLister interface {
	ModelsList(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error)
}

type EffortChecker interface {
	EffortChecked(ctx context.Context, bot db.Bot, host string) db.Bot
}

func AgyModelUnlisted(ctx context.Context, lister ModelLister, bot db.Bot, host, model string) (string, bool) {
	if bot.Kind != "agy" {
		return "", false
	}
	list, err := lister.ModelsList(ctx, host, "agy", bot.Identity, false)
	if err != nil {
		return "", false
	}
	if src, _ := list["source"].(string); src != "agy-cli" {
		return "", false
	}
	if stale, ok := list["stale"].(bool); ok && stale {
		return "", false
	}
	raw, ok := list["models"].([]any)
	if !ok {
		return "", false
	}
	models := make([]runaux.Model, 0, len(raw))
	for _, m := range raw {
		mm, _ := m.(map[string]any)
		if mm == nil {
			mm = runaux.Model{}
		}
		models = append(models, mm)
	}
	return runaux.AgyModelFallback(models, model)
}

func (s *Service) AgyModelGuard(ctx context.Context, lister ModelLister, bot db.Bot, host string) db.Bot {
	if bot.Model == nil {
		return bot
	}
	model := strings.TrimSpace(*bot.Model)
	if model == "" {
		return bot
	}
	fallback, ok := AgyModelUnlisted(ctx, lister, bot, host, model)
	if !ok {
		return bot
	}
	who := "預設帳號"
	if bot.Identity != nil && *bot.Identity != "" {
		who = "身份 " + *bot.Identity
	}
	notice := fmt.Sprintf("設定的 %s 在此帳號（%s）不支援，已改用 %s 啟動。要換模型請到設定頁選這個帳號可用的模型。", model, who, fallback)
	slog.Warn("agy model is not in this identity's list; starting with its default", "bot", bot.Name, "model", model, "fallback", fallback)
	s.systemNote(ctx, ports.BotID(bot.ID), notice)
	out := bot
	out.Model = &fallback
	return out
}

func (s *Service) LaunchModelBot(ctx context.Context, lister ModelLister, effort EffortChecker, bot db.Bot, host string) db.Bot {
	b := s.AgyModelGuard(ctx, lister, bot, host)
	return effort.EffortChecked(ctx, b, host)
}

func CodexHomeDir(ctx context.Context, hosts Hosts, ids Identities, project db.Project, env map[string]any) (string, bool) {
	if v, ok := env["CODEX_HOME"].(string); ok {
		if t := strings.TrimSpace(v); t != "" {
			return t, true
		}
	}
	var home string
	if project.Host == localHost {
		home = ids.LocalHome()
		if home == "" {
			return "", false
		}
	} else {
		fence, err := hosts.Fence(ctx, project.Host)
		if err != nil || fence == nil {
			return "", false
		}
		h, err := hosts.Home(ctx, *fence)
		if err != nil {
			return "", false
		}
		home = h
	}
	return strings.TrimRight(home, "/") + "/.codex", true
}

func IdentityArgs(ctx context.Context, ids Identities, bot db.Bot, host string) []string {
	if bot.Identity == nil || *bot.Identity == "" {
		return nil
	}
	info := ids.ForHost(ctx, host, *bot.Identity)
	if info == nil {
		return nil
	}
	return info.Args
}
