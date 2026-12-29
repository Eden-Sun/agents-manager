package config

import (
	"github.com/BurntSushi/toml"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

type fullDoc struct {
	Server             ServerCfg              `toml:"server"`
	Supervisor         SupervisorCfg          `toml:"supervisor"`
	Identities         []IdentityCfg          `toml:"identities,omitempty"`
	Hosts              []HostCfg              `toml:"hosts,omitempty"`
	Projects           []ProjectCfg           `toml:"projects"`
	Panes              PanesCfg               `toml:"panes"`
	Build              BuildCfg               `toml:"build"`
	ReleaseTriage      *triageDoc             `toml:"release_triage"`
	Judge              *judgeDoc              `toml:"judge"`
	ChangelogTranslate *ChangelogTranslateCfg `toml:"changelog_translate"`
	ClaudeAPI          *claudeAPIDoc          `toml:"claude_api"`
	OpenAIAPI          *openAIAPIDoc          `toml:"openai_api"`
	GeminiAPI          *geminiAPIDoc          `toml:"gemini_api"`
	MuseAPI            *museAPIDoc            `toml:"muse_api"`
	Agents             *fullAgentsDoc         `toml:"agents"`
	Codex              *CodexCfg              `toml:"codex"`
	Claude             *ClaudeCfg             `toml:"claude"`
	Turbo              *TurboCfg              `toml:"turbo"`
	CodexHistory       *CodexHistoryCfg       `toml:"codex_history"`
	Agy                *AgyCfg                `toml:"agy"`
	Meeting            *MeetingCfg            `toml:"meeting"`
	VoiceCall          *VoiceCallCfg          `toml:"voice_call"`
	ExecutorRules      []ExecutorRuleCfg      `toml:"executor_rules,omitempty"`
	PickOrder          []string               `toml:"executor_rule_order,omitempty"`
	Ledger             *LedgerCfg             `toml:"ledger"`
	Share              *ShareCfg              `toml:"share"`
	HostBaseline       *hostBaselineDoc       `toml:"host_baseline"`
	Updates            *UpdatesCfg            `toml:"updates"`
	Preview            *PreviewCfg            `toml:"preview"`
	Golden             *goldenDoc             `toml:"golden"`
	Quota              *quotaDoc              `toml:"quota"`
}

type claudeAPIDoc struct {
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
	APIBot                        *APIBotCfg                 `toml:"api_bot"`
	Uses                          map[string]claudeAPIUseDoc `toml:"uses,omitempty"`
	Groups                        map[string]claudeAPIUseDoc `toml:"groups,omitempty"`
}

type claudeAPIUseDoc struct {
	Enabled    *bool   `toml:"enabled"`
	Model      string  `toml:"model,omitempty"`
	Effort     string  `toml:"effort,omitempty"`
	MaxPerHour *uint32 `toml:"max_per_hour"`
	Auto       *bool   `toml:"auto"`
	RetryModel *string `toml:"retry_model"`
	Provider   string  `toml:"provider,omitempty"`
}

type geminiAPIDoc struct {
	Enabled          bool     `toml:"enabled"`
	KeyFile          string   `toml:"key_file"`
	BalanceAnchorUSD *float64 `toml:"balance_anchor_usd,omitempty"`
	BalanceAnchorAt  *string  `toml:"balance_anchor_at,omitempty"`
}

type openAIAPIDoc struct {
	Enabled                       bool             `toml:"enabled"`
	KeyFile                       string           `toml:"key_file"`
	BalanceAnchorUSD              *float64         `toml:"balance_anchor_usd"`
	BalanceAnchorAt               *string          `toml:"balance_anchor_at"`
	ConsoleBalanceEnabled         bool             `toml:"console_balance_enabled"`
	ConsoleBalanceIntervalMinutes uint64           `toml:"console_balance_interval_minutes"`
	ConsoleStateFile              string           `toml:"console_state_file"`
	ConsoleOrgID                  *string          `toml:"console_org_id"`
	APIBot                        *OpenAIAPIBotCfg `toml:"api_bot"`
	VoiceInput                    *VoiceInputCfg   `toml:"voice_input"`
}

type fullAgentsDoc struct {
	ModelMode        string         `toml:"model_mode"`
	InstructionsFile *string        `toml:"instructions_file"`
	Projects         map[string]any `toml:"projects,omitempty"`
	UserTimeZone     *string        `toml:"user_time_zone"`
	FleetOperators   []string       `toml:"fleet_operators,omitempty"`
}

type hostBaselineDoc struct {
	Sync map[string]string `toml:"sync"`
}

type goldenDoc struct {
	RecordDir     *string `toml:"record_dir"`
	RedactContent bool    `toml:"redact_content,omitdefault=true"`
	Trace         bool    `toml:"trace,omitempty"`
}

type quotaDoc struct {
	Claude QuotaClaudeCfg `toml:"claude"`
}

func fullText(c Config, seen []byte) (string, error) {
	d, o := DefaultConfig(), ownedView(c, seen)
	doc := fullDoc{
		Server: c.Server, Supervisor: c.Supervisor, Identities: c.Identities, Hosts: c.Hosts, Projects: c.Projects,
		Panes: c.Panes, Build: c.Build, ExecutorRules: c.ExecutorRules, PickOrder: c.PickRuleOrder, ReleaseTriage: o.Triage, Judge: o.Judge,
		ChangelogTranslate: o.Changelog, ClaudeAPI: o.ClaudeAPI, OpenAIAPI: o.OpenAIAPI, GeminiAPI: o.GeminiAPI, MuseAPI: o.MuseAPI,
		Codex: o.Codex, Claude: o.Claude, Turbo: o.Turbo,
		CodexHistory: unlessDefault(c.CodexHistory, d.CodexHistory), Agy: unlessDefault(c.Agy, d.Agy), Meeting: unlessDefault(c.Meeting, d.Meeting), VoiceCall: unlessDefault(c.VoiceCall, d.VoiceCall),
		Ledger: unlessDefault(c.Ledger, d.Ledger), Share: unlessDefault(c.Share, d.Share),
		Updates: o.Updates, Preview: unlessDefault(c.Preview, d.Preview),
	}
	if a := o.Agents; a != nil {
		doc.Agents = &fullAgentsDoc{a.ModelMode, a.InstructionsFile, agentProjectsDoc(c.Agents.Projects, seen), a.UserTimeZone, a.FleetOperators}
	}
	if len(c.HostBaseline.Sync) > 0 {
		sync := map[string]string{}
		for host, mode := range c.HostBaseline.Sync {
			sync[host] = mode.String()
		}
		doc.HostBaseline = &hostBaselineDoc{sync}
	}
	if g := unlessDefault(c.Golden, d.Golden); g != nil {
		v := goldenDoc(*g)
		doc.Golden = &v
	}
	if q := unlessDefault(c.Quota, d.Quota); q != nil {
		doc.Quota = &quotaDoc{q.Claude}
	}
	return tomltext.Encode(doc)
}

func claudeAPIDocOf(c, d ClaudeAPICfg) *claudeAPIDoc {
	a := unlessDefault(c, d)
	if a == nil {
		return nil
	}
	return &claudeAPIDoc{a.Enabled, a.KeyFile, a.Endpoint, a.TimeoutMS, a.AdminKeyFile, a.BalanceAnchorUSD, a.BalanceAnchorAt,
		a.ConsoleBalanceEnabled, a.ConsoleBalanceIntervalMinutes, a.ConsoleStateFile,
		unlessDefault(a.APIBot, d.APIBot), claudeAPIUseDocs(a.Uses), claudeAPIUseDocs(a.Groups)}
}

func openAIAPIDocOf(c, d OpenAICfg) *openAIAPIDoc {
	a := unlessDefault(c, d)
	if a == nil {
		return nil
	}
	return &openAIAPIDoc{a.Enabled, a.KeyFile, a.BalanceAnchorUSD, a.BalanceAnchorAt, a.ConsoleBalanceEnabled,
		a.ConsoleBalanceIntervalMinutes, a.ConsoleStateFile, a.ConsoleOrgID,
		unlessDefault(a.APIBot, d.APIBot), unlessDefault(a.VoiceInput, d.VoiceInput)}
}

func geminiAPIDocOf(c, d GeminiCfg) *geminiAPIDoc {
	a := unlessDefault(c, d)
	if a == nil {
		return nil
	}
	return &geminiAPIDoc{a.Enabled, a.KeyFile, a.BalanceAnchorUSD, a.BalanceAnchorAt}
}

func claudeAPIUseDocs(m map[string]ClaudeAPIUseCfg) map[string]claudeAPIUseDoc {
	out := make(map[string]claudeAPIUseDoc, len(m))
	for k, v := range m {
		out[k] = claudeAPIUseDoc(v)
	}
	return out
}

func agentProjectsDoc(m map[string]AgentMdFiles, seen []byte) map[string]any {
	var given struct {
		Agents struct {
			Projects map[string]any `toml:"projects"`
		} `toml:"agents"`
	}
	_, _ = toml.Decode(string(seen), &given)
	out := make(map[string]any, len(m))
	for k, files := range m {
		if len(files) == 0 {
			out[k] = []string{}
		} else if _, isOne := given.Agents.Projects[k].(string); isOne && len(files) == 1 {
			out[k] = files[0]
		} else {
			out[k] = []string(files)
		}
	}
	return out
}
