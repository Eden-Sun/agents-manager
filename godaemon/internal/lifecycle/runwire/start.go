package runwire

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StartEvents struct{ B *Base }

var _ start.Events = StartEvents{}

func (e StartEvents) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	if svc, err := use(e.B.Peers.Messages); err == nil {
		svc.EmitMessageAdded(ctx, bot, m)
	}
}

func (e StartEvents) EmitTurn(ctx context.Context, turn ports.TurnID) {
	if svc, err := use(e.B.Peers.Messages); err == nil {
		svc.EmitTurn(ctx, turn)
	}
}

func (e StartEvents) Emit(ctx context.Context, kind string, bot *ports.BotID, payload map[string]any) {
	e.B.emitWarn(ctx, kind, bot, payload)
}

type StartHosts struct{ B *Base }

var _ start.Hosts = StartHosts{}

func (h StartHosts) Fence(ctx context.Context, host string) (*ports.HostFence, error) {
	return h.B.Auth.Fence(ctx, host)
}

func (h StartHosts) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	return h.B.Auth.IsCurrent(ctx, fence)
}

func (h StartHosts) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	return h.B.Auth.Home(ctx, fence)
}

func (h StartHosts) TargetEpoch(_ context.Context, host string) *int64 {
	if epoch, ok := h.B.targetEpoch(host); ok {
		return &epoch
	}
	return nil
}

func (h StartHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return h.B.Auth.RunIfCurrent(ctx, fence, fn)
}

func (h StartHosts) Stdout(ctx context.Context, host, script string, timeout time.Duration, what string) (string, error) {
	fence, err := h.B.fence(ctx, host)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", ports.NewPortError(ports.PortUnavailable, "unknown host `"+host+"`")
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := h.B.RT.HostExec.Exec(cctx, *fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", ports.NewPortError(ports.PortUnavailable, what+" failed")
	}
	return res.Stdout, nil
}

func (h StartHosts) ExecIfCurrent(ctx context.Context, fence ports.HostFence, script string) (string, bool, error) {
	var out string
	current, err := h.B.Auth.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		res, err := h.B.RT.HostExec.Exec(ctx, fence, script, nil)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return ports.NewPortError(ports.PortUnavailable, "remote script failed")
		}
		out = res.Stdout
		return nil
	})
	return out, current, err
}

type StartRoutes struct{ B *Base }

var _ start.Routes = StartRoutes{}

func (r StartRoutes) SessionForBot(ctx context.Context, bot db.Bot, host string, fence *ports.HostFence) (ports.SessionID, bool) {
	if fence != nil {
		if fence.HostID != host {
			return "", false
		}
		if ok, err := r.B.Auth.IsCurrent(ctx, *fence); err != nil || !ok {
			return "", false
		}
	}
	if host == LocalHost && bot.HerdrSession != nil {
		return *bot.HerdrSession, true
	}
	return r.B.SessionForHost(host)
}

func (r StartRoutes) Herdr(ctx context.Context, host string, session ports.SessionID, fence *ports.HostFence) (start.HerdrClient, bool) {
	if f := r.B.Peers.StartHerdr; f != nil {
		return f(ctx, host, session, fence)
	}
	return nil, false
}

func (r StartRoutes) SessionConnected(ctx context.Context, host string, session ports.SessionID, fence *ports.HostFence) bool {
	if fence == nil {
		cur, err := r.B.fence(ctx, host)
		if err != nil || cur == nil {
			return false
		}
		fence = cur
	}
	connected, err := LateHostRuntime(r).IsConnected(ctx, *fence, session)
	return err == nil && connected
}

func (r StartRoutes) WatchPane(ctx context.Context, host string, session ports.SessionID, pane string) {
	if f := r.B.Peers.WatchPane; f != nil {
		f(ctx, host, session, pane)
	}
}

type StartNudges struct{ B *Base }

var _ start.Nudges = StartNudges{}

func (n StartNudges) PriorRunEndedBusy(ctx context.Context, bot db.Bot, resumeNative bool) *string {
	if in, err := use(n.B.Peers.Nudger); err == nil {
		return in.PriorRunEndedBusy(ctx, bot, resumeNative)
	}
	return nil
}

func (n StartNudges) BusyBeforeRestart(ctx context.Context, bot db.Bot, resumeNative bool) *string {
	if in, err := use(n.B.Peers.Nudger); err == nil {
		return in.BusyBeforeRestart(ctx, bot, resumeNative)
	}
	return nil
}

func (n StartNudges) Arm(ctx context.Context, bot db.Bot, runID, busy string) {
	if in, err := use(n.B.Peers.Nudger); err == nil {
		in.Arm(ctx, bot, runID, busy)
	}
}

type StartBackgroundJobs struct{ B *Base }

var _ start.BackgroundJobs = StartBackgroundJobs{}

func (j StartBackgroundJobs) Refresh(ctx context.Context, run db.Run, kind string) bool {
	f := j.B.Peers.RefreshBackgroundJobs
	return f != nil && f(ctx, run, kind)
}

