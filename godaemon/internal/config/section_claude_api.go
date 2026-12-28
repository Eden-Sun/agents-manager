package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ClaudeAPICfg struct {
	Enabled                       bool                       `toml:"enabled"`
	KeyFile                       string                     `toml:"key_file"`
	Endpoint                      string                     `toml:"endpoint"`
	TimeoutMS                     uint64                     `toml:"timeout_ms"`
	AdminKeyFile                  *string                    `toml:"admin_key_file"`
	BalanceAnchorUSD              *float64                   `toml:"balance_anchor_usd"`
	BalanceAnchorAt               *string                    `toml:"balance_anchor_at"`
	ConsoleBalanceEnabled         bool                       `toml:"console_balance_enabled"`
	ConsoleBalanceIntervalMinutes uint64                     `toml:"console_balance_interval_minutes"`
	ConsoleStateFile              string                     `toml:"console_state_file"`
	APIBot                        APIBotCfg                  `toml:"api_bot"`
	Uses                          map[string]ClaudeAPIUseCfg `toml:"uses"`
	Groups                        map[string]ClaudeAPIUseCfg `toml:"groups"`
}

type ClaudeAPIUseCfg struct {
	Enabled    *bool   `toml:"enabled"`
	Model      string  `toml:"model"`
	Effort     string  `toml:"effort"`
	MaxPerHour *uint32 `toml:"max_per_hour"`
	Auto       *bool   `toml:"auto"`
	RetryModel *string `toml:"retry_model"`
	Provider   string  `toml:"provider"`
}

func defaultClaudeAPICfg() ClaudeAPICfg {
	return ClaudeAPICfg{
		KeyFile:                       ports.DefaultClaudeAPIKeyFile,
		Endpoint:                      ports.DefaultClaudeAPIEndpoint,
		TimeoutMS:                     ports.DefaultClaudeAPITimeoutMS,
		ConsoleBalanceEnabled:         true,
		ConsoleBalanceIntervalMinutes: 30,
		ConsoleStateFile:              "~/.config/agents-manager/claude-console-state.json",
		APIBot:                        DefaultAPIBotCfg(),
	}
}

func (c ClaudeAPICfg) ToPort() ports.ClaudeAPIConfig {
	return ports.ClaudeAPIConfig{
		Enabled:   c.Enabled,
		KeyFile:   c.KeyFile,
		Endpoint:  c.Endpoint,
		TimeoutMS: c.TimeoutMS,
	}
}

type ClaudeAPIUseDef struct {
	ID            string
	Group         string
	Label         string
	Model         string
	Effort        string
	MaxPerHour    uint32
	LegacySection string
	DefaultOn     bool
	AutoDefault   *bool
}

type ClaudeAPIGroupDef struct {
	ID          string
	Label       string
	Members     []string
	Model       string
	Effort      string
	MaxPerHour  uint32
	DefaultOn   bool
	AutoDefault *bool
	RetryModel  string
}

var autoOn = func() *bool { v := true; return &v }()

var ClaudeAPIUses = []ClaudeAPIUseDef{
	{ID: "schedule_outcome", Group: "schedule_outcome", Label: "排程結果分類", Model: "claude-haiku-5-5", Effort: "low", MaxPerHour: 120, DefaultOn: true},
	{ID: "changelog_review", Group: "changelog_analysis", Label: "影響分析 changelog", Model: "claude-opus-5-6", Effort: "low", MaxPerHour: 30},
	{ID: "release_triage", Group: "changelog_analysis", Label: "上游新版分診", Model: "claude-opus-5-6", Effort: "low", MaxPerHour: 30},
	{ID: "message_translate", Group: "translate", Label: "對話訊息翻譯", Model: "claude-haiku-5-5", Effort: "low", MaxPerHour: 0, DefaultOn: true, AutoDefault: autoOn},
	{ID: "changelog_translate", Group: "translate", Label: "更新框翻譯", Model: "claude-haiku-5-5", Effort: "low", MaxPerHour: 0, LegacySection: "changelog_translate"},
	{ID: "executor_rules", Group: "executor_rules", Label: "挑人規則轉換", Model: "claude-sonnet-5-6", Effort: "low", MaxPerHour: 20},
}

