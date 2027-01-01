package config

import (
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

var (
	ownedServerKeys   = map[string]bool{"listen": true, "external_access": true, "herdr_session": true, "data_dir": true, "push_subject": true}
	ownedHostKeys     = map[string]bool{"daemon_url": true, "name": true, "ssh": true, "ssh_port": true, "ssh_opts": true, "herdr_session": true, "remote_path": true, "shared_session": true}
	ownedIdentityKeys = map[string]bool{"name": true, "kind": true, "host": true, "env": true, "args": true}
	ownedFlatKeys     = map[string]map[string]bool{
		"agents":     {"model_mode": true, "instructions_file": true, "user_time_zone": true, "fleet_operators": true, "projects": true},
		"updates":    {"auto": true},
		"meeting":    {"auto_join_new": true, "lead_minutes": true, "name": true, "name_sounds": true, "output_gain_db": true, "project": true, "roles": true},
		"codex":      {"instant_interrupt": true, "stop_hook": true},
		"claude":     {"exclude_dynamic_system_prompt": true},
		"turbo":      {"enabled": true, "skip_identities": true},
		"voice_call": {"greet": true, "language_rule": true},
		"judge": {"enabled": true, "projects": true, "key_file": true, "endpoint": true, "model": true,
			"timeout_ms": true, "max_per_hour": true, "translate_min_probability": true},
		"release_triage": {"publish": true, "gh_bin": true, "repo": true, "project_ids": true},
		"changelog_translate": {"enabled": true, "auto": true, "key_file": true, "endpoint": true, "model": true, "lang": true,
			"effort": true, "timeout_ms": true, "max_input_chars": true, "max_tokens": true, "max_in_flight": true,
			"max_queued": true, "max_per_hour": true, "max_attempts": true},
		"claude_api": {"enabled": true, "key_file": true, "endpoint": true, "timeout_ms": true, "admin_key_file": true,
			"balance_anchor_usd": true, "balance_anchor_at": true, "console_balance_enabled": true,
			"console_balance_interval_minutes": true, "console_state_file": true, "api_bot": true, "uses": true, "groups": true},
		"gemini_api": {"enabled": true, "key_file": true, "balance_anchor_usd": true, "balance_anchor_at": true},
		"openai_api": {"enabled": true, "key_file": true, "balance_anchor_usd": true, "balance_anchor_at": true,
			"console_balance_enabled": true, "console_balance_interval_minutes": true, "console_state_file": true,
			"console_org_id": true, "api_bot": true, "voice_input": true},
		"muse_api": {"enabled": true, "key_file": true, "auto_stop": true, "stop_at": true, "count_since": true, "hide_quota_chip": true},
	}
	ownedMeetingRoleKeys = map[string]bool{"id": true, "name": true, "style": true}
	ownedClaudeUseKeys   = map[string]bool{"enabled": true, "model": true, "effort": true, "max_per_hour": true, "auto": true,
		"retry_model": true, "provider": true}
	ownedSubtableKeys = map[[2]string]map[string]bool{
		{"claude_api", "api_bot"}:     tomlKeys(APIBotCfg{}),
		{"openai_api", "api_bot"}:     tomlKeys(OpenAIAPIBotCfg{}),
		{"openai_api", "voice_input"}: tomlKeys(VoiceInputCfg{}),
	}
)

func tomlKeys(v any) map[string]bool {
	t, out := reflect.TypeOf(v), map[string]bool{}
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("toml"), ",")
		out[name] = true
	}
	return out
}

func ownedAPIPath(parts []string) bool {
	if keys, ok := ownedSubtableKeys[[2]string{parts[0], parts[1]}]; ok {
		return len(parts) == 3 && keys[parts[2]]
	}
	if parts[0] != "claude_api" || parts[1] != "uses" && parts[1] != "groups" {
		return false
	}
	return len(parts) == 3 || len(parts) == 4 && ownedClaudeUseKeys[parts[3]]
}

