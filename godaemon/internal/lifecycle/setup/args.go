package setup

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func PermissionArgs(kind string, autoApprove bool, apiMode bool) []string {
	switch {
	case kinds.Harness(kind) == "claude" && autoApprove, kind == "agy" && autoApprove:
		return []string{"--dangerously-skip-permissions"}
	case kind == "codex" && autoApprove:
		return []string{"--yolo"}
	case kind == "grok" && autoApprove:
		return []string{"--always-approve"}
	case kind == muse.Kind && autoApprove && apiMode:
		return []string{"--trust-workspace", "--disable-sandbox", "--approval-mode", "never"}
	case kind == muse.Kind && autoApprove:
		return []string{"--trust-workspace", "--disable-sandbox", "--approval-mode", "never", "--contributor-mode", "on"}
	case kind == muse.Kind && apiMode:
		return []string{"--disable-sandbox"}
	case kind == muse.Kind:
		return []string{"--disable-sandbox", "--contributor-mode", "on"}
	case kind == "codex":
		return []string{"-c", `sandbox_mode="workspace-write"`}
	}
	return []string{}
}

func museHUDArgs() []string {
	var out []string
	for _, field := range []string{"context", "quota", "session_id"} {
		out = append(out, "-c", "tui.hud."+field+"=true")
	}
	return out
}

func allBytes(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func isLower(c byte) bool { return c >= 'a' && c <= 'z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func ModelArgs(bot db.Bot) []string {
	return ModelArgsCarried(bot, false, false)
}

func codexTier(bot db.Bot) string {
	if bot.Fast != 0 {
		return "priority"
	}
	return "default"
}

func ModelArgsCarried(bot db.Bot, tierCarried, effortCarried bool) []string {
	out := []string{}
	if m := trimmedOpt(bot.Model); m != "" {
		m = runaux.CanonicalModel(bot.Kind, m)
		if bot.Kind == muse.Kind {
			m, _ = muse.ResolveModel(m)
		}
		if kinds.Harness(bot.Kind) == "claude" {
			m, _ = muse.ResolveClaudeAPIModel(m)
		}
		switch kinds.Harness(bot.Kind) {
		case "claude", muse.Kind:
			out = append(out, "--model", m)
		case "codex", "grok":
			out = append(out, "-m", m)
		case "agy":
			out = append(out, "--model", runaux.AgyModelWithEffort(m, trimmedOpt(bot.Effort)))
		}
	}
	if e := trimmedOpt(bot.Effort); e != "" {
		switch kinds.Harness(bot.Kind) {
		case "claude":
			out = append(out, "--effort", strings.ToLower(e))
		case "grok", muse.Kind:
			out = append(out, "--reasoning-effort", strings.ToLower(e))
		case "codex":
			if !effortCarried {
				out = append(out, "-c", codexEffortKey+`="`+strings.ToLower(e)+`"`)
			}
		}
	}
	if bot.Kind == "codex" && !tierCarried {
		out = append(out, "-c", `service_tier="`+codexTier(bot)+`"`)
	}
	return out
}

type ModelLister interface {
	ModelsList(ctx context.Context, host, kind string) (map[string]any, error)
}

func EffortChecked(ctx context.Context, lister ModelLister, bot db.Bot, host string) db.Bot {
	effort, model := trimmedOpt(bot.Effort), trimmedOpt(bot.Model)
	if effort == "" || model == "" {
		return bot
	}
	list, err := lister.ModelsList(ctx, host, bot.Kind)
	if err != nil {
		return bot
	}
	models, _ := list["models"].([]any)
	for _, raw := range models {
		entry, _ := raw.(map[string]any)
		if id, ok := entry["id"].(string); !ok || id != model {
			continue
		}
		efforts, _ := entry["efforts"].([]any)
		if len(efforts) == 0 {
			return bot
		}
		for _, e := range efforts {
			if s, ok := e.(string); ok && s == effort {
				return bot
			}
		}
		logger.Warn("model does not accept this reasoning effort; starting without it", "bot", bot.Name, "model", model, "effort", effort)
		bot.Effort = nil
		return bot
	}
	return bot
}

func botArgs(bot db.Bot) []string {
	var out []string
	if err := serdejson.UnmarshalString(bot.ArgsJSON, &out); err != nil {
		return nil
	}
	return out
}

func botEnv(bot db.Bot) map[string]string {
	var out map[string]string
	if err := serdejson.UnmarshalString(bot.EnvJSON, &out); err != nil {
		return nil
	}
	return out
}
