package ports

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"strings"
)

type DBContext interface {
	ModeMarker
	DB() *sql.DB
	IsShadow() bool
}

type BotLockGuard interface {
	BotID() BotID
	Held() bool
	Unlock()
}

type BotLockSet interface {
	BotIDs() []BotID
	Guard(bot BotID) (BotLockGuard, bool)
	Unlock()
}

type BotLock interface {
	ModeMarker
	LockBot(ctx context.Context, bot BotID) (BotLockGuard, error)
	TryLockBot(bot BotID) (BotLockGuard, bool)
	LockBotsInOrder(ctx context.Context, ids []BotID) (BotLockSet, error)
}

const (
	DefaultUserTimeZone                 = "Asia/Taipei"
	DefaultModelMode                    = "claude"
	DefaultJudgeKeyFile                 = "~/.config/typesafe/api-key"
	DefaultJudgeEndpoint                = "https://api.typesafe.ai/v1/systemone"
	DefaultJudgeModel                   = "jev-1.14.0"
	DefaultJudgeTimeoutMS        uint64 = 3000
	DefaultJudgeMaxPerHour       uint32 = 60
	DefaultJudgeTranslateMinProb        = 0.5
)

type AgentsConfig struct {
	ModelMode        string
	InstructionsFile string
	Projects         map[string][]string
	UserTimeZone     string
	FleetOperators   []string
}

func (a AgentsConfig) TimeZone() string {
	if t := strings.TrimSpace(a.UserTimeZone); t != "" {
		return t
	}
	return DefaultUserTimeZone
}

func (a AgentsConfig) GlobalFile() (string, bool) {
	return a.InstructionsFile, strings.TrimSpace(a.InstructionsFile) != ""
}

func (a AgentsConfig) ProjectFiles(projectID, projectLabel string) []string {
	all, ok := a.Projects[projectID]
	if !ok {
		all = a.Projects[projectLabel]
	}
	var out []string
	for _, p := range all {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

func (a AgentsConfig) ModelModeOrDefault() string {
	if a.ModelMode != "" {
		return a.ModelMode
	}
	return DefaultModelMode
}

type CodexConfig struct {
	InstantInterrupt bool
	StopHook         bool
}

type JudgeConfig struct {
	Enabled                 bool
	Projects                []string
	KeyFile                 string
	Endpoint                string
	Model                   string
	TimeoutMS               uint64
	MaxPerHour              uint32
	TranslateMinProbability float64
}

func DefaultJudgeConfig() JudgeConfig {
	return JudgeConfig{
		KeyFile:                 DefaultJudgeKeyFile,
		Endpoint:                DefaultJudgeEndpoint,
		Model:                   DefaultJudgeModel,
		TimeoutMS:               DefaultJudgeTimeoutMS,
		MaxPerHour:              DefaultJudgeMaxPerHour,
		TranslateMinProbability: DefaultJudgeTranslateMinProb,
	}
}

type HostCfgInfo struct {
	Name          string
	SSH           string
	SharedSession bool
	Env           map[string]string
}

type ConfigSnapshot struct {
	Listen               string
	ExternalAccess       bool
	TimeZone             string
	AutoUpdate           bool
	ExcludeDynamicPrompt bool
	FleetOperators       []string
	Identities           []IdentityInfo
	Hosts                []HostCfgInfo
	ProjectRules         map[string]string
	Agents               AgentsConfig
	Codex                CodexConfig
	Judge                JudgeConfig
	ClaudeAPI            ClaudeAPIConfig
	MuseAPI              MuseAPIConfig
}

type MuseAPIConfig struct {
	Enabled    bool
	KeyFile    string
	AutoStop   bool
	StopAt     string
	CountSince string
}

const MuseAPIStopAtDefault = "2026-12-16T15:59:00+08:00"

type ConfigReader interface {
	ModeMarker
	Path() string
	Snapshot(ctx context.Context) (ConfigSnapshot, error)
	AgentsFresh(ctx context.Context) (AgentsConfig, error)
	Identity(ctx context.Context, host HostID, name string) (*IdentityInfo, error)
	Host(ctx context.Context, name HostID) (*HostCfgInfo, error)
}

type EventSink interface {
	ModeMarker
	Emit(ctx context.Context, event EventEnvelope) (EventSeq, error)
	BotStatusChanged(ctx context.Context, bot BotID) error
	CurrentSeq() EventSeq
}

type TurnEvents interface {
	ModeMarker
	Publish(ctx context.Context, event TurnEvent) error
	TurnChanged(ctx context.Context, turn TurnID) error
}

type HostExecPort interface {
	ModeMarker
	Exec(ctx context.Context, fence HostFence, cmd string, stdin []byte) (ExecResult, error)
	WritePrivateFile(ctx context.Context, fence HostFence, path string, data []byte, mode fs.FileMode) error
	ReadFile(ctx context.Context, fence HostFence, path string, maxBytes int64) ([]byte, error)
}

type TranscriptAccess interface {
	ModeMarker
	LocalCodexRolloutPath(ctx context.Context, bot BotID, session SessionID) (string, bool, error)
	RemoteCodexRolloutRead(ctx context.Context, run RunID, bot BotID, session SessionID, offset *uint64, capBytes uint64) (*RemoteRollout, bool, error)
	ReadSessionTranscript(ctx context.Context, bot BotID, kind string, session SessionID, offset *uint64, capBytes uint64) (*TranscriptChunk, bool, error)
}

type PaneProbe interface {
	ModeMarker
	Dump(ctx context.Context, host HostID) (string, error)
	ShellTree(ctx context.Context, host HostID, shellPID int32) (string, error)
	ListenPorts(ctx context.Context, host HostID, pids []int32) ([]uint16, bool, error)
}

type ProcEnv interface {
	ModeMarker
	ReadEnv(ctx context.Context, host HostID, pid int32) (map[string]string, bool, error)
}

type KindProbe interface {
	ModeMarker
	ProbeKind(ctx context.Context, host HostID, kind string) (*string, error)
}

type CaptureParser interface {
	ModeMarker
	StillBusy(screen string) bool
	AwaitsInput(screen string) bool
	ExtractReply(screen string) (string, bool)
	NoiseLine(line string) bool
	Activity(screen string) (string, bool)
}

type QuotaAccess interface {
	ModeMarker
	ResolveKey(ctx context.Context, host, provider string, identity *string) (QuotaKey, error)
	Snapshot(ctx context.Context, key QuotaKey) (*QuotaSnapshot, error)
	StoreSnapshot(ctx context.Context, key QuotaKey, snapshot QuotaSnapshot) error
	RecordLimitHit(ctx context.Context, key QuotaKey, hit LimitHit) error
	ClearLimit(ctx context.Context, key QuotaKey) error
}

type SystemMessageWriter interface {
	ModeMarker
	AppendSystemMessage(ctx context.Context, bot BotID, content string) error
	AppendSystemMessageIdempotent(ctx context.Context, bot BotID, content string, idempotencyKey *string) error
}

type BgTasks interface {
	ModeMarker
	Go(ctx context.Context, name string, fn func(context.Context))
	Wait()
}

type RuntimeMeta interface {
	ModeMarker
	DataDir() string
	BotDir(botID BotID) (string, error)
	ExePath() string
	ListenPort() uint16
	BootID() string
	Instance() string
	Isolated() bool
	Shutdown() <-chan struct{}
}

func ValidID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func BotDirUnder(dataDir string, botID BotID) (string, error) {
	if !ValidID(botID) {
		return "", NewPortError(PortInvalidInput, "invalid bot id: "+botID)
	}
	return filepath.Join(dataDir, "bots", botID), nil
}