var ClaudeAPIGroups = []ClaudeAPIGroupDef{
	{ID: "schedule_outcome", Label: "排程結果分類", Members: []string{"schedule_outcome"}, Model: "claude-haiku-5-5", Effort: "low", MaxPerHour: 120, DefaultOn: true},
	{ID: "changelog_analysis", Label: "changelog 影響分析", Members: []string{"changelog_review", "release_triage"}, Model: "claude-opus-5-6", Effort: "low", MaxPerHour: 30},
	{ID: "translate", Label: "翻譯", Members: []string{"message_translate", "changelog_translate"}, Model: "claude-haiku-5-5", Effort: "low", MaxPerHour: 0, DefaultOn: true, AutoDefault: autoOn, RetryModel: "claude-sonnet-5-5"},
	{ID: "executor_rules", Label: "挑人規則轉換", Members: []string{"executor_rules"}, Model: "claude-sonnet-5-6", Effort: "low", MaxPerHour: 20},
}

var (
	ClaudeAPIModels  = []string{"claude-haiku-5-5", "claude-sonnet-5-5", "claude-sonnet-5-6", "claude-opus-5-5", "claude-opus-5-6"}
	ClaudeAPIEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	OpenAIUseModels  = []string{"gpt-6-luna"}
	OpenAIUseEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}
	GeminiUseModels  = []string{"gemini-3.8-flash", "gemini-4-hydrogen"}
	GeminiUseEfforts = []string{"low", "medium", "high"}
)

const (
	APIProviderAnthropic   = "anthropic"
	APIProviderOpenAI      = "openai"
	APIProviderGemini      = "gemini"
	OpenAIUseDefaultEffort = "low"
	GeminiUseDefaultEffort = "low"
)

func ClaudeAPIGroupAllowsOpenAI(gid string) bool { return gid == "translate" }

func ClaudeAPIUseAllowsOpenAI(id string) bool { return id == "message_translate" }

func ClaudeAPIGroupAllowsGemini(gid string) bool { return gid == "translate" }

func ClaudeAPIUseAllowsGemini(id string) bool { return id == "message_translate" }

func APIProviderOf(raw string) (string, bool) {
	switch strings.TrimSpace(raw) {
	case "", APIProviderAnthropic:
		return APIProviderAnthropic, true
	case APIProviderOpenAI:
		return APIProviderOpenAI, true
	case APIProviderGemini:
		return APIProviderGemini, true
	}
	return "", false
}

func APIProviderOfModel(model string) string {
	m := strings.TrimSpace(model)
	if slices.Contains(OpenAIUseModels, m) || slices.Contains(OpenAIAPIBotModels, m) {
		return APIProviderOpenAI
	}
	if slices.Contains(GeminiUseModels, m) {
		return APIProviderGemini
	}
	return APIProviderAnthropic
}

