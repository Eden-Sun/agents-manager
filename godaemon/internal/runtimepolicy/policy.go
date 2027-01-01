package runtimepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const claudeDefaultContextTokens uint32 = 400_000

var ErrNotAnObject = errors.New("執行期設定必須是 JSON 物件")

type RuntimeSettings struct {
	ContextTokens      *uint32 `json:"context_tokens,omitempty"`
	KeepWarm           *bool   `json:"keep_warm,omitempty"`
	KeepWarmAfterMin   *int64  `json:"keep_warm_after_min,omitempty"`
	HotCompactAfterMin *int64  `json:"hot_compact_after_min,omitempty"`
	HotCompactMinPct   *int64  `json:"hot_compact_min_pct,omitempty"`
	KeepWarmRounds     *int64  `json:"keep_warm_rounds,omitempty"`
	WebSearch          *bool   `json:"web_search,omitempty"`
	WebFetch           *bool   `json:"web_fetch,omitempty"`
}

type Effective struct {
	ContextTokens      *uint32
	KeepWarm           *bool
	KeepWarmAfterMin   *int64
	HotCompactAfterMin *int64
	HotCompactMinPct   *int64
	KeepWarmRounds     *int64
	WebSearch          *bool
	WebFetch           *bool
}

func Parse(raw string) (RuntimeSettings, error) {
	var s RuntimeSettings
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return s, ErrNotAnObject
	}
	if err := serdejson.UnmarshalStringWithOptions(trimmed, &s, serdejson.UnmarshalOptions{DenyUnknownFields: true}); err != nil {
		return RuntimeSettings{}, err
	}
	return s, nil
}

type KeepWarmTuning struct {
	Enabled           *bool
	KeepWarmAfterSecs int64
	CompactAfterSecs  *int64
	MinContextPct     *float64
}

func (e Effective) KeepWarmTuning(defaultKeepWarmSecs int64) KeepWarmTuning {
	keep := defaultKeepWarmSecs
	if m := e.KeepWarmAfterMin; m != nil && *m >= 5 && *m <= 59 {
		keep = *m * 60
	}
	var compact *int64
	if m := e.HotCompactAfterMin; m != nil && *m > keep/60 {
		v := *m * 60
		compact = &v
	}
	var minPct *float64
	if p := e.HotCompactMinPct; p != nil {
		v := float64(*p)
		minPct = &v
	}
	return KeepWarmTuning{
		Enabled:           e.KeepWarm,
		KeepWarmAfterSecs: keep,
		CompactAfterSecs:  compact,
		MinContextPct:     minPct,
	}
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
		KeepWarmRounds:     pick(func(s *RuntimeSettings) *int64 { return s.KeepWarmRounds }, botOverride, role),
		WebSearch:          pick(func(s *RuntimeSettings) *bool { return s.WebSearch }, botOverride, role),
		WebFetch:           pick(func(s *RuntimeSettings) *bool { return s.WebFetch }, botOverride, role),
	}
}

func DefaultContextTokensFor(kind string, isShareBot bool) *uint32 {
	if isShareBot || kind == "agy" || kinds.Harness(kind) == "claude" {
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
	if err := serdejson.UnmarshalString(p.RolePolicyJSON, &policy); err != nil {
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

func supportsKeepWarmRounds(kind string) bool {
	return kinds.Harness(kind) == "claude" || kind == "codex"
}

func MayKeepWarmRounds(projectMode string, bot *db.Bot) bool {
	return projectMode != "expert" && supportsKeepWarmRounds(bot.Kind) && (bot.RuntimeOverrideJSON != nil || bot.Role != nil)
}

func ManualKeepWarmRounds(ctx context.Context, q db.CoreConn, projectMode string, bot *db.Bot) (int64, error) {
	if !MayKeepWarmRounds(projectMode, bot) {
		return 0, nil
	}
	effective, err := EffectiveRuntime(ctx, q, bot)
	if err != nil {
		return 0, err
	}
	if n := effective.KeepWarmRounds; n != nil && *n >= keepWarmRoundsMin && *n <= keepWarmRoundsMax {
		return *n, nil
	}
	return 0, nil
}
