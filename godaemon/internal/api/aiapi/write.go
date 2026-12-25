package aiapi

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/apicap"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

type useBody struct {
	_          struct{} `serde:"UseBody"`
	Enabled    *bool    `json:"enabled"`
	Model      *string  `json:"model"`
	Effort     *string  `json:"effort"`
	MaxPerHour *uint32  `json:"max_per_hour"`
	Auto       *bool    `json:"auto"`
	RetryModel *string  `json:"retry_model"`
	Provider   *string  `json:"provider"`
}

type settingsBody struct {
	_       struct{}            `serde:"SettingsBody"`
	Enabled *bool               `json:"enabled"`
	Uses    *map[string]useBody `json:"uses"`
	Groups  *map[string]useBody `json:"groups"`
	Token   *string             `json:"token"`
}

func (settingsBody) String() string { return "settingsBody{redacted}" }

func (settingsBody) GoString() string { return "settingsBody{redacted}" }

func (settingsBody) LogValue() slog.Value { return slog.StringValue("settingsBody{redacted}") }

func sorted(m *map[string]useBody) []string {
	if m == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(*m))
}

func useDef(id string) (config.ClaudeAPIUseDef, bool) {
	i := slices.IndexFunc(config.ClaudeAPIUses, func(d config.ClaudeAPIUseDef) bool { return d.ID == id })
	if i < 0 {
		return config.ClaudeAPIUseDef{}, false
	}
	return config.ClaudeAPIUses[i], true
}

func groupDef(id string) (config.ClaudeAPIGroupDef, bool) {
	i := slices.IndexFunc(config.ClaudeAPIGroups, func(g config.ClaudeAPIGroupDef) bool { return g.ID == id })
	if i < 0 {
		return config.ClaudeAPIGroupDef{}, false
	}
	return config.ClaudeAPIGroups[i], true
}

func (b settingsBody) validate() error {
	one := func(id string, u useBody, hasAuto bool) error {
		if u.Auto != nil && !hasAuto {
			return bad(id + " has no auto switch")
		}
		if u.MaxPerHour != nil && *u.MaxPerHour > 1000 {
			return bad("max_per_hour must be 0..=1000")
		}
		return nil
	}
	for _, id := range sorted(b.Groups) {
		g, ok := groupDef(id)
		if !ok {
			return bad("unknown group: " + id)
		}
		if err := one(id, (*b.Groups)[id], g.AutoDefault != nil); err != nil {
			return err
		}
	}
	for _, id := range sorted(b.Uses) {
		d, ok := useDef(id)
		if !ok {
			return bad("unknown use: " + id)
		}
		g, _ := groupDef(d.Group)
		if err := one(id, (*b.Uses)[id], g.AutoDefault != nil && d.AutoDefault != nil); err != nil {
			return err
		}
	}
	return nil
}

func (b settingsBody) apply(cfg *config.Config) {
	if b.Enabled != nil {
		cfg.ClaudeAPI.Enabled = *b.Enabled
	}
	for _, id := range sorted(b.Uses) {
		if d, ok := useDef(id); ok {
			(*b.Uses)[id].applyTo(cfg, d.Group)
		}
	}
	for _, id := range sorted(b.Groups) {
		(*b.Groups)[id].applyTo(cfg, id)
	}
}

func providerName(raw string) string {
	if p, ok := config.APIProviderOf(raw); ok {
		return p
	}
	return "?"
}

