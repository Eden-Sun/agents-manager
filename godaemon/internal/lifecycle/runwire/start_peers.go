package runwire

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StartForkSources struct{ B *Base }

var _ start.ForkSources = StartForkSources{}

func (a StartForkSources) inner() start.ForkSources {
	if a.B.Peers.StartForkSources == nil {
		return nil
	}
	return a.B.Peers.StartForkSources()
}

func (a StartForkSources) ForkFrom(ctx context.Context, bot ports.BotID) (*string, error) {
	if in := a.inner(); in != nil {
		return in.ForkFrom(ctx, bot)
	}
	return nil, ErrNotWired
}

type StartNamingPolicy struct{ B *Base }

var _ start.NamingPolicy = StartNamingPolicy{}

func (a StartNamingPolicy) inner() start.NamingPolicy {
	if a.B.Peers.StartNamingPolicy == nil {
		return nil
	}
	return a.B.Peers.StartNamingPolicy()
}

func (a StartNamingPolicy) AgentName(projectLabel string, bot ports.BotID) string {
	if in := a.inner(); in != nil {
		return in.AgentName(projectLabel, bot)
	}
	return ""
}

type StartIdentities struct{ B *Base }

var _ start.Identities = StartIdentities{}

func (a StartIdentities) inner() start.Identities {
	if a.B.Peers.StartIdentities == nil {
		return nil
	}
	return a.B.Peers.StartIdentities()
}

func (a StartIdentities) ForHost(ctx context.Context, host, name string) *ports.IdentityInfo {
	if in := a.inner(); in != nil {
		return in.ForHost(ctx, host, name)
	}
	return nil
}

func (a StartIdentities) EnsureHostToolsDetected(ctx context.Context, host string) error {
	if in := a.inner(); in != nil {
		return in.EnsureHostToolsDetected(ctx, host)
	}
	return ErrNotWired
}

func (a StartIdentities) CachedLoggedOut(ctx context.Context, host, name string) bool {
	if in := a.inner(); in != nil {
		return in.CachedLoggedOut(ctx, host, name)
	}
	return false
}

func (a StartIdentities) RecheckLogin(ctx context.Context, host, name string) *bool {
	if in := a.inner(); in != nil {
		return in.RecheckLogin(ctx, host, name)
	}
	return nil
}

func (a StartIdentities) LocalHome() string {
	if in := a.inner(); in != nil {
		return in.LocalHome()
	}
	return ""
}

func (a StartIdentities) EnsureClaudeOnboarded(dir string) bool {
	if in := a.inner(); in != nil {
		return in.EnsureClaudeOnboarded(dir)
	}
	return false
}

type StartLauncher struct{ B *Base }

var _ start.Launcher = StartLauncher{}

func (a StartLauncher) inner() start.Launcher {
	if a.B.Peers.StartLauncher == nil {
		return nil
	}
	return a.B.Peers.StartLauncher()
}

func (a StartLauncher) Prepare(ctx context.Context, req start.LaunchRequest) (start.LaunchPlan, error) {
	if in := a.inner(); in != nil {
		return in.Prepare(ctx, req)
	}
	return start.LaunchPlan{}, ErrNotWired
}

type StartFlags struct{ B *Base }

var _ start.Flags = StartFlags{}

func (a StartFlags) inner() start.Flags {
	if a.B.Peers.StartFlags == nil {
		return nil
	}
	return a.B.Peers.StartFlags()
}

func (a StartFlags) StartFlags(ctx context.Context) (start.StartFlags, error) {
	if in := a.inner(); in != nil {
		return in.StartFlags(ctx)
	}
	return start.StartFlags{}, ErrNotWired
}

type StartTranscripts struct{ B *Base }

var _ start.Transcripts = StartTranscripts{}

func (a StartTranscripts) inner() start.Transcripts {
	if a.B.Peers.StartTranscripts == nil {
		return nil
	}
	return a.B.Peers.StartTranscripts()
}

func (a StartTranscripts) StageLocal(ctx context.Context, botName, transcript, newProjects string) string {
	if in := a.inner(); in != nil {
		return in.StageLocal(ctx, botName, transcript, newProjects)
	}
	return ""
}

func (a StartTranscripts) HasClaudeShape(path string) bool {
	if in := a.inner(); in != nil {
		return in.HasClaudeShape(path)
	}
	return false
}

func (a StartTranscripts) RewindAnchor(ctx context.Context, session string) {
	if in := a.inner(); in != nil {
		in.RewindAnchor(ctx, session)
	}
}

type StartEffects struct{ B *Base }

