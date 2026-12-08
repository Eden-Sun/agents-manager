package ports

import (
	"context"
	"encoding/json"
	"reflect"
	"time"
)

type ApiTurnKey struct {
	BotID  BotID
	RunID  RunID
	TurnID TurnID
}

type ApiRunKey struct {
	BotID BotID
	RunID RunID
}

type ApiNativeStartMode string

const (
	ApiNativeStartFresh  ApiNativeStartMode = "fresh"
	ApiNativeStartResume ApiNativeStartMode = "resume"
)

type ApiBeginStopMode struct {
	Kind     string
	Withdraw bool
}

type ApiRunCompletion string

const (
	ApiRunCompleted ApiRunCompletion = "completed"
	ApiRunFailed    ApiRunCompletion = "failed"
	ApiRunCancelled ApiRunCompletion = "cancelled"
)

type ApiRunStopProof struct {
	Confirmed bool
	Outcome   ApiRunCompletion
}

type ApiFreshTarget struct {
	SessionID  SessionID
	Generation uint64
}

type ApiFreshAvailability struct {
	Available bool
	Target    *ApiFreshTarget
}

type ApiFreshResult string

const (
	ApiFreshCleared ApiFreshResult = "cleared"
	ApiFreshSkipped ApiFreshResult = "skipped"
)

type ApiBeginStopResult string

const (
	ApiBeginStopStarted  ApiBeginStopResult = "started"
	ApiBeginStopNoActive ApiBeginStopResult = "no_active"
)

type ApiBotPort interface {
	ModeMarker
	NativeStart(ctx context.Context, botID BotID, mode ApiNativeStartMode) (RunID, error)
	NativePrompt(ctx context.Context, botID BotID, text, clientRequestID string) (PromptOut, error)
	NativePromptTTL(ctx context.Context, botID BotID, text, clientRequestID string, cacheTTLSecs *int64) (PromptOut, error)
	FreshTarget(ctx context.Context, botID BotID) (ApiFreshAvailability, error)
	RecoveryReady() bool
	ExplicitRetire(ctx context.Context, botID BotID, target ApiFreshTarget) (ApiFreshResult, error)
	RunBeginStop(ctx context.Context, key ApiRunKey, mode ApiBeginStopMode) (ApiBeginStopResult, error)
	TurnSpawnPending(ctx context.Context, key ApiTurnKey) error
	TurnSpawn(ctx context.Context, key ApiTurnKey) error
	RunCancelAndJoin(ctx context.Context, key ApiTurnKey) (ApiRunCompletion, error)
	TurnInterrupt(ctx context.Context, key ApiTurnKey) (ApiRunCompletion, error)
	RunStopProof(ctx context.Context, key ApiRunKey) (ApiRunStopProof, error)
	RunLive(ctx context.Context, key ApiTurnKey) (bool, error)
}

type JudgeRequest struct {
	Kind         string
	SystemPrompt string
	UserPrompt   string
	Model        string
}

type JudgeResponse struct {
	Text         string
	Model        string
	InputTokens  int64
	OutputTokens int64
}

type JudgeLLM interface {
	ModeMarker
	Evaluate(ctx context.Context, req JudgeRequest) (JudgeResponse, error)
}

type MaintenancePort interface {
	ModeMarker
	WindowHeld(ctx context.Context) (*WindowHeld, *WindowUnreadable, error)
}

type TurnCloseServices interface {
	ModeMarker
	TurnCloseFence(ctx context.Context, botID BotID) (*HostFence, error)
	TurnCloseAuthFailure(ctx context.Context, botID BotID, fence *HostFence) error
	TurnCloseOK(ctx context.Context, botID BotID, fence *HostFence) error
	TurnCloseClearLimit(ctx context.Context, botID BotID) error
}

type TurnControl interface {
	ModeMarker
	StartBot(ctx context.Context, bot BotID) (RunID, error)
	StopBot(ctx context.Context, bot BotID, reason *string) error
	SendPrompt(ctx context.Context, request PromptRequest) (TurnID, error)
	CompactBot(ctx context.Context, bot BotID, expectedRunID *RunID) error
	Interrupt(ctx context.Context, bot BotID, reason string) error
	QueueNotice(ctx context.Context, notice NoticeRequest) error
}