func (u useBody) applyTo(cfg *config.Config, gid string) {
	st, ok := cfg.ClaudeGroupState(gid)
	if !ok {
		return
	}
	def, _ := groupDef(gid)
	current := strings.TrimSpace(cfg.ClaudeAPI.Groups[gid].Provider)
	provider := current
	if u.Provider != nil {
		provider = strings.TrimSpace(*u.Provider)
	}
	openai := providerName(provider) == config.APIProviderOpenAI
	if providerName(provider) != providerName(current) {
		st.Model, st.Effort, st.RetryModel = def.Model, def.Effort, def.RetryModel
		if openai {
			st.Model, st.Effort, st.RetryModel = config.OpenAIUseModels[0], config.OpenAIUseDefaultEffort, ""
		}
	}
	if u.Enabled != nil {
		st.Enabled = *u.Enabled
	}
	for _, f := range []struct {
		dst *string
		src *string
	}{{&st.Model, u.Model}, {&st.Effort, u.Effort}, {&st.RetryModel, u.RetryModel}} {
		if f.src != nil {
			*f.dst = strings.TrimSpace(*f.src)
		}
	}
	if u.MaxPerHour != nil {
		st.MaxPerHour = *u.MaxPerHour
	}
	if u.Auto != nil {
		auto := *u.Auto
		st.Auto = &auto
	}
	written := provider
	if providerName(provider) == config.APIProviderAnthropic {
		written = ""
	}
	groups := maps.Clone(cfg.ClaudeAPI.Groups)
	if groups == nil {
		groups = map[string]config.ClaudeAPIUseCfg{}
	}
	groups[gid] = config.ClaudeAPIUseCfg{Enabled: &st.Enabled, Model: st.Model, Effort: st.Effort, MaxPerHour: &st.MaxPerHour,
		Auto: st.Auto, RetryModel: &st.RetryModel, Provider: written}
	cfg.ClaudeAPI.Groups = groups
	if gid == "translate" {
		cfg.ChangelogTranslate.Enabled = st.Enabled
		if !openai {
			cfg.ChangelogTranslate.Model, cfg.ChangelogTranslate.Effort = st.Model, st.Effort
		}
	}
}

func (b settingsBody) validateApplied(next config.Config) error {
	for _, id := range sorted(b.Uses) {
		if (*b.Uses)[id].Provider != nil {
			return bad("provider is set per group, not per use")
		}
	}
	for _, gid := range slices.Sorted(maps.Keys(next.ClaudeAPI.Groups)) {
		if problem, is := config.ClaudeAPIGroupProblem(gid, next.ClaudeAPI.Groups[gid]); is {
			return bad(problem)
		}
	}
	return nil
}

func turnsOn(prev, next config.Config) bool {
	if next.ClaudeAPI.Enabled && !prev.ClaudeAPI.Enabled {
		return true
	}
	return slices.ContainsFunc(config.ClaudeAPIUses, func(d config.ClaudeAPIUseDef) bool {
		before, _ := prev.ClaudeUseState(d.ID)
		after, _ := next.ClaudeUseState(d.ID)
		return after.Enabled && !before.Enabled
	})
}

type stagedKey struct {
	files     ports.LocalFS
	tmp, dest string
}

func (rt *Runtime) stageKey(ctx context.Context, path, key string) (*stagedKey, error) {
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsFunc(key, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return nil, errors.New("key must be one line without spaces")
	}
	dest := config.ExpandHome(path, os.Getenv("HOME"))
	dir := filepath.Dir(dest)
	if err := rt.Files.MkdirAll(ctx, dir, 0o755); err != nil {
		return nil, errors.New(rustio.Format(err))
	}
	tmp := filepath.Join(dir, "."+db.NewULID()+".tmp")
	if err := rt.Files.WriteFileAtomic(ctx, tmp, []byte(key+"\n"), 0o600); err != nil {
		_ = rt.Files.Remove(ctx, tmp)
		return nil, errors.New(rustio.Format(err))
	}
	return &stagedKey{files: rt.Files, tmp: tmp, dest: dest}, nil
}

func (s *stagedKey) publish(ctx context.Context) error {
	if err := s.files.Rename(ctx, s.tmp, s.dest); err != nil {
		return err
	}
	s.tmp = ""
	return nil
}

func (s *stagedKey) discard(ctx context.Context) {
	if s.tmp != "" {
		_ = s.files.Remove(ctx, s.tmp)
	}
}

