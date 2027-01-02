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
	WorkspaceClose(workspaceID string) error
	TabCreate(workspaceID, cwd, label string, env any) (herdr.PaneInfo, error)
	TabList(workspaceID string) ([]herdr.TabInfo, error)
	TabClose(tabID string) (bool, error)
	PaneClose(paneID string) error
	PaneSendText(paneID, text string) error
	AgentStart(name, kind, paneID string, args []string, timeoutMS uint64) (herdr.AgentInfo, error)
	AgentGet(target string) (*herdr.AgentInfo, error)
	AgentWaitReady(kind, target string, until []herdr.AgentStatus, timeoutMS uint64) (herdr.AgentInfo, error)
	AgentSendKeys(target string, keys []string) error
	PaneGet(paneID string) (*herdr.PaneInfo, error)
}

type ContextBound interface {
	Within(ctx context.Context) HerdrClient
}

type Hosts interface {
	Fence(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
	TargetEpoch(ctx context.Context, host string) *int64
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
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

	ProfileEffort string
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
	Err       error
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

type BackgroundJobs interface {
	Refresh(ctx context.Context, run db.Run, kind string)
	Known(run ports.RunID) (uint32, bool)
}

type RestartIntents interface {
	PrepareIntent(ctx context.Context, bot ports.BotID, host string, payload map[string]any, ttlSecs int64) (string, error)
	CompleteIntent(ctx context.Context, intent string) error
	AbandonIntent(ctx context.Context, intent, why string) error
	FailIntent(ctx context.Context, intent, why string) error
}

type RestartHolds interface {
	BeginHold(bot ports.BotID) func()
}

type Stopper interface {
	StopForRestartLocked(ctx context.Context, guard ports.BotLockGuard, fence *ports.HostFence) (bool, error)
	StopForRestartIfIdleLocked(ctx context.Context, guard ports.BotLockGuard, refuseBackgroundJobs bool, fence *ports.HostFence) (bool, error)
	RunAlive(ctx context.Context, run db.Run) bool
	FailInFlight(ctx context.Context, run ports.RunID, note string) error
	TurnUnwritable(ctx context.Context, bot ports.BotID, run ports.RunID, what string, cause error) error
	BackToRunning(ctx context.Context, run ports.RunID)
}

type Exits interface {
	MarkRunExited(ctx context.Context, run ports.RunID, reason string)
}

type ChildOps interface {
	ClientForRun(ctx context.Context, run db.Run) (HerdrClient, *ports.HostFence, error)
	ExecutionTarget(ctx context.Context, client HerdrClient, run db.Run, bot db.Bot) (string, error)
	ChildArgs(ctx context.Context, bot db.Bot, host string) ([]string, error)
	SpawnAdoptedCapture(run ports.RunID, bot ports.BotID)
}

type ChildSafety interface {
	RecordRetirementGrace(ctx context.Context, bot ports.BotID) error
	HoldAfterNameTaken(ctx context.Context, bot ports.BotID, agent string) error
	ClearRetirementGrace(ctx context.Context, bot ports.BotID) error
	ClearAfterSuccessfulRestart(ctx context.Context, bot ports.BotID) error
}