type SupervisorTurnOps interface {
	ModeMarker
	StartBot(ctx context.Context, botID BotID) (RunID, error)
	StartBotLockedWith(ctx context.Context, botID BotID, opts StartOpts) (RunID, error)
	StopBot(ctx context.Context, botID BotID) (bool, error)
	StopBotLockedIfIdle(ctx context.Context, botID BotID) (bool, error)
	PromptControlPlane(ctx context.Context, botID BotID, text, clientRequestID string, relayFrom *string) (PromptOut, error)
	PromptRelayed(ctx context.Context, botID BotID, text, clientRequestID string, attachmentIDs []string, relayFrom *string) (PromptOut, error)
	PromptRelayedQueueable(ctx context.Context, botID BotID, text, clientRequestID string, relayFrom *string, queueClass QueueClass) (PromptOut, error)
	InsertMessage(ctx context.Context, conversationID string, turnID *TurnID, role, content, source string, incomplete bool, snapshot *string) (MessageRecord, error)
	RevokeQueuedTurn(ctx context.Context, turnID TurnID, why string) (bool, error)
	AnnounceRevoked(ctx context.Context, turnID TurnID, revoked Revoked) error
	AssignmentWithdrawal(ctx context.Context, turnID TurnID) (*string, error)
	ScheduleFlushRetry(ctx context.Context, botID BotID, delay time.Duration) error
	BlockingQuotaHit(ctx context.Context, botID BotID, turnID TurnID) (*LimitHit, error)
}

type SupervisorQuotaOps interface {
	ModeMarker
	TryLimitHitForBot(ctx context.Context, botID BotID) (*LimitHit, error)
	NextResetForBot(ctx context.Context, botID BotID) (*string, error)
	BillingIdentity(ctx context.Context, botID BotID) (*string, error)
	QuotaBaseForHost(ctx context.Context, host HostID, kind string, identity *string) (string, error)
	SeedLimitHit(ctx context.Context, host HostID, base, until, message string, bucket *string) (bool, error)
	RunningModel(ctx context.Context, botID BotID) (*string, error)
	LimitClearedSince(ctx context.Context, botID BotID, since time.Time) (bool, error)
	QuotaSnapshot(ctx context.Context) (map[QuotaKey]QuotaSnapshot, error)
	QuotaReading(ctx context.Context, key QuotaKey) (*QuotaSnapshot, error)
	QuotaRecentlyHeld(botID BotID) bool
}

type JudgeOps interface {
	ModeMarker
	ShadowSettled(ctx context.Context, assignmentID string, botID BotID, turnID *TurnID, turnStatus string, result *string) error
	StuckSweep(ctx context.Context) error
	ScheduleAssignment(ctx context.Context, assignmentID string) error
}

type IdentityInfo struct {
	Name   string
	Kind   string
	Home   *string
	Config map[string]string
}

type DeployBehindInfo struct {
	Behind  int
	HeadSHA string
	LiveSHA string
	Summary string
}

type HostProbes interface {
	ModeMarker
	PaneShowsLoginProblem(ctx context.Context, runID RunID) (*bool, error)
	ProcessDump(ctx context.Context, host HostID) (string, error)
	IdentityForHost(ctx context.Context, host HostID, name string) (*IdentityInfo, error)
	DeployBehind(ctx context.Context) (DeployBehindInfo, error)
	ReleaseTriageHealthProbe(ctx context.Context) (json.RawMessage, bool, error)
	DueActionsSnapshot(ctx context.Context) (json.RawMessage, error)
	PrimaryKeepWarmTick(ctx context.Context) error
	IsShareBot(ctx context.Context, botID BotID) (bool, error)
}

type LocalAccountView interface {
	ModeMarker
	BackgroundJobsKnown(runID RunID) (uint32, bool)
	BackgroundJobsDuration(runID RunID) (BackgroundJobsDuration, bool)
	DeployUserEscalated(approvalID string) bool
}

type IncidentState interface {
	ModeMarker
	ClassifyFailureCount() uint32
	IncClassifyFailure() uint32
	ResetClassifyFailure()
	SpoolFoldStuckSnapshot() map[string]SpoolFoldStuck
	RemoteShimStaleSnapshot() map[string]string
}

type BotLamp interface {
	ModeMarker
	BotLamp(ctx context.Context, botID BotID, runID *RunID) (string, error)
}

type ControllerRuntime interface {
	ModeMarker
	SpawnSupervisorController(ctx context.Context, generation int64) error
}

type CandidateSwitch interface {
	ModeMarker
	SwitchSupervisorCandidate(ctx context.Context, next, reason string, resetAt *string) (bool, error)
}

type DaemonConnection interface {
	ModeMarker
	DaemonConnected() bool
}

type ConfigProjection interface {
	ModeMarker
	UpdateAndProject(ctx context.Context, fn func(cfg map[string]any) error) error
}