var _ start.Effects = StartEffects{}

func (a StartEffects) inner() start.Effects {
	if a.B.Peers.StartEffects == nil {
		return nil
	}
	return a.B.Peers.StartEffects()
}

func (a StartEffects) AfterStartResumeMenu(ctx context.Context, kind, runID string, reported herdr.AgentStatus, expected *ports.HostFence) herdr.AgentStatus {
	if in := a.inner(); in != nil {
		return in.AfterStartResumeMenu(ctx, kind, runID, reported, expected)
	}
	return reported
}

func (a StartEffects) ClaudeLiveStartFresh(runID string) {
	if in := a.inner(); in != nil {
		in.ClaudeLiveStartFresh(runID)
	}
}

func (a StartEffects) SpawnBootVersionRead(ctx context.Context, client start.HerdrClient, fence *ports.HostFence, kind, botID, runID, paneID string) {
	if in := a.inner(); in != nil {
		in.SpawnBootVersionRead(ctx, client, fence, kind, botID, runID, paneID)
	}
}

func (a StartEffects) ScheduleCodexNoticeCapture(botID, runID string) {
	if in := a.inner(); in != nil {
		in.ScheduleCodexNoticeCapture(botID, runID)
	}
}

func (a StartEffects) ApplyGrokStartupEffort(ctx context.Context, bot db.Bot, runID, paneID string, client start.HerdrClient) error {
	if in := a.inner(); in != nil {
		return in.ApplyGrokStartupEffort(ctx, bot, runID, paneID, client)
	}
	return ErrNotWired
}

func (a StartEffects) ShimExportLine(quotedDir string) string {
	if in := a.inner(); in != nil {
		return in.ShimExportLine(quotedDir)
	}
	return ""
}

func (a StartEffects) CodexVersionProbe() string {
	if in := a.inner(); in != nil {
		return in.CodexVersionProbe()
	}
	return ""
}

func (a StartEffects) RememberCodexCLIVersion(runID, version string) {
	if in := a.inner(); in != nil {
		in.RememberCodexCLIVersion(runID, version)
	}
}

func (a StartEffects) AgyClone(ctx context.Context, bot db.Bot, host, from, cwd, runID string) start.AgyCopy {
	if in := a.inner(); in != nil {
		return in.AgyClone(ctx, bot, host, from, cwd, runID)
	}
	return start.AgyCopy{Code: "not_wired", Cause: ErrNotWired.Error()}
}

type StartAPIBots struct{ B *Base }

var _ start.APIBots = StartAPIBots{}

func (a StartAPIBots) inner() start.APIBots {
	if a.B.Peers.StartAPIBots == nil {
		return nil
	}
	return a.B.Peers.StartAPIBots()
}

func (a StartAPIBots) NativeStart(ctx context.Context, bot ports.BotID, required bool) start.APIStart {
	if in := a.inner(); in != nil {
		return in.NativeStart(ctx, bot, required)
	}
	return start.APIStart{Unexpected: true}
}

type StartChildOps struct{ B *Base }

var _ start.ChildOps = StartChildOps{}

func (a StartChildOps) inner() start.ChildOps {
	if a.B.Peers.StartChildOps == nil {
		return nil
	}
	return a.B.Peers.StartChildOps()
}

func (a StartChildOps) ClientForRun(ctx context.Context, run db.Run) (start.HerdrClient, *ports.HostFence, error) {
	if in := a.inner(); in != nil {
		return in.ClientForRun(ctx, run)
	}
	return nil, nil, ErrNotWired
}

func (a StartChildOps) ExecutionTarget(ctx context.Context, client start.HerdrClient, run db.Run, bot db.Bot) (string, error) {
	if in := a.inner(); in != nil {
		return in.ExecutionTarget(ctx, client, run, bot)
	}
	return "", ErrNotWired
}

func (a StartChildOps) ChildArgs(ctx context.Context, bot db.Bot, host string) ([]string, error) {
	if in := a.inner(); in != nil {
		return in.ChildArgs(ctx, bot, host)
	}
	return nil, ErrNotWired
}

func (a StartChildOps) SpawnAdoptedCapture(run ports.RunID, bot ports.BotID) {
	if in := a.inner(); in != nil {
		in.SpawnAdoptedCapture(run, bot)
	}
}

type StartChildSafety struct{ B *Base }

var _ start.ChildSafety = StartChildSafety{}

func (a StartChildSafety) inner() start.ChildSafety {
	if a.B.Peers.StartChildSafety == nil {
		return nil
	}
	return a.B.Peers.StartChildSafety()
}