func (j StartBackgroundJobs) ReadOnce(ctx context.Context, run db.Run, kind string) (uint32, bool) {
	if f := j.B.Peers.ReadBackgroundJobs; f != nil {
		return f(ctx, run, kind)
	}
	return 0, false
}

func (j StartBackgroundJobs) Known(run ports.RunID) (uint32, bool) {
	return j.B.Counts.Known(run)
}

type StartIntents struct{ B *Base }

var _ start.RestartIntents = StartIntents{}

func (i StartIntents) PrepareIntent(ctx context.Context, bot ports.BotID, host string, payload map[string]any, ttlSecs int64) (string, error) {
	return i.B.Intents.PrepareRestart(ctx, bot, host, payload, ttlSecs, i.B.State.BootID())
}

func (i StartIntents) CompleteIntent(ctx context.Context, intent string) error {
	_, err := i.B.Intents.Complete(ctx, intent)
	return err
}

func (i StartIntents) AbandonIntent(ctx context.Context, intent, why string) error {
	_, err := i.B.Intents.Abandon(ctx, intent, why)
	return err
}

func (i StartIntents) FailIntent(ctx context.Context, intent, why string) error {
	_, err := i.B.Intents.Fail(ctx, intent, why)
	return err
}

type StartHolds struct{ B *Base }

var _ start.RestartHolds = StartHolds{}

func (h StartHolds) BeginHold(bot ports.BotID) func() { return h.B.Holds.Begin(bot).Release }

type StartExits struct{ B *Base }

var _ start.Exits = StartExits{}

func (e StartExits) MarkRunExited(ctx context.Context, run ports.RunID, reason string) {
	e.B.markRunExited(ctx, run, reason)
}

type StartPrompts struct{ B *Base }

var _ start.Prompts = StartPrompts{}

func (p StartPrompts) CheckSameText(ctx context.Context, turn db.Turn, text string, replyJSON *string) error {
	in, err := use(p.B.Peers.Prompts)
	if err != nil {
		return err
	}
	return in.CheckSameText(ctx, turn, text, replyJSON)
}

func (p StartPrompts) AnswerForTurn(ctx context.Context, t db.Turn) (ports.PromptOut, error) {
	in, err := use(p.B.Peers.Prompts)
	if err != nil {
		return ports.PromptOut{}, err
	}
	return in.AnswerForTurn(ctx, t)
}

func (p StartPrompts) MaintenanceRefusal(ctx context.Context) *ports.LcError {
	if p.B.RT.Maintenance == nil {
		return &ports.LcError{Kind: ports.LcUpstream, Message: "maintenance 還沒接線，先不收新的工作"}
	}
	return prompt.MaintenanceRefusal(ctx, p.B.RT.Maintenance, prompt.AdmissionGated)
}

func (p StartPrompts) QueueInsertError(botID, conv string, err error) *ports.LcError {
	return prompt.QueueInsertError(botID, conv, err)
}

func (p StartPrompts) PublishPromptMessage(ctx context.Context, botID, messageID string) {
	if in, err := use(p.B.Peers.Prompts); err == nil {
		in.PublishPromptMessage(ctx, botID, messageID)
	}
}

func (p StartPrompts) ComposeReply(text string, replyJSON *string) string {
	if f := p.B.Peers.ComposeReply; f != nil {
		return f(text, replyJSON)
	}
	return text
}

func relaySrc(r start.Relay) prompt.RelaySrc {
	return prompt.RelaySrc{From: r.From, Unverified: r.Unverified, Daemon: r.Daemon, QueueClass: r.QueueClass, Auth: r.Auth, ReplyJSON: r.ReplyJSON}
}

func (p StartPrompts) PromptFromAPI(ctx context.Context, bot, text, crid string, attachments []string, relay start.Relay, queueIfBusy bool) (ports.PromptOut, error) {
	in, err := use(p.B.Peers.Prompt)
	if err != nil {
		return ports.PromptOut{}, err
	}
	if queueIfBusy {
		return in.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, attachments, relaySrc(relay), false, nil)
	}
	return in.PromptFromAPI(ctx, bot, text, crid, attachments, relaySrc(relay), false, nil)
}

func (p StartPrompts) PromptFromShareWithToken(ctx context.Context, bot, text, crid string, attachments []string, relay start.Relay, queueIfBusy bool, token string) (ports.PromptOut, error) {
	in, err := use(p.B.Peers.Prompt)
	if err != nil {
		return ports.PromptOut{}, err
	}
	return in.PromptFromShareWithToken(ctx, bot, text, crid, attachments, relaySrc(relay), queueIfBusy, token)
}

type hostGates struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}

func (b *Base) expertGate(host string) sync.Locker {
	b.gates.mu.Lock()
	defer b.gates.mu.Unlock()
	if b.gates.m == nil {
		b.gates.m = map[string]*sync.Mutex{}
	}
	g := b.gates.m[host]
	if g == nil {
		g = &sync.Mutex{}
		b.gates.m[host] = g
	}
	return g
}
