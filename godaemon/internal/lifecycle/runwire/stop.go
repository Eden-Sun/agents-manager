package runwire

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/bottrash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StopHosts struct {
	LateHostRuntime
}

var _ stop.Hosts = StopHosts{}

func (h StopHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return h.B.Auth.RunIfCurrent(ctx, fence, fn)
}

type StopRemoteHosts struct{ B *Base }

var _ stop.RemoteHosts = StopRemoteHosts{}

func (h StopRemoteHosts) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	return h.B.Auth.CurrentFence(ctx, host)
}

func (h StopRemoteHosts) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	return h.B.Auth.Home(ctx, fence)
}

type StopRuntime struct{ B *Base }

var _ stop.Runtime = StopRuntime{}

func (r StopRuntime) RefuseHandedOff(ctx context.Context, bot ports.BotID) error {
	return r.B.refuseHandedOff(ctx, bot)
}

func (r StopRuntime) RefreshBackgroundJobs(ctx context.Context, run db.Run, kind string) bool {
	return r.B.Peers.RefreshBackgroundJobs != nil && r.B.Peers.RefreshBackgroundJobs(ctx, run, kind)
}

func (r StopRuntime) BackgroundJobsCount(run ports.RunID) (uint32, bool) {
	return r.B.Counts.Known(run)
}

func (r StopRuntime) StopPreview(ctx context.Context, bot ports.BotID, fence *ports.HostFence) bool {
	return r.B.Peers.StopPreview != nil && r.B.Peers.StopPreview(ctx, bot, fence)
}

func (r StopRuntime) RestartInProgress(bot ports.BotID) bool { return r.B.Holds.InProgress(bot) }

func (r StopRuntime) CancelAPIErrorNudge(bot ports.BotID) {
	if f := r.B.Peers.CancelAPIErrorNudge; f != nil {
		f(bot)
	}
}

func (r StopRuntime) ReconcileHost(ctx context.Context, host ports.HostID) error {
	rec, err := use(r.B.Peers.Reconcile)
	if err != nil {
		return err
	}
	return rec.ReconcileHost(ctx, host)
}

func (b *Base) refuseHandedOff(ctx context.Context, bot ports.BotID) error {
	var to *string
	err := b.Store.Read(func(q db.CoreConn) error {
		var err error
		to, err = db.BotHandedOffTo(ctx, q, bot)
		return err
	})
	if err != nil {
		return &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("cannot tell whether bot `%s` was handed off: %v", bot, err)}
	}
	if to == nil {
		return nil
	}
	return ports.NewLcConflict("handed_off", map[string]any{
		"bot_id": bot, "handed_off_to": *to,
		"message": fmt.Sprintf("這個專案已移交給 %s 的 daemon 管理，這裡不替它開、關、送 prompt 或操作 pane；要收回請先清掉專案的「已移交」。", *to),
	})
}

type StopTurns struct{ B *Base }

type IdleObserver interface {
	Observe(run ports.RunID, agentStatus string, at ports.MonoTime)
	IdleFor(run ports.RunID, now ports.MonoTime) (time.Duration, bool)
}

var _ stop.TurnSupport = StopTurns{}

func (t StopTurns) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return t.B.TurnEchoTexts(ctx, turn)
}

func (t StopTurns) CodexPartialReply(screen string, sent []string) (string, bool) {
	return poller.CodexPartialReply(t.B.RT.CaptureParser, screen, sent)
}

func (t StopTurns) RecordDelivery(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord, at string) {
	if f := t.B.Peers.RecordDelivery; f != nil {
		f(ctx, bot, turn, rec, at)
	}
}

func (t StopTurns) RestoreAgyEcho(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string) {
	if f := t.B.Peers.RestoreAgyEcho; f != nil {
		f(ctx, fence, session, pane)
	}
}

func (t StopTurns) ClearAgyBusy(ctx context.Context, run ports.RunID) error {
	tr, err := use(t.B.Peers.AgyBusy)
	if err != nil {
		return err
	}
	return tr.ClearStored(ctx, run)
}