type RuntimeSet struct {
	Mode               Mode
	DBContext          DBContext
	Clock              Clock
	BotLock            BotLock
	EventSink          EventSink
	TurnEvents         TurnEvents
	HostRuntime        HostRuntime
	HerdrPort          HerdrPort
	RunPaneReader      RunPaneReader
	StyledPaneReader   StyledRunPaneReader
	HostExec           HostExecPort
	Transcripts        TranscriptAccess
	PaneProbe          PaneProbe
	ProcEnv            ProcEnv
	KindProbe          KindProbe
	CaptureParser      CaptureParser
	QuotaAccess        QuotaAccess
	SystemMessages     SystemMessageWriter
	BgTasks            BgTasks
	RuntimeMeta        RuntimeMeta
	ApiBot             ApiBotPort
	JudgeLLM           JudgeLLM
	Maintenance        MaintenancePort
	TurnClose          TurnCloseServices
	TurnControl        TurnControl
	SupervisorTurnOps  SupervisorTurnOps
	SupervisorQuotaOps SupervisorQuotaOps
	JudgeOps           JudgeOps
	HostProbes         HostProbes
	LocalAccountView   LocalAccountView
	IncidentState      IncidentState
	BotLamp            BotLamp
	ControllerRuntime  ControllerRuntime
	CandidateSwitch    CandidateSwitch
	DaemonConnection   DaemonConnection
	ConfigProjection   ConfigProjection
}

func isNilPort(v ModeMarker) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	k := rv.Kind()
	if k == reflect.Ptr || k == reflect.Interface || k == reflect.Slice || k == reflect.Map || k == reflect.Func || k == reflect.Chan {
		return rv.IsNil()
	}
	return false
}

func (r *RuntimeSet) Validate() error {
	if r == nil {
		return NewPortError(PortInvalidInput, "runtime set is nil")
	}
	if r.Mode != ModeLive && r.Mode != ModeReplay {
		return NewPortError(PortInvalidInput, "invalid runtime mode: "+string(r.Mode))
	}
	checks := []struct {
		name string
		port ModeMarker
	}{
		{"DBContext", r.DBContext},
		{"Clock", r.Clock},
		{"BotLock", r.BotLock},
		{"EventSink", r.EventSink},
		{"TurnEvents", r.TurnEvents},
		{"HostRuntime", r.HostRuntime},
		{"HerdrPort", r.HerdrPort},
		{"RunPaneReader", r.RunPaneReader},
		{"StyledPaneReader", r.StyledPaneReader},
		{"HostExec", r.HostExec},
		{"Transcripts", r.Transcripts},
		{"PaneProbe", r.PaneProbe},
		{"ProcEnv", r.ProcEnv},
		{"KindProbe", r.KindProbe},
		{"CaptureParser", r.CaptureParser},
		{"QuotaAccess", r.QuotaAccess},
		{"SystemMessages", r.SystemMessages},
		{"BgTasks", r.BgTasks},
		{"RuntimeMeta", r.RuntimeMeta},
		{"ApiBot", r.ApiBot},
		{"JudgeLLM", r.JudgeLLM},
		{"Maintenance", r.Maintenance},
		{"TurnClose", r.TurnClose},
		{"TurnControl", r.TurnControl},
		{"SupervisorTurnOps", r.SupervisorTurnOps},
		{"SupervisorQuotaOps", r.SupervisorQuotaOps},
		{"JudgeOps", r.JudgeOps},
		{"HostProbes", r.HostProbes},
		{"LocalAccountView", r.LocalAccountView},
		{"IncidentState", r.IncidentState},
		{"BotLamp", r.BotLamp},
		{"ControllerRuntime", r.ControllerRuntime},
		{"CandidateSwitch", r.CandidateSwitch},
		{"DaemonConnection", r.DaemonConnection},
		{"ConfigProjection", r.ConfigProjection},
	}
	for _, c := range checks {
		if isNilPort(c.port) {
			return NewPortError(PortInvalidInput, "missing port: "+c.name)
		}
		if got := c.port.PortMode(); got != r.Mode {
			return NewPortError(PortInvalidInput, "port "+c.name+" mode mismatch: got "+string(got)+", want "+string(r.Mode))
		}
	}
	if r.Mode == ModeLive {
		if r.DBContext.DB() == nil {
			return NewPortError(PortInvalidInput, "live mode requires non-nil DB")
		}
		if r.DBContext.IsShadow() {
			return NewPortError(PortInvalidInput, "live mode must not use shadow DB")
		}
	}
	if r.Mode == ModeReplay && !r.DBContext.IsShadow() {
		return NewPortError(PortInvalidInput, "replay mode requires shadow DB")
	}
	return nil
}
