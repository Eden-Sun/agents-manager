package start

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HerdrClient interface {
	WorkspaceGet(workspaceID string) (*herdr.WorkspaceInfo, error)
	WorkspaceCreate(cwd, label string, env any) (herdr.WorkspaceInfo, herdr.PaneInfo, error)
	TabCreate(workspaceID, cwd, label string, env any) (herdr.PaneInfo, error)
	TabList(workspaceID string) ([]herdr.TabInfo, error)
	TabClose(tabID string) (bool, error)
	PaneClose(paneID string) error
	PaneSendText(paneID, text string) error
	AgentStart(name, kind, paneID string, args []string, timeoutMS uint64) (herdr.AgentInfo, error)
	AgentGet(target string) (*herdr.AgentInfo, error)
	AgentWaitReady(kind, target string, until []herdr.AgentStatus, timeoutMS uint64) (herdr.AgentInfo, error)
}

type Hosts interface {
	Fence(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
	TargetEpoch(ctx context.Context, host string) *int64
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func() error) (bool, error)
	Stdout(ctx context.Context, host, script string, timeout time.Duration, what string) (string, error)
	ExecIfCurrent(ctx context.Context, fence ports.HostFence, script string) (string, bool, error)
}

type Routes interface {
	SessionForBot(ctx context.Context, bot db.Bot, host string, fence *ports.HostFence) (ports.SessionID, bool)
	Herdr(ctx context.Context, host string, session ports.SessionID, fence *ports.HostFence) (HerdrClient, bool)
	SessionConnected(ctx context.Context, host string, session ports.SessionID, fence *ports.HostFence) bool
	WatchPane(ctx context.Context, host string, session ports.SessionID, pane string)
}

type Identities interface {
	ForHost(ctx context.Context, host, name string) *ports.IdentityInfo
	EnsureHostToolsDetected(ctx context.Context, host string) error
	CachedLoggedOut(ctx context.Context, host, name string) bool
	RecheckLogin(ctx context.Context, host, name string) *bool
	LocalHome() string
	EnsureClaudeOnboarded(dir string) bool
}

type Preflight interface {
	KindInstalled(ctx context.Context, host, kind string) error
	ClaudeHookWarning(ctx context.Context, bot db.Bot, host string) *string
	Pretrust(ctx context.Context, bot db.Bot, host, dir string) []string
	RefuseHandedOff(ctx context.Context, bot ports.BotID) error
	ExpertHostGate(host string) sync.Locker
	LaunchRev(bot db.Bot) string
}

type LaunchRequest struct {
	Bot     db.Bot
	Project db.Project
	RunID   ports.RunID
	Host    string
	Fence   *ports.HostFence
}

type LaunchPlan struct {
	Agent      string
	Restricted *string
	ShimDir    *string
	Env        map[string]any
	Args       []string
	PolicyRev  *string
}

type Launcher interface {
	Prepare(ctx context.Context, req LaunchRequest) (LaunchPlan, error)
}

type StartFlags struct {
	CodexInstantInterrupt bool
	AgySendNowSteer       bool
	ClaudeExcludeDynamic  bool
}

type Flags interface {
	StartFlags(ctx context.Context) (StartFlags, error)
}

type Transcripts interface {
	StageLocal(ctx context.Context, botName, transcript, newProjects string) string
	HasClaudeShape(path string) bool
	RewindAnchor(ctx context.Context, session string)
}

type Nudges interface {
	PriorRunEndedBusy(ctx context.Context, bot db.Bot, resumeNative bool) *string
	BusyBeforeRestart(ctx context.Context, bot db.Bot, resumeNative bool) *string
	Arm(ctx context.Context, bot db.Bot, runID, busy string)
}

type AgyCopy struct {
	SessionID string
	Code      string
	Cause     string
}

type Effects interface {
	AfterStartResumeMenu(ctx context.Context, kind, runID string, reported herdr.AgentStatus, expected *ports.HostFence) herdr.AgentStatus
	ClaudeLiveStartFresh(runID string)
	SpawnBootVersionRead(ctx context.Context, client HerdrClient, fence *ports.HostFence, kind, botID, runID, paneID string)
	ScheduleCodexNoticeCapture(botID, runID string)
	ApplyGrokStartupEffort(ctx context.Context, bot db.Bot, runID, paneID string, client HerdrClient) error
	ShimExportLine(quotedDir string) string
	CodexVersionProbe() string
	RememberCodexCLIVersion(runID, version string)
	AgyClone(ctx context.Context, bot db.Bot, host, from, cwd, runID string) AgyCopy
}

type APIStart struct {
	RunID      string
	Refused    string
	ActiveRun  string
	ModelFrom  *string
	ModelTo    *string
	Unexpected bool
}

type APIBots interface {
	NativeStart(ctx context.Context, bot ports.BotID, required bool) APIStart
}