func Owned(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case "server":
		return len(parts) == 1 || len(parts) == 2 && ownedServerKeys[parts[1]]
	case "hosts":
		return len(parts) == 1 || len(parts) == 2 && ownedHostKeys[parts[1]]
	case "identities":
		switch {
		case len(parts) == 1:
			return true
		case parts[1] == "env":
			return len(parts) <= 3
		}
		return len(parts) == 2 && ownedIdentityKeys[parts[1]]
	case "projects":
		return ownedProjectPath(parts[1:])
	case "build":
		return ownedBuildPath(parts[1:])
	case "executor_rules":
		return ownedRulePath(parts[1:])
	case "executor_rule_order":
		return len(parts) == 1
	}
	if keys, ok := ownedFlatKeys[parts[0]]; ok {
		if parts[0] == "agents" && len(parts) > 1 && parts[1] == "projects" {
			return true
		}
		if parts[0] == "meeting" && len(parts) > 1 && parts[1] == "roles" {
			return len(parts) == 2 || len(parts) == 3 && ownedMeetingRoleKeys[parts[2]]
		}
		if len(parts) > 2 {
			return ownedAPIPath(parts)
		}
		return len(parts) == 1 || len(parts) == 2 && keys[parts[1]]
	}
	return false
}

func ownedRulePath(parts []string) bool {
	switch len(parts) {
	case 0:
		return true
	case 1:
		return tomlKeys(ExecutorRuleCfg{})[parts[0]]
	case 2:
		return parts[0] == "fields" && tomlKeys(ExecutorRuleFields{})[parts[1]]
	case 3:
		return parts[0] == "fields" && parts[1] == "near_reset" && tomlKeys(ExecutorNearReset{})[parts[2]]
	}
	return false
}

type ownedDoc struct {
	Server     ServerCfg              `toml:"server"`
	Identities []IdentityCfg          `toml:"identities,omitempty"`
	Hosts      []HostCfg              `toml:"hosts,omitempty"`
	Projects   []ProjectCfg           `toml:"projects"`
	Build      BuildCfg               `toml:"build"`
	Triage     *triageDoc             `toml:"release_triage,omitempty"`
	Judge      *judgeDoc              `toml:"judge,omitempty"`
	Changelog  *ChangelogTranslateCfg `toml:"changelog_translate,omitempty"`
	ClaudeAPI  *claudeAPIDoc          `toml:"claude_api,omitempty"`
	OpenAIAPI  *openAIAPIDoc          `toml:"openai_api,omitempty"`
	GeminiAPI  *geminiAPIDoc          `toml:"gemini_api,omitempty"`
	MuseAPI    *museAPIDoc            `toml:"muse_api,omitempty"`
	Agents     *agentsDoc             `toml:"agents,omitempty"`
	Codex      *CodexCfg              `toml:"codex,omitempty"`
	Claude     *ClaudeCfg             `toml:"claude,omitempty"`
	Updates    *UpdatesCfg            `toml:"updates,omitempty"`
	Turbo      *TurboCfg              `toml:"turbo,omitempty"`
	Meeting    *MeetingCfg            `toml:"meeting,omitempty"`
	VoiceCall  *VoiceCallCfg          `toml:"voice_call,omitempty"`
	Rules      []ExecutorRuleCfg      `toml:"executor_rules,omitempty"`
	PickOrder  []string               `toml:"executor_rule_order,omitempty"`
}

type judgeDoc struct {
	Enabled                 bool     `toml:"enabled"`
	Projects                []string `toml:"projects,omitempty"`
	KeyFile                 string   `toml:"key_file"`
	Endpoint                string   `toml:"endpoint"`
	Model                   string   `toml:"model"`
	TimeoutMS               uint64   `toml:"timeout_ms"`
	MaxPerHour              uint32   `toml:"max_per_hour"`
	TranslateMinProbability float64  `toml:"translate_min_probability"`
}

type triageDoc struct {
	Publish    bool     `toml:"publish"`
	GhBin      *string  `toml:"gh_bin,omitempty"`
	Repo       *string  `toml:"repo,omitempty"`
	ProjectIDs []string `toml:"project_ids,omitempty"`
}

