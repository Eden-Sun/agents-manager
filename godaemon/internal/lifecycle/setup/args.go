package setup

import (
	"context"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func PermissionArgs(kind string, autoApprove bool) []string {
	switch {
	case kind == "claude" && autoApprove, kind == "agy" && autoApprove:
		return []string{"--dangerously-skip-permissions"}
	case kind == "codex" && autoApprove:
		return []string{"--yolo"}
	case kind == "grok" && autoApprove:
		return []string{"--always-approve"}
	case kind == "codex":
		return []string{"-c", `sandbox_mode="workspace-write"`}
	}
	return []string{}
}

const agyDefaultModel = "gemini-3.8-flash-medium"

func isEffortSuffix(s string) bool {
	return s == "low" || s == "medium" || s == "high" || s == "xhigh"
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

func agyIsOrchestrator(slug string) bool {
	if slug == "gemini-pro-orchestrator" {
		return true
	}
	f, ok := strings.CutPrefix(slug, "gemini-pro-orchestrator-")
	return ok && f != "" && allBytes(f, func(c byte) bool { return isLower(c) || isDigit(c) || c == '-' })
}

func agyClaudeSlugOK(slug string) bool {
	parts := strings.Split(strings.TrimPrefix(slug, "claude-"), "-")
	if isEffortSuffix(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 || parts[0] == "" || !allBytes(parts[0], isLower) {
		return false
	}
	for _, v := range parts[1:] {
		if v == "" || !allBytes(v, isDigit) {
			return false
		}
	}
	return true
}

func agyModelAllowed(slug string) bool {
	if agyIsOrchestrator(slug) {
		return true
	}
	if strings.HasPrefix(slug, "claude-") {
		return agyClaudeSlugOK(slug)
	}
	rest, ok := strings.CutPrefix(slug, "gemini-")
	if !ok {
		return false
	}
	ver, _, _ := strings.Cut(rest, "-")
	parts := strings.Split(ver, ".")
	if len(parts) > 2 {
		return false
	}
	var nums [2]uint64
	for i, p := range parts {
		n, err := strconv.ParseUint(strings.TrimPrefix(p, "+"), 10, 32)
		if err != nil {
			return false
		}
		nums[i] = n
	}
	return nums[0] > 3 || (nums[0] == 3 && nums[1] >= 8)
}

func canonicalModel(kind, model string) string {
	if kind == "agy" && !agyModelAllowed(model) {
		return agyDefaultModel
	}
	switch {
	case kind == "codex" && (model == "gpt-5.6-sol" || model == "gpt-5.6-terra" || model == "gpt-6-sol"):
		return "gpt-6.1-sol"
	case kind == "codex" && model == "gpt-5.6-luna":
		return "gpt-6-luna"
	case kind == "claude" && model == "opus":
		return "claude-opus-5-5"
	}
	return model
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func agyModelWithEffort(model string, effort *string) string {
	last := model[strings.LastIndex(model, "-")+1:]
	if !strings.HasPrefix(model, "claude-") || isEffortSuffix(last) {
		return model
	}
	if effort != nil {
		if e := asciiLower(strings.TrimSpace(*effort)); isEffortSuffix(e) {
			return model + "-" + e
		}
	}
	return model
}

func ModelArgs(bot db.Bot) []string {
	out := []string{}
	if m := trimmedOpt(bot.Model); m != "" {
		m = canonicalModel(bot.Kind, m)
		switch bot.Kind {
		case "claude":
			out = append(out, "--model", m)
		case "codex", "grok":
			out = append(out, "-m", m)
		case "agy":
			out = append(out, "--model", agyModelWithEffort(m, bot.Effort))
		}
	}
	if e := trimmedOpt(bot.Effort); e != "" {
		switch bot.Kind {
		case "claude":
			out = append(out, "--effort", strings.ToLower(e))
		case "grok":
			out = append(out, "--reasoning-effort", strings.ToLower(e))
		case "codex":
			out = append(out, "-c", `model_reasoning_effort="`+strings.ToLower(e)+`"`)
		}
	}
	if bot.Kind == "codex" {
		tier := ""
		if bot.Fast != 0 {
			tier = "priority"
		}
		out = append(out, "-c", `service_tier="`+tier+`"`)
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