func (rt *Runtime) update(ctx context.Context, edit func(*config.Config)) error {
	err := rt.Config.Update(ctx, func(c *config.Config) error {
		edit(c)
		return nil
	})
	if err != nil {
		return projection.CfgErr(err)
	}
	return nil
}

func putClaudeSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	var in settingsBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	ctx := context.WithoutCancel(r.Context())
	prev, err := rt.fresh(ctx)
	if err != nil {
		return nil, err
	}
	var staged *stagedKey
	checked := prev.ClaudeAPI.KeyFile
	if in.Token != nil && strings.TrimSpace(*in.Token) != "" {
		if staged, err = rt.stageKey(ctx, checked, *in.Token); err != nil {
			return nil, bad(err.Error())
		}
		defer staged.discard(ctx)
		checked = staged.tmp
	}
	next := prev
	in.apply(&next)
	if err := in.validateApplied(next); err != nil {
		return nil, err
	}
	if turnsOn(prev, next) {
		if reason := rt.keyProblem(ctx, checked); reason != nil {
			return nil, &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"error": "needs_key", "reason": *reason}}
		}
	}
	if err := rt.update(ctx, in.apply); err != nil {
		return nil, err
	}
	if staged != nil {
		if err := staged.publish(ctx); err != nil {
			if undo := rt.update(ctx, func(c *config.Config) {
				c.ClaudeAPI, c.ChangelogTranslate = prev.ClaudeAPI, prev.ChangelogTranslate
			}); undo != nil {
				slog.Warn("claude api settings were not restored after the key publish failed", "error", undo)
			}
			return nil, upstream("key publish failed: " + rustio.Format(err))
		}
	}
	return rt.claudeSettings(ctx)
}

type capBody struct {
	_                               struct{}  `serde:"PutCapRequest"`
	CapUSD                          **float64 `json:"cap_usd" serde:"default"`
	TurnTimeoutSecs                 *uint64   `json:"turn_timeout_secs" serde:"default"`
	MaxAPICallsPerTurn              *uint32   `json:"max_api_calls_per_turn" serde:"default"`
	AutoLowerEffortTurnCostMicrousd **uint64  `json:"auto_lower_effort_turn_cost_microusd" serde:"default"`
}

func optional[T any](v **T) apicap.Optional[T] {
	if v == nil {
		return apicap.Optional[T]{}
	}
	return apicap.Optional[T]{Present: true, Value: *v}
}

func putClaudeCap(rt *Runtime, r *http.Request) (map[string]any, error) {
	var in capBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	cfg, err := rt.stored()
	if err != nil {
		return nil, err
	}
	want := apicap.PutRequest{CapUSD: optional(in.CapUSD), TurnTimeoutSecs: in.TurnTimeoutSecs, MaxAPICallsPerTurn: in.MaxAPICallsPerTurn,
		AutoLowerEffortTurnCostMicrousd: optional(in.AutoLowerEffortTurnCostMicrousd)}
	if reason := apicap.Validate(want, apicap.LimitsOf(cfg.ClaudeAPI.APIBot)); reason != "" {
		return nil, badReason(reason)
	}
	ctx, now := context.WithoutCancel(r.Context()), db.Now()
	if err := rt.update(ctx, func(c *config.Config) {
		b := &c.ClaudeAPI.APIBot
		limits := apicap.LimitsOf(*b)
		apicap.Apply(&limits, want, now)
		b.TotalCapUSD, b.TotalCapSince = limits.TotalCapUSD, limits.TotalCapSince
		b.TurnTimeoutSecs, b.MaxAPICallsPerTurn = limits.TurnTimeoutSecs, limits.MaxAPICallsPerTurn
		b.AutoLowerEffortTurnCostMicrousd = limits.AutoLowerEffortTurnCostMicrousd
	}); err != nil {
		return nil, err
	}
	return rt.claudeCap(ctx)
}