type agentsDoc struct {
	ModelMode        string         `toml:"model_mode"`
	InstructionsFile *string        `toml:"instructions_file,omitempty"`
	Projects         map[string]any `toml:"projects,omitempty"`
	UserTimeZone     *string        `toml:"user_time_zone,omitempty"`
	FleetOperators   []string       `toml:"fleet_operators,omitempty"`
}

type museAPIDoc struct {
	Enabled       bool   `toml:"enabled"`
	KeyFile       string `toml:"key_file"`
	AutoStop      bool   `toml:"auto_stop"`
	StopAt        string `toml:"stop_at"`
	CountSince    string `toml:"count_since,omitempty"`
	HideQuotaChip bool   `toml:"hide_quota_chip,omitempty"`
}

func museAPIDocOf(c, d MuseAPICfg) *museAPIDoc {
	a := unlessDefault(c, d)
	if a == nil {
		return nil
	}
	return &museAPIDoc{Enabled: a.Enabled, KeyFile: a.KeyFile, AutoStop: a.AutoStop, StopAt: a.StopAt, CountSince: a.CountSince, HideQuotaChip: a.HideQuotaChip}
}

func unlessDefault[T any](v, def T) *T {
	if sameValue(v, def) {
		return nil
	}
	return &v
}

func ownedView(c Config, seen []byte) ownedDoc {
	d := DefaultConfig()
	doc := ownedDoc{Server: c.Server, Identities: c.Identities, Hosts: c.Hosts, Projects: c.Projects, Build: c.Build, Rules: c.ExecutorRules, PickOrder: c.PickRuleOrder,
		Codex: unlessDefault(c.Codex, d.Codex), Claude: unlessDefault(c.Claude, d.Claude),
		Changelog: unlessDefault(c.ChangelogTranslate, d.ChangelogTranslate),
		ClaudeAPI: claudeAPIDocOf(c.ClaudeAPI, d.ClaudeAPI), OpenAIAPI: openAIAPIDocOf(c.OpenAIAPI, d.OpenAIAPI),
		GeminiAPI: geminiAPIDocOf(c.GeminiAPI, d.GeminiAPI),
		MuseAPI:   museAPIDocOf(c.MuseAPI, d.MuseAPI),
		Turbo:     unlessDefault(c.Turbo, d.Turbo), Meeting: unlessDefault(c.Meeting, d.Meeting), VoiceCall: unlessDefault(c.VoiceCall, d.VoiceCall)}
	if len(c.Updates.Auto) > 0 {
		doc.Updates = &c.Updates
	}
	if j := unlessDefault(c.Judge, d.Judge); j != nil {
		v := judgeDoc(*j)
		doc.Judge = &v
	}
	if r := unlessDefault(c.ReleaseTriage, d.ReleaseTriage); r != nil {
		v := triageDoc(*r)
		doc.Triage = &v
	}
	a := c.Agents
	if a.ModelMode != d.Agents.ModelMode || a.InstructionsFile != nil || len(a.Projects) > 0 || a.UserTimeZone != nil || len(a.FleetOperators) > 0 {
		doc.Agents = &agentsDoc{ModelMode: a.ModelMode, InstructionsFile: a.InstructionsFile, Projects: agentProjectsDoc(a.Projects, seen), UserTimeZone: a.UserTimeZone, FleetOperators: a.FleetOperators}
	}
	return doc
}

func ownedText(c Config, seen []byte) (string, error) {
	return tomltext.Encode(ownedView(c, seen))
}

func unowned(c Config) Config {
	c.Server = ServerCfg{}
	c.Identities = nil
	c.Hosts = nil
	c.Projects = nil
	c.Build = BuildCfg{}
	c.Agents = AgentsConfig{}
	c.Codex, c.Claude, c.Updates = CodexCfg{}, ClaudeCfg{}, UpdatesCfg{}
	c.Judge, c.ReleaseTriage = JudgeCfg{}, ReleaseTriageCfg{}
	c.ChangelogTranslate, c.ClaudeAPI, c.OpenAIAPI, c.GeminiAPI = ChangelogTranslateCfg{}, ClaudeAPICfg{}, OpenAICfg{}, GeminiCfg{}
	c.MuseAPI = MuseAPICfg{}
	c.ExecutorRules = nil
	c.PickRuleOrder = nil
	c.Turbo, c.Meeting, c.VoiceCall = TurboCfg{}, MeetingCfg{}, VoiceCallCfg{}
	return c
}

