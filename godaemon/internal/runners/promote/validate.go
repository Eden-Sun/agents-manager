package promote

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const BotNameRE = "1–32 個字，不可含 @ , : ;，空白只能單一個、夾在中間"

type Child struct {
	ManagedBy string
	Kind      string
	Name      string
	Host      string
	Deleted   bool
}

func CheckChild(c Child, hasChildren bool) error {
	if c.Deleted {
		return &ports.LcError{Kind: ports.LcNotFound, Body: map[string]any{"error": "bot"}}
	}
	if c.ManagedBy != "child" {
		return refuse("not_child", map[string]any{"message": "只有子 agent 需要升級；這顆本來就是頂層 bot。"})
	}
	if c.Kind != "claude" {
		return refuse("unsupported_kind", map[string]any{"kind": c.Kind})
	}
	if c.Host != "local" {
		return refuse("remote_not_supported", map[string]any{"host": c.Host})
	}
	if hasChildren {
		return refuse("has_children", map[string]any{"message": "它自己還有子 agent；先處理掉孫 agent 再升級。"})
	}
	return nil
}

func NextFreeName(wanted string, taken func(string) bool) string {
	base := wanted
	if i := strings.LastIndexByte(wanted, '-'); i >= 0 && i+1 < len(wanted) {
		digits := true
		for _, c := range wanted[i+1:] {
			if c < '0' || c > '9' {
				digits = false
				break
			}
		}
		if digits {
			base = wanted[:i]
		}
	}
	for n := 1; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		room := 32 - utf8.RuneCountInString(suffix)
		if room < 0 {
			room = 0
		}
		truncated := base
		if utf8.RuneCountInString(base) > room {
			truncated = string([]rune(base)[:room])
		}
		candidate := truncated + suffix
		if candidate != wanted && !taken(candidate) {
			return candidate
		}
	}
}

func PickName(childName string, requested *string, taken func(string) bool) (string, error) {
	explicit := ""
	if requested != nil {
		explicit = strings.TrimSpace(*requested)
	}
	wanted := childName
	if explicit != "" {
		wanted = explicit
	}
	if !lcaux.ValidBotName(wanted) {
		return "", &ports.LcError{Kind: ports.LcBad, Body: map[string]any{"error": "bot name: " + BotNameRE}}
	}
	if !taken(wanted) {
		return wanted, nil
	}
	if explicit != "" {
		return "", refuse("bot name already in use", map[string]any{"name": wanted})
	}
	return NextFreeName(wanted, taken), nil
}

func RequestedModel(req, child *string) *string {
	if req != nil {
		if m := strings.TrimSpace(*req); m != "" {
			return &m
		}
	}
	return child
}