func (t StopTurns) ClearAgyBusyForFailedTurn(ctx context.Context, turn ports.TurnID) error {
	tr, err := use(t.B.Peers.AgyBusy)
	if err != nil {
		return err
	}
	return tr.ClearForFailedTurn(ctx, turn)
}

func (t StopTurns) ObserveIdle(run ports.RunID, agentStatus string) {
	if t.B.Peers.Idle == nil {
		return
	}
	if idle := t.B.Peers.Idle(); idle != nil {
		idle.Observe(run, agentStatus, t.B.RT.Clock.MonoNow())
	}
}

func (t StopTurns) IdleFor(run ports.RunID) (time.Duration, bool) {
	if t.B.Peers.Idle == nil {
		return 0, false
	}
	idle := t.B.Peers.Idle()
	if idle == nil {
		return 0, false
	}
	return idle.IdleFor(run, t.B.RT.Clock.MonoNow())
}

func (t StopTurns) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return t.B.localTranscriptAllowed(ctx, bot, path)
}

func (t StopTurns) CodexInterruptedAfter(ctx context.Context, bot db.Bot, run db.Run, sent []string) bool {
	host := t.B.codexHistory()
	return host != nil && codexrollout.InterruptedAfter(ctx, host, bot, run, sent)
}

type StopTrash struct{ B *Base }

var _ stop.Trash = StopTrash{}

func (t StopTrash) inner() stop.Trash {
	if t.B.Peers.Trash == nil {
		return nil
	}
	return t.B.Peers.Trash()
}

func (t StopTrash) MoveIn(ctx context.Context, bot ports.BotID, kind stop.TrashKind, path string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if t.B.RT.Mode != ports.ModeLive && !within(t.B.DataDir, path) {
		return "", false, ports.NewPortError(ports.PortUnavailable, "shadow 模式不搬資料目錄以外的 "+path)
	}
	return bottrash.MoveInKind(t.B.DataDir, bot, string(kind), path)
}

func within(root, path string) bool {
	root, path = filepath.Clean(root), filepath.Clean(path)
	return filepath.IsAbs(path) && strings.HasPrefix(path, root+string(filepath.Separator))
}

func (t StopTrash) AttachmentsDir(bot ports.BotID) string {
	return filepath.Join(t.B.DataDir, "attachments", bot)
}

func (t StopTrash) BotDir(bot ports.BotID) (string, error) {
	if in := t.inner(); in != nil {
		return in.BotDir(bot)
	}
	return "", ErrNotPorted
}

func (t StopTrash) HandedOffTo(ctx context.Context, bot ports.BotID) (*string, error) {
	var to *string
	err := t.B.Store.Read(func(q db.CoreConn) error {
		var err error
		to, err = db.BotHandedOffTo(ctx, q, bot)
		return err
	})
	return to, err
}

func (t StopTrash) ValidateWorkspace(ctx context.Context, workspace string) (string, bool) {
	if in := t.inner(); in != nil {
		return in.ValidateWorkspace(ctx, workspace)
	}
	return "", false
}

func (t StopTrash) GC(ctx context.Context) {
	bottrash.Sweep(ctx, t.B.Store, t.B.DataDir)
}

func (t StopTrash) IsSharedHost(ctx context.Context, host ports.HostID) bool {
	if in := t.inner(); in != nil {
		return in.IsSharedHost(ctx, host)
	}
	return true
}

func (t StopTrash) RecordRemotePurge(ctx context.Context, bot ports.BotID, host ports.HostID, ok bool, reason string) {
	if in := t.inner(); in != nil {
		in.RecordRemotePurge(ctx, bot, host, ok, reason)
	}
}

type SentProofFunc func(ctx context.Context) bool

var _ stop.SentProof = SentProofFunc(nil)

func (f SentProofFunc) Shows(ctx context.Context) bool { return f != nil && f(ctx) }