func withUnownedOf(from, c Config) Config {
	from.Server, from.Identities, from.Hosts, from.Projects = c.Server, c.Identities, c.Hosts, c.Projects
	from.Build = c.Build
	from.Agents, from.Codex, from.Claude, from.Updates = c.Agents, c.Codex, c.Claude, c.Updates
	from.Judge, from.ReleaseTriage = c.Judge, c.ReleaseTriage
	from.ChangelogTranslate, from.ClaudeAPI, from.OpenAIAPI, from.GeminiAPI = c.ChangelogTranslate, c.ClaudeAPI, c.OpenAIAPI, c.GeminiAPI
	from.MuseAPI = c.MuseAPI
	from.ExecutorRules = c.ExecutorRules
	from.PickRuleOrder = c.PickRuleOrder
	from.Turbo, from.Meeting, from.VoiceCall = c.Turbo, c.Meeting, c.VoiceCall
	return from
}
func render(base, undoFrom, seen []byte, next Config) ([]byte, error) {
	if base == nil {
		return rewrite(next, seen)
	}
	plain, err := ownedText(next, seen)
	if err != nil {
		return nil, err
	}
	keep, err := keeper(base)
	if err != nil {
		return nil, err
	}
	start := string(base)
	var undone *tomltext.Undone
	if undoFrom != nil {
		keepUndone, err := keeper(undoFrom)
		if err != nil {
			return nil, err
		}
		undone = &tomltext.Undone{Text: string(undoFrom), Owned: keepUndone}
		start, err = reinsertRows(base, undoFrom, next)
		if err != nil {
			start = ""
		}
	}
	merged, treeErr := tomltext.MergeTree(string(base), plain, keep, undone)
	tree := treeErr == nil && parsesTo(merged, next)
	if tree && !strings.Contains(string(base), "\r\n") {
		return []byte(merged), nil
	}
	if start != "" {
		if text, err := tomltext.Merge(start, plain, keep); err == nil && parsesTo(text, next) {
			return []byte(text), nil
		}
	}
	if treeErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnportedRewrite, treeErr)
	}
	if tree {
		return []byte(merged), nil
	}
	text, err := rewrite(next, base)
	if err != nil {
		return nil, err
	}
	slog.Warn("config.toml: could not apply the change in place; rewrote the whole file (comments and unknown keys are lost)")
	return text, nil
}

func rewrite(next Config, seen []byte) ([]byte, error) {
	text, err := fullText(next, seen)
	if err != nil {
		return nil, err
	}
	next.HostBaseline = HostBaselineCfg{Sync: maps.Clone(next.HostBaseline.Sync)}
	for host, mode := range next.HostBaseline.Sync {
		if mode == HostBaselineInvalid {
			next.HostBaseline.Sync[host] = HostBaselineOff
		}
	}
	if !parsesTo(text, next) {
		return nil, fmt.Errorf("%w: the rewritten config is not the edited config", ErrUnportedRewrite)
	}
	return []byte(text), nil
}

func parsesTo(text string, want Config) bool {
	got, err := Parse([]byte(text))
	return err == nil && Equal(got, want)
}

func keeper(text []byte) (func([]string) bool, error) {
	unknown, err := unknownKeys(text)
	if err != nil {
		return nil, err
	}
	return func(path []string) bool { return Owned(path) && !unknown[toml.Key(path).String()] }, nil
}

func reinsertRows(base, undoFrom []byte, next Config) (string, error) {
	bots := map[string]map[string]bool{}
	for _, p := range next.Projects {
		if p.ID == nil {
			continue
		}
		bots[*p.ID] = map[string]bool{}
		for _, b := range p.Bots {
			if b.ID != nil {
				bots[*p.ID][*b.ID] = true
			}
		}
	}
	return tomltext.Reinsert(string(base), string(undoFrom), "projects", "bots", func(parent, id string) bool {
		if parent == "" {
			return bots[id] != nil
		}
		return bots[parent][id]
	})
}
