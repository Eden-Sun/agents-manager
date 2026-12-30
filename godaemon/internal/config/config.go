package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

const (
	fileName            = "config.toml"
	defaultListen       = "127.0.0.1:7788"
	defaultHerdrSession = "agents-manager"
	defaultSSHPort      = 22
	localHost           = "local"
)

type Config struct {
	Server        ServerCfg         `toml:"server"`
	Identities    []IdentityCfg     `toml:"identities,omitempty"`
	Hosts         []HostCfg         `toml:"hosts,omitempty"`
	ReleaseTriage ReleaseTriageCfg  `toml:"release_triage"`
	Judge         JudgeCfg          `toml:"judge"`
	ClaudeAPI     ClaudeAPICfg      `toml:"claude_api"`
	MuseAPI       MuseAPICfg        `toml:"muse_api"`
	OpenAIAPI     OpenAICfg         `toml:"openai_api"`
	GeminiAPI     GeminiCfg         `toml:"gemini_api"`
	ExecutorRules []ExecutorRuleCfg `toml:"executor_rules,omitempty"`
	PickRuleOrder []string          `toml:"executor_rule_order,omitempty"`
	Agents        AgentsConfig      `toml:"agents"`
	Codex         CodexCfg          `toml:"codex"`
	Claude        ClaudeCfg         `toml:"claude"`
	Turbo         TurboCfg          `toml:"turbo"`
	Updates       UpdatesCfg        `toml:"updates"`
	Quota         QuotaCfg          `toml:"quota"`
	Build         BuildCfg          `toml:"build"`
	Projects      []ProjectCfg      `toml:"projects,omitempty"`

	Supervisor         SupervisorCfg         `toml:"supervisor"`
	Panes              PanesCfg              `toml:"panes"`
	ChangelogTranslate ChangelogTranslateCfg `toml:"changelog_translate"`
	Ledger             LedgerCfg             `toml:"ledger"`
	Share              ShareCfg              `toml:"share"`
	Preview            PreviewCfg            `toml:"preview"`
	CodexHistory       CodexHistoryCfg       `toml:"codex_history"`
	Agy                AgyCfg                `toml:"agy"`
	Meeting            MeetingCfg            `toml:"meeting"`
	VoiceCall          VoiceCallCfg          `toml:"voice_call"`
	HostBaseline       HostBaselineCfg       `toml:"host_baseline"`
	Golden             GoldenCfg             `toml:"golden"`
}

type IdentityCfg struct {
	Name string            `toml:"name"`
	Kind string            `toml:"kind"`
	Host string            `toml:"host,omitempty"`
	Env  map[string]string `toml:"env"`
	Args []string          `toml:"args"`
}

func (id IdentityCfg) HostOrLocal() string {
	if h := strings.TrimSpace(id.Host); h != "" {
		return h
	}
	return localHost
}

func (id IdentityCfg) IsHostless() bool {
	return strings.TrimSpace(id.Host) == ""
}

type HostCfg struct {
	DaemonURL     *string  `toml:"daemon_url"`
	Name          string   `toml:"name"`
	SSH           string   `toml:"ssh"`
	SSHPort       uint16   `toml:"ssh_port,omitdefault=22"`
	SSHOpts       []string `toml:"ssh_opts,omitempty"`
	HerdrSession  string   `toml:"herdr_session"`
	RemotePath    string   `toml:"remote_path"`
	SharedSession bool     `toml:"shared_session,omitempty"`
}

type ServerCfg struct {
	Listen                string  `toml:"listen"`
	ExternalAccess        *bool   `toml:"external_access"`
	HerdrSession          string  `toml:"herdr_session"`
	DataDir               *string `toml:"data_dir"`
	PushSubject           *string `toml:"push_subject"`
	OutboxExpiredKeepDays *int    `toml:"outbox_expired_keep_days,omitempty"`
}

const DefaultOutboxExpiredKeepDays = 7

func (s ServerCfg) OutboxExpiredKeepDaysOrDefault() int {
	if s.OutboxExpiredKeepDays == nil || *s.OutboxExpiredKeepDays < 1 {
		return DefaultOutboxExpiredKeepDays
	}
	return *s.OutboxExpiredKeepDays
}

type ReleaseTriageCfg struct {
	Publish    bool     `toml:"publish"`
	GhBin      *string  `toml:"gh_bin"`
	Repo       *string  `toml:"repo"`
	ProjectIDs []string `toml:"project_ids"`
}

type CodexCfg struct {
	InstantInterrupt bool `toml:"instant_interrupt"`
	StopHook         bool `toml:"stop_hook"`
}

type ClaudeCfg struct {
	ExcludeDynamicSystemPrompt bool `toml:"exclude_dynamic_system_prompt"`
	AutoApproveDangerousRm     bool `toml:"auto_approve_dangerous_rm"`
}

type TurboCfg struct {
	Enabled        bool     `toml:"enabled"`
	SkipIdentities []string `toml:"skip_identities"`
}

