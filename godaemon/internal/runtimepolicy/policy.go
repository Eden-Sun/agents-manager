package runtimepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const claudeDefaultContextTokens uint32 = 400_000

var ErrNotAnObject = errors.New("執行期設定必須是 JSON 物件")

type RuntimeSettings struct {
	ContextTokens      *uint32 `json:"context_tokens,omitempty"`
	KeepWarm           *bool   `json:"keep_warm,omitempty"`
	KeepWarmAfterMin   *int64  `json:"keep_warm_after_min,omitempty"`
	HotCompactAfterMin *int64  `json:"hot_compact_after_min,omitempty"`
	HotCompactMinPct   *int64  `json:"hot_compact_min_pct,omitempty"`
	WebSearch          *bool   `json:"web_search,omitempty"`
	WebFetch           *bool   `json:"web_fetch,omitempty"`
}

type Effective struct {
	ContextTokens      *uint32
	KeepWarm           *bool
	KeepWarmAfterMin   *int64
	HotCompactAfterMin *int64
	HotCompactMinPct   *int64
	WebSearch          *bool
	WebFetch           *bool
}

func Parse(raw string) (RuntimeSettings, error) {
	var s RuntimeSettings
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return s, ErrNotAnObject
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return RuntimeSettings{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return RuntimeSettings{}, errors.New("執行期設定的 JSON 後面多了內容")
	}
	return s, nil
}

func pick[T any](f func(*RuntimeSettings) *T, botOverride, role *RuntimeSettings) *T {
	if botOverride != nil {
		if v := f(botOverride); v != nil {
			return v
		}
	}
	if role != nil {
		return f(role)
	}
	return nil
}

func Merge(botOverride, role *RuntimeSettings) Effective {
	return Effective{
		ContextTokens:      pick(func(s *RuntimeSettings) *uint32 { return s.ContextTokens }, botOverride, role),
		KeepWarm:           pick(func(s *RuntimeSettings) *bool { return s.KeepWarm }, botOverride, role),
		KeepWarmAfterMin:   pick(func(s *RuntimeSettings) *int64 { return s.KeepWarmAfterMin }, botOverride, role),
		HotCompactAfterMin: pick(func(s *RuntimeSettings) *int64 { return s.HotCompactAfterMin }, botOverride, role),
		HotCompactMinPct:   pick(func(s *RuntimeSettings) *int64 { return s.HotCompactMinPct }, botOverride, role),
		WebSearch:          pick(func(s *RuntimeSettings) *bool { return s.WebSearch }, botOverride, role),
		WebFetch:           pick(func(s *RuntimeSettings) *bool { return s.WebFetch }, botOverride, role),
	}
}

func DefaultContextTokensFor(kind string, isShareBot bool) *uint32 {
	if isShareBot || kind == "agy" || kind == "claude" {
		v := claudeDefaultContextTokens
		return &v
	}
	return nil
}

func ForBot(kind string, isShareBot bool, botOverride, role *RuntimeSettings) Effective {
	eff := Merge(botOverride, role)
	if eff.ContextTokens == nil {
		eff.ContextTokens = DefaultContextTokensFor(kind, isShareBot)
	}
	return eff
}

func ForKind(kind string, botOverride, role *RuntimeSettings) Effective {
	return ForBot(kind, false, botOverride, role)
}

func parseOptional(raw *string) *RuntimeSettings {
	if raw == nil {
		return nil
	}
	s, err := Parse(*raw)
	if err != nil {
		return nil
	}
	return &s
}

func roleSettings(p *db.Project, role *string) *RuntimeSettings {
	if p == nil || role == nil {
		return nil
	}
	var policy map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p.RolePolicyJSON), &policy); err != nil {
		return nil
	}
	raw, ok := policy[*role]
	if !ok {
		return nil
	}
	s, err := Parse(string(raw))
	if err != nil {
		return nil
	}
	return &s
}

func EffectiveRuntime(ctx context.Context, q db.CoreConn, bot *db.Bot) (Effective, error) {
	project, err := db.ProjectByID(ctx, q, bot.ProjectID)
	if err != nil {
		return Effective{}, err
	}
	isShare, err := db.IsShareBot(ctx, q, bot.ID)
	if err != nil {
		isShare = false
	}
	return ForBot(bot.Kind, isShare, parseOptional(bot.RuntimeOverrideJSON), roleSettings(project, bot.Role)), nil
}