func ClaudeModelIDOK(model string) bool {
	if len(model) > 64 || !strings.HasPrefix(model, "claude-") {
		return false
	}
	for _, c := range model {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func ClaudeAPIGroupProblem(gid string, g ClaudeAPIUseCfg) (string, bool) {
	provider, ok := APIProviderOf(g.Provider)
	if !ok {
		return fmt.Sprintf("%s: unknown provider `%s`", gid, strings.TrimSpace(g.Provider)), true
	}
	model, effort := strings.TrimSpace(g.Model), strings.TrimSpace(g.Effort)
	retry := ""
	if g.RetryModel != nil {
		retry = strings.TrimSpace(*g.RetryModel)
	}
	if retry != "" {
		if slices.Contains(OpenAIUseModels, retry) {
			if !ClaudeAPIGroupAllowsOpenAI(gid) {
				return fmt.Sprintf("%s: retry_model `%s` is an OpenAI model; only the translate group may retry on OpenAI", gid, retry), true
			}
		} else if slices.Contains(GeminiUseModels, retry) {
			if !ClaudeAPIGroupAllowsGemini(gid) {
				return fmt.Sprintf("%s: retry_model `%s` is a Gemini model; only the translate group may retry on Gemini", gid, retry), true
			}
		} else if !ClaudeModelIDOK(retry) {
			return fmt.Sprintf("%s: bad retry_model `%s`", gid, retry), true
		}
	}
	if provider == APIProviderOpenAI {
		if !ClaudeAPIGroupAllowsOpenAI(gid) {
			return fmt.Sprintf("%s: provider openai is only available for the translate group", gid), true
		}
		if model != "" && !slices.Contains(OpenAIUseModels, model) {
			return fmt.Sprintf("%s: `%s` is not an approved OpenAI model", gid, model), true
		}
		if effort != "" && !slices.Contains(OpenAIUseEfforts, effort) {
			return fmt.Sprintf("%s: `%s` is not an OpenAI effort", gid, effort), true
		}
		return "", false
	}
	if provider == APIProviderGemini {
		if !ClaudeAPIGroupAllowsGemini(gid) {
			return fmt.Sprintf("%s: provider gemini is only available for the translate group", gid), true
		}
		if model != "" && !slices.Contains(GeminiUseModels, model) {
			return fmt.Sprintf("%s: `%s` is not an approved Gemini model", gid, model), true
		}
		if effort != "" && !slices.Contains(GeminiUseEfforts, effort) {
			return fmt.Sprintf("%s: `%s` is not a Gemini effort", gid, effort), true
		}
		return "", false
	}
	if model != "" && !ClaudeModelIDOK(model) {
		return fmt.Sprintf("%s: bad model id `%s`", gid, model), true
	}
	if effort != "" && !slices.Contains(ClaudeAPIEfforts, effort) {
		return fmt.Sprintf("%s: bad effort `%s`", gid, effort), true
	}
	return "", false
}

type ClaudeAPIUseState struct {
	Enabled    bool
	Model      string
	Effort     string
	MaxPerHour uint32
	Auto       *bool
	RetryModel string
	Provider   string
}

func pickTrim(v, d string) string {
	if t := strings.TrimSpace(v); t != "" {
		return t
	}
	return d
}

func autoOf(def *bool, written *bool) *bool {
	if def == nil {
		return nil
	}
	v := *def
	if written != nil {
		v = *written
	}
	return &v
}

func findUse(id string) (ClaudeAPIUseDef, bool) {
	for _, d := range ClaudeAPIUses {
		if d.ID == id {
			return d, true
		}
	}
	return ClaudeAPIUseDef{}, false
}

func findGroup(id string) (ClaudeAPIGroupDef, bool) {
	for _, g := range ClaudeAPIGroups {
		if g.ID == id {
			return g, true
		}
	}
	return ClaudeAPIGroupDef{}, false
}

func (c ClaudeAPICfg) UseState(id string) (ClaudeAPIUseState, bool) {
	def, ok := findUse(id)
	if !ok {
		return ClaudeAPIUseState{}, false
	}
	written, has := c.Uses[id]
	enabled := def.DefaultOn
	if has && written.Enabled != nil {
		enabled = *written.Enabled
	}
	max := def.MaxPerHour
	if written.MaxPerHour != nil {
		max = *written.MaxPerHour
	}
	retry := ""
	if g, ok := findGroup(def.Group); ok {
		retry = g.RetryModel
	}
	return ClaudeAPIUseState{Enabled: enabled, Model: pickTrim(written.Model, def.Model), Effort: pickTrim(written.Effort, def.Effort),
		MaxPerHour: max, Auto: autoOf(def.AutoDefault, written.Auto), RetryModel: retry, Provider: APIProviderAnthropic}, true
}

func groupOverlay(gd ClaudeAPIGroupDef, g ClaudeAPIUseCfg) ClaudeAPIUseState {
	enabled := gd.DefaultOn
	if g.Enabled != nil {
		enabled = *g.Enabled
	}
	max := gd.MaxPerHour
	if g.MaxPerHour != nil {
		max = *g.MaxPerHour
	}
	if p, ok := APIProviderOf(g.Provider); ClaudeAPIGroupAllowsOpenAI(gd.ID) && ok && p == APIProviderOpenAI {
		retry := ""
		if g.RetryModel != nil {
			retry = strings.TrimSpace(*g.RetryModel)
		}
		return ClaudeAPIUseState{Enabled: enabled, Model: pickTrim(g.Model, OpenAIUseModels[0]), Effort: pickTrim(g.Effort, OpenAIUseDefaultEffort),
			MaxPerHour: max, Auto: autoOf(gd.AutoDefault, g.Auto), RetryModel: retry, Provider: APIProviderOpenAI}
	}
	if p, ok := APIProviderOf(g.Provider); ClaudeAPIGroupAllowsGemini(gd.ID) && ok && p == APIProviderGemini {
		retry := ""
		if g.RetryModel != nil {
			retry = strings.TrimSpace(*g.RetryModel)
		}
		return ClaudeAPIUseState{Enabled: enabled, Model: pickTrim(g.Model, GeminiUseModels[0]), Effort: pickTrim(g.Effort, GeminiUseDefaultEffort),
			MaxPerHour: max, Auto: autoOf(gd.AutoDefault, g.Auto), RetryModel: retry, Provider: APIProviderGemini}
	}
	retry := gd.RetryModel
	if g.RetryModel != nil {
		retry = *g.RetryModel
	}
	return ClaudeAPIUseState{Enabled: enabled, Model: pickTrim(g.Model, gd.Model), Effort: pickTrim(g.Effort, gd.Effort),
		MaxPerHour: max, Auto: autoOf(gd.AutoDefault, g.Auto), RetryModel: retry, Provider: APIProviderAnthropic}
}

func (c Config) ClaudeUseState(id string) (ClaudeAPIUseState, bool) {
	if def, ok := findUse(id); ok {
		g, hasG := c.ClaudeAPI.Groups[def.Group]
		gd, hasGD := findGroup(def.Group)
		if hasG && hasGD {
			state := groupOverlay(gd, g)
			if (state.Provider == APIProviderOpenAI && !ClaudeAPIUseAllowsOpenAI(id)) || (state.Provider == APIProviderGemini && !ClaudeAPIUseAllowsGemini(id)) {
				pick := func(written *string, d string, ok func(string) bool) string {
					if written != nil {
						if t := strings.TrimSpace(*written); ok(t) {
							return t
						}
					}
					return d
				}
				var model, effort *string
				if id == "changelog_translate" {
					model, effort = &c.ChangelogTranslate.Model, &c.ChangelogTranslate.Effort
				}
				state.Model = pick(model, gd.Model, ClaudeModelIDOK)
				state.Effort = pick(effort, gd.Effort, func(e string) bool { return slices.Contains(ClaudeAPIEfforts, e) })
				state.RetryModel = ""
				state.Provider = APIProviderAnthropic
			}
			return state, true
		}
	}
	if id == "changelog_translate" {
		t := c.ChangelogTranslate
		return ClaudeAPIUseState{Enabled: t.Enabled, Model: t.Model, Effort: t.Effort, MaxPerHour: t.MaxPerHour, Provider: APIProviderAnthropic}, true
	}
	return c.ClaudeAPI.UseState(id)
}

func (c Config) ClaudeGroupState(gid string) (ClaudeAPIUseState, bool) {
	gd, ok := findGroup(gid)
	if !ok {
		return ClaudeAPIUseState{}, false
	}
	if g, ok := c.ClaudeAPI.Groups[gid]; ok {
		return groupOverlay(gd, g), true
	}
	written := func(id string) ClaudeAPIUseCfg {
		if id == "changelog_translate" && !c.ChangelogTranslate.IsDefault() {
			t := c.ChangelogTranslate
			en, max := t.Enabled, t.MaxPerHour
			return ClaudeAPIUseCfg{Enabled: &en, Model: t.Model, Effort: t.Effort, MaxPerHour: &max}
		}
		return c.ClaudeAPI.Uses[id]
	}
	st := groupOverlay(gd, ClaudeAPIUseCfg{})
	st.Enabled = false
	for _, m := range gd.Members {
		if s, ok := c.ClaudeUseState(m); ok && s.Enabled {
			st.Enabled = true
			break
		}
	}
	for _, m := range gd.Members {
		if w := strings.TrimSpace(written(m).Model); w != "" {
			st.Model = w
			break
		}
	}
	for _, m := range gd.Members {
		if w := strings.TrimSpace(written(m).Effort); w != "" {
			st.Effort = w
			break
		}
	}
	for _, m := range gd.Members {
		if v := written(m).MaxPerHour; v != nil {
			st.MaxPerHour = *v
			break
		}
	}
	for _, m := range gd.Members {
		if u, ok := c.ClaudeAPI.Uses[m]; ok && u.Auto != nil {
			if gd.AutoDefault != nil {
				a := *u.Auto
				st.Auto = &a
			} else {
				st.Auto = nil
			}
			break
		}
	}
	return st, true
}

func (c Config) ChangelogTranslateKeyFile() string {
	if c.ChangelogTranslate.KeyFile != defaultChangelogKeyFile {
		return c.ChangelogTranslate.KeyFile
	}
	return c.ClaudeAPI.KeyFile
}