type openAIBody struct {
	_                   struct{}        `serde:"PutSettings"`
	Enabled             *bool           `json:"enabled" serde:"default"`
	KeyFile             *string         `json:"key_file" serde:"default"`
	TotalCapUSD         **float64       `json:"total_cap_usd" serde:"default"`
	TotalCapSince       **string        `json:"total_cap_since" serde:"default"`
	MaxTurnCostMicrousd **uint64        `json:"max_turn_cost_microusd" serde:"default"`
	VoiceInput          *voiceInputBody `json:"voice_input" serde:"default"`
}

type voiceInputBody struct {
	Provider *string `json:"provider" serde:"default"`
	Backup   *bool   `json:"backup" serde:"default"`
	Language *string `json:"language" serde:"default"`
}

func (b openAIBody) problem() string {
	if b.TotalCapUSD != nil && *b.TotalCapUSD != nil && (!usableUSD(**b.TotalCapUSD) || **b.TotalCapUSD*1_000_000 >= math.MaxInt64) {
		return "invalid_total_cap_usd"
	}
	if b.TotalCapSince != nil && *b.TotalCapSince != nil {
		if _, ok := rstime.ParseRFC3339(**b.TotalCapSince); !ok {
			return "invalid_total_cap_since"
		}
	}
	if b.KeyFile != nil {
		p := strings.TrimSpace(*b.KeyFile)
		if p == "" || len(p) > 512 || strings.ContainsFunc(p, unicode.IsControl) || !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
			return "invalid_key_file"
		}
	}
	if b.MaxTurnCostMicrousd != nil && *b.MaxTurnCostMicrousd != nil && **b.MaxTurnCostMicrousd == 0 {
		return "invalid_max_turn_cost_microusd"
	}
	if b.VoiceInput != nil && b.VoiceInput.Provider != nil {
		p := strings.ToLower(strings.TrimSpace(*b.VoiceInput.Provider))
		if p != "openai" && p != "gemini" {
			return "invalid_voice_provider"
		}
	}
	if b.VoiceInput != nil && b.VoiceInput.Language != nil && !slices.Contains(config.VoiceInputLanguages, *b.VoiceInput.Language) {
		return "invalid_voice_language"
	}
	return ""
}

func (b openAIBody) apply(o *config.OpenAICfg, now string) {
	if b.Enabled != nil {
		o.Enabled = *b.Enabled
	}
	if b.KeyFile != nil {
		o.KeyFile = strings.TrimSpace(*b.KeyFile)
	}
	if b.TotalCapUSD != nil {
		o.APIBot.TotalCapUSD = *b.TotalCapUSD
		if *b.TotalCapUSD == nil {
			o.APIBot.TotalCapSince = nil
		} else if b.TotalCapSince == nil {
			o.APIBot.TotalCapSince = &now
		}
	}
	if b.TotalCapSince != nil {
		o.APIBot.TotalCapSince = *b.TotalCapSince
	}
	if b.MaxTurnCostMicrousd != nil {
		o.APIBot.MaxTurnCostMicrousd = *b.MaxTurnCostMicrousd
	}
	if b.VoiceInput != nil {
		if b.VoiceInput.Provider != nil {
			o.VoiceInput.Provider = strings.ToLower(strings.TrimSpace(*b.VoiceInput.Provider))
		}
		if b.VoiceInput.Backup != nil {
			backup := *b.VoiceInput.Backup
			o.VoiceInput.Backup = &backup
		}
		if b.VoiceInput.Language != nil {
			o.VoiceInput.Language = *b.VoiceInput.Language
		}
	}
}

func putOpenAISettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	var in openAIBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if reason := in.problem(); reason != "" {
		return nil, badReason(reason)
	}
	ctx, now := context.WithoutCancel(r.Context()), db.Now()
	prevKey := ""
	if prev, err := rt.stored(); err == nil {
		prevKey = prev.OpenAIAPI.KeyFile
	}
	if err := rt.update(ctx, func(c *config.Config) { in.apply(&c.OpenAIAPI, now) }); err != nil {
		return nil, err
	}
	if in.KeyFile != nil && strings.TrimSpace(*in.KeyFile) != prevKey {
		creditwatch.Clear(creditwatch.ProviderOpenAI)
	}
	return rt.openAISettings(ctx)
}