func (a StartChildSafety) RecordRetirementGrace(ctx context.Context, bot ports.BotID) error {
	if in := a.inner(); in != nil {
		return in.RecordRetirementGrace(ctx, bot)
	}
	return ErrNotWired
}

func (a StartChildSafety) HoldAfterNameTaken(ctx context.Context, bot ports.BotID, agent string) error {
	if in := a.inner(); in != nil {
		return in.HoldAfterNameTaken(ctx, bot, agent)
	}
	return ErrNotWired
}

func (a StartChildSafety) ClearRetirementGrace(ctx context.Context, bot ports.BotID) error {
	if in := a.inner(); in != nil {
		return in.ClearRetirementGrace(ctx, bot)
	}
	return ErrNotWired
}

func (a StartChildSafety) ClearAfterSuccessfulRestart(ctx context.Context, bot ports.BotID) error {
	if in := a.inner(); in != nil {
		return in.ClearAfterSuccessfulRestart(ctx, bot)
	}
	return ErrNotWired
}

type StartSends struct{ B *Base }

var _ start.Sends = StartSends{}

func (a StartSends) inner() start.Sends {
	if a.B.Peers.StartSends == nil {
		return nil
	}
	return a.B.Peers.StartSends()
}

func (a StartSends) ResolveAttachments(ctx context.Context, bot ports.BotID, ids []string) ([]start.Attachment, error) {
	if in := a.inner(); in != nil {
		return in.ResolveAttachments(ctx, bot, ids)
	}
	return nil, ErrNotWired
}

func (a StartSends) DeliverText(text string, files []start.Attachment) string {
	if in := a.inner(); in != nil {
		return in.DeliverText(text, files)
	}
	return ""
}

func (a StartSends) BindAttachmentsTx(ctx context.Context, q db.CoreConn, msgID string, files []start.Attachment) error {
	if in := a.inner(); in != nil {
		return in.BindAttachmentsTx(ctx, q, msgID, files)
	}
	return ErrNotWired
}

func (a StartSends) ResolveShareToken(ctx context.Context, token string) (*string, error) {
	if in := a.inner(); in != nil {
		return in.ResolveShareToken(ctx, token)
	}
	return nil, ErrNotWired
}

func (a StartSends) TouchShare(ctx context.Context, bot ports.BotID) {
	if in := a.inner(); in != nil {
		in.TouchShare(ctx, bot)
	}
}

func (a StartSends) IngestUserPrompt(ctx context.Context, relay start.Relay, bot ports.BotID, msgID, turnID, text string) {
	if in := a.inner(); in != nil {
		in.IngestUserPrompt(ctx, relay, bot, msgID, turnID, text)
	}
}

func (a StartSends) AgyImagesBegin(ctx context.Context, bot ports.BotID, turnID, conv string) error {
	if in := a.inner(); in != nil {
		return in.AgyImagesBegin(ctx, bot, turnID, conv)
	}
	return ErrNotWired
}

func (a StartSends) IdleSleepWakeLocked(ctx context.Context, bot ports.BotID, why string) (bool, error) {
	if in := a.inner(); in != nil {
		return in.IdleSleepWakeLocked(ctx, bot, why)
	}
	return false, ErrNotWired
}

type StartPreflight struct{ B *Base }

var _ start.Preflight = StartPreflight{}

func (a StartPreflight) inner() start.Preflight {
	if a.B.Peers.StartPreflight == nil {
		return nil
	}
	return a.B.Peers.StartPreflight()
}

func (a StartPreflight) KindInstalled(ctx context.Context, host, kind string) error {
	if in := a.inner(); in != nil {
		return in.KindInstalled(ctx, host, kind)
	}
	return ErrNotWired
}

func (a StartPreflight) ClaudeHookWarning(ctx context.Context, bot db.Bot, host string) *string {
	if in := a.inner(); in != nil {
		return in.ClaudeHookWarning(ctx, bot, host)
	}
	return nil
}

func (a StartPreflight) Pretrust(ctx context.Context, bot db.Bot, host, dir string) []string {
	if in := a.inner(); in != nil {
		return in.Pretrust(ctx, bot, host, dir)
	}
	return nil
}

func (a StartPreflight) RefuseHandedOff(ctx context.Context, bot ports.BotID) error {
	return a.B.refuseHandedOff(ctx, bot)
}

func (a StartPreflight) ExpertHostGate(host string) sync.Locker { return a.B.expertGate(host) }

func (a StartPreflight) LaunchRev(bot db.Bot) string {
	if in := a.inner(); in != nil {
		return in.LaunchRev(bot)
	}
	return ""
}