type UpdatesCfg struct {
	Auto []string `toml:"auto"`
}

type JudgeCfg struct {
	Enabled                 bool     `toml:"enabled"`
	Projects                []string `toml:"projects"`
	KeyFile                 string   `toml:"key_file"`
	Endpoint                string   `toml:"endpoint"`
	Model                   string   `toml:"model"`
	TimeoutMS               uint64   `toml:"timeout_ms"`
	MaxPerHour              uint32   `toml:"max_per_hour"`
	TranslateMinProbability float64  `toml:"translate_min_probability"`
}

type AgentMdFiles []string

func (f *AgentMdFiles) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case string:
		*f = AgentMdFiles{x}
		return nil
	case []any:
		out := make(AgentMdFiles, 0, len(x))
		for _, elem := range x {
			s, ok := elem.(string)
			if !ok {
				return fmt.Errorf("agents.projects entry must be string or string array")
			}
			out = append(out, s)
		}
		*f = out
		return nil
	default:
		return fmt.Errorf("agents.projects entry must be string or string array")
	}
}

func (f AgentMdFiles) Paths() []string {
	var out []string
	for _, p := range f {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

type AgentsConfig struct {
	ModelMode        string                  `toml:"model_mode"`
	InstructionsFile *string                 `toml:"instructions_file"`
	Projects         map[string]AgentMdFiles `toml:"projects"`
	UserTimeZone     *string                 `toml:"user_time_zone"`
	FleetOperators   []string                `toml:"fleet_operators"`
}

func (a AgentsConfig) TimeZone() string {
	if a.UserTimeZone != nil {
		if t := strings.TrimSpace(*a.UserTimeZone); t != "" {
			return t
		}
	}
	return ports.DefaultUserTimeZone
}

func (a AgentsConfig) GlobalFile() (string, bool) {
	if a.InstructionsFile == nil || strings.TrimSpace(*a.InstructionsFile) == "" {
		return "", false
	}
	return *a.InstructionsFile, true
}

func (a AgentsConfig) ProjectFiles(projectID, projectLabel string) []string {
	all, ok := a.Projects[projectID]
	if !ok {
		all = a.Projects[projectLabel]
	}
	return all.Paths()
}

func (a AgentsConfig) ToPort() ports.AgentsConfig {
	out := ports.AgentsConfig{
		ModelMode: a.ModelMode,
	}
	if out.ModelMode == "" {
		out.ModelMode = ports.DefaultModelMode
	}
	if a.InstructionsFile != nil {
		out.InstructionsFile = *a.InstructionsFile
	}
	if a.UserTimeZone != nil {
		out.UserTimeZone = *a.UserTimeZone
	}
	if len(a.FleetOperators) > 0 {
		out.FleetOperators = append([]string(nil), a.FleetOperators...)
	}
	if len(a.Projects) > 0 {
		out.Projects = make(map[string][]string, len(a.Projects))
		for k, v := range a.Projects {
			out.Projects[k] = append([]string(nil), v...)
		}
	}
	return out
}

func (j JudgeCfg) ToPort() ports.JudgeConfig {
	out := ports.JudgeConfig{
		Enabled:                 j.Enabled,
		KeyFile:                 j.KeyFile,
		Endpoint:                j.Endpoint,
		Model:                   j.Model,
		TimeoutMS:               j.TimeoutMS,
		MaxPerHour:              j.MaxPerHour,
		TranslateMinProbability: j.TranslateMinProbability,
	}
	if len(j.Projects) > 0 {
		out.Projects = append([]string(nil), j.Projects...)
	}
	return out
}

func DefaultConfig() Config {
	return Config{
		Supervisor:         DefaultSupervisorCfg(),
		Panes:              DefaultPanesCfg(),
		Build:              DefaultBuildCfg(),
		ChangelogTranslate: DefaultChangelogTranslateCfg(),
		OpenAIAPI:          DefaultOpenAICfg(),
		GeminiAPI:          DefaultGeminiCfg(),
		Agy:                DefaultAgyCfg(),
		Meeting:            DefaultMeetingCfg(),
		VoiceCall:          DefaultVoiceCallCfg(),
		Golden:             DefaultGoldenCfg(),
		ClaudeAPI:          defaultClaudeAPICfg(),
		MuseAPI:            defaultMuseAPICfg(),
		Server: ServerCfg{
			Listen:       defaultListen,
			HerdrSession: defaultHerdrSession,
		},
		Agents: AgentsConfig{
			ModelMode: ports.DefaultModelMode,
		},
		Claude: ClaudeCfg{
			ExcludeDynamicSystemPrompt: true,
		},
		Judge: JudgeCfg{
			KeyFile:                 ports.DefaultJudgeKeyFile,
			Endpoint:                ports.DefaultJudgeEndpoint,
			Model:                   ports.DefaultJudgeModel,
			TimeoutMS:               ports.DefaultJudgeTimeoutMS,
			MaxPerHour:              ports.DefaultJudgeMaxPerHour,
			TranslateMinProbability: ports.DefaultJudgeTranslateMinProb,
		},
	}
}

func PathIn(dataDir string) string {
	return filepath.Join(dataDir, fileName)
}

func Load(dataDir string) (Config, error) {
	path := filepath.Join(dataDir, fileName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultConfig(), nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}
	cfg, err := decode(raw)
	if err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	WarnHostBaselineOnce(cfg)
	return cfg, nil
}

func parseFile(path string, raw []byte) (Config, error) {
	cfg, err := decode(raw)
	if err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	warnUnknownKeys(path, raw)
	WarnHostBaselineOnce(cfg)
	return cfg, nil
}

func Parse(raw []byte) (Config, error) {
	cfg, err := decode(raw)
	if err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", fileName, err)
	}
	return cfg, nil
}

func decode(original []byte) (Config, error) {
	text, tree, _, err := exactCase(original)
	if err != nil {
		return Config{}, err
	}
	text = normalizeMultilineCRLF(text)
	if err := tomltext.CheckTOML10(string(original)); err != nil {
		return Config{}, err
	}
	if err := checkRuntimeOverrides(tree); err != nil {
		return Config{}, err
	}
	if err := checkUnsigned(tree); err != nil {
		return Config{}, err
	}
	raw := []byte(text)
	cfg := DefaultConfig()
	cfg.Meeting.Roles = nil
	if _, err := toml.Decode(text, &cfg); err != nil {
		return Config{}, err
	}
	var required struct {
		Identities []struct {
			Name *string `toml:"name"`
			Kind *string `toml:"kind"`
		} `toml:"identities"`
		Hosts []struct {
			Name         *string `toml:"name"`
			SSH          *string `toml:"ssh"`
			SSHPort      *int64  `toml:"ssh_port"`
			HerdrSession *string `toml:"herdr_session"`
		} `toml:"hosts"`
	}
	if _, err := toml.Decode(string(raw), &required); err != nil {
		return Config{}, err
	}
	if err := projectDefaults(raw, &cfg); err != nil {
		return Config{}, err
	}
	if s := strings.TrimSpace(cfg.MuseAPI.StopAt); s != "" {
		if _, err := time.Parse(time.RFC3339, s); err != nil {
			slog.Warn("muse_api.stop_at 不是 RFC3339 時間，改用預設值（daemon 照常啟動）", "stop_at", s, "error", err)
			cfg.MuseAPI.StopAt = ports.MuseAPIStopAtDefault
		}
	}
	if s := strings.TrimSpace(cfg.MuseAPI.CountSince); s != "" {
		if _, err := time.Parse(time.RFC3339, s); err != nil {
			slog.Warn("muse_api.count_since 不是 RFC3339 時間，改為計入全部用量（daemon 照常啟動）", "count_since", s, "error", err)
			cfg.MuseAPI.CountSince = ""
		}
	}
	if err := cfg.Build.finish(text); err != nil {
		return Config{}, err
	}
	cfg.Supervisor.clamp()
	cfg.Agy.clamp()
	cfg.Meeting.clamp()
	for _, id := range required.Identities {
		if id.Name == nil {
			return Config{}, errors.New("missing field `name`")
		}
		if id.Kind == nil {
			return Config{}, errors.New("missing field `kind`")
		}
	}
	for _, h := range required.Hosts {
		if h.Name == nil {
			return Config{}, errors.New("missing field `name`")
		}
		if h.SSH == nil {
			return Config{}, errors.New("missing field `ssh`")
		}
	}
	switch cfg.Agents.ModelMode {
	case "claude", "claude_codex":
	default:
		return Config{}, fmt.Errorf("unknown variant `%s`, expected `claude` or `claude_codex`", cfg.Agents.ModelMode)
	}
	for i := range cfg.Hosts {
		var given struct {
			port, session bool
		}
		if i < len(required.Hosts) {
			given.port = required.Hosts[i].SSHPort != nil
			given.session = required.Hosts[i].HerdrSession != nil
		}
		if cfg.Hosts[i].SSHPort == 0 && !given.port {
			cfg.Hosts[i].SSHPort = defaultSSHPort
		}
		if cfg.Hosts[i].HerdrSession == "" && !given.session {
			cfg.Hosts[i].HerdrSession = defaultHerdrSession
		}
	}
	return cfg, nil
}

func ExpandHome(value, home string) string {
	out := value
	if value == "~" {
		out = home
	} else if rest, ok := strings.CutPrefix(value, "~/"); ok {
		out = home + "/" + rest
	}
	out = strings.ReplaceAll(out, "${HOME}", home)
	var b strings.Builder
	for i := 0; i < len(out); {
		if strings.HasPrefix(out[i:], "$HOME") && (i+5 == len(out) || !isIdentByte(out[i+5])) {
			b.WriteString(home)
			i += 5
			continue
		}
		b.WriteByte(out[i])
		i++
	}
	return b.String()
}

func isIdentByte(c byte) bool {
	return c == '_' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