type geminiBody struct {
	_       struct{} `serde:"PutSettings"`
	Enabled *bool    `json:"enabled" serde:"default"`
	KeyFile *string  `json:"key_file" serde:"default"`
}

func (b geminiBody) problem() string {
	if b.KeyFile != nil {
		p := strings.TrimSpace(*b.KeyFile)
		if p == "" || len(p) > 512 || strings.ContainsFunc(p, unicode.IsControl) || !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
			return "invalid_key_file"
		}
	}
	return ""
}

func (b geminiBody) apply(g *config.GeminiCfg) {
	if b.Enabled != nil {
		g.Enabled = *b.Enabled
	}
	if b.KeyFile != nil {
		g.KeyFile = strings.TrimSpace(*b.KeyFile)
	}
}

func putGeminiSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	var in geminiBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if reason := in.problem(); reason != "" {
		return nil, badReason(reason)
	}
	ctx := context.WithoutCancel(r.Context())
	prevKey := ""
	if prev, err := rt.stored(); err == nil {
		prevKey = prev.GeminiAPI.KeyFile
	}
	if err := rt.update(ctx, func(c *config.Config) { in.apply(&c.GeminiAPI) }); err != nil {
		return nil, err
	}
	if in.KeyFile != nil && strings.TrimSpace(*in.KeyFile) != prevKey {
		creditwatch.Clear(creditwatch.ProviderGemini)
	}
	return rt.geminiSettings(ctx)
}

type anchorBody struct {
	_   struct{} `serde:"PutBalanceAnchorRequest"`
	USD float64  `json:"usd"`
	At  *string  `json:"at"`
}

func usableUSD(v float64) bool { return v >= 0 && !math.IsInf(v, 0) && !math.IsNaN(v) }

func (rt *Runtime) putAnchor(r *http.Request, set func(c *config.Config, usd *float64, at *string)) (map[string]any, error) {
	var in anchorBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if !usableUSD(in.USD) {
		return nil, badReason("invalid_usd")
	}
	at := db.Now()
	if in.At != nil {
		if _, ok := rstime.ParseRFC3339(*in.At); !ok {
			return nil, badReason(badTimestamp(*in.At))
		}
		at = *in.At
	}
	if err := rt.update(context.WithoutCancel(r.Context()), func(c *config.Config) { set(c, &in.USD, &at) }); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "anchor": map[string]any{"usd": in.USD, "at": at}}, nil
}

func putClaudeAnchor(rt *Runtime, r *http.Request) (map[string]any, error) {
	out, err := rt.putAnchor(r, func(c *config.Config, usd *float64, at *string) {
		c.ClaudeAPI.BalanceAnchorUSD, c.ClaudeAPI.BalanceAnchorAt = usd, at
	})
	if err == nil {
		rt.Official.Invalidate()
	}
	return out, err
}

func putOpenAIAnchor(rt *Runtime, r *http.Request) (map[string]any, error) {
	out, err := rt.putAnchor(r, func(c *config.Config, usd *float64, at *string) {
		c.OpenAIAPI.BalanceAnchorUSD, c.OpenAIAPI.BalanceAnchorAt = usd, at
	})
	if err == nil {
		creditwatch.Clear(creditwatch.ProviderOpenAI)
	}
	return out, err
}

func putGeminiAnchor(rt *Runtime, r *http.Request) (map[string]any, error) {
	out, err := rt.putAnchor(r, func(c *config.Config, usd *float64, at *string) {
		c.GeminiAPI.BalanceAnchorUSD, c.GeminiAPI.BalanceAnchorAt = usd, at
	})
	if err == nil {
		creditwatch.Clear(creditwatch.ProviderGemini)
	}
	return out, err
}
