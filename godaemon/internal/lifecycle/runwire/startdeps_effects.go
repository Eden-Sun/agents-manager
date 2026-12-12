package runwire

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const shimPathScrub = ` export PATH="$(printf %s "$PATH" | tr ':' '\n' | grep -v '/bots/[^/]*/bin$' | tr '\n' ':' | sed 's/:$//')"; export PATH=`

type LaunchEffects struct {
	Store           *db.CoreStore
	ResumeMenu      func(ctx context.Context, kind, runID string, reported herdr.AgentStatus, expected *ports.HostFence) herdr.AgentStatus
	LiveStartFresh  func(runID string)
	BootVersionRead func(ctx context.Context, fence *ports.HostFence, kind, botID, runID, paneID string)
	NoticeCapture   func() func(botID, runID string)
	AgyCopies       *agycopy.Service
}

var _ start.Effects = LaunchEffects{}

func (e LaunchEffects) AfterStartResumeMenu(ctx context.Context, kind, runID string, reported herdr.AgentStatus, expected *ports.HostFence) herdr.AgentStatus {
	return e.ResumeMenu(ctx, kind, runID, reported, expected)
}

func (e LaunchEffects) ClaudeLiveStartFresh(runID string) { e.LiveStartFresh(runID) }

func (e LaunchEffects) SpawnBootVersionRead(ctx context.Context, _ start.HerdrClient, fence *ports.HostFence, kind, botID, runID, paneID string) {
	e.BootVersionRead(ctx, fence, kind, botID, runID, paneID)
}

func (e LaunchEffects) ScheduleCodexNoticeCapture(botID, runID string) {
	if capture := e.NoticeCapture(); capture != nil {
		capture(botID, runID)
		return
	}
	slog.Warn("codex notice capture is not wired", "bot", botID, "run", runID)
}

func (LaunchEffects) ApplyGrokStartupEffort(context.Context, db.Bot, string, string, start.HerdrClient) error {
	return nil
}

func (LaunchEffects) ShimExportLine(quotedDir string) string {
	return shimPathScrub + quotedDir + ":\"$PATH\"\n"
}

func (LaunchEffects) CodexVersionProbe() string {
	return tools.LoginAbsSh("codex") + `; "$p" --version`
}

func (LaunchEffects) RememberCodexCLIVersion(runID, version string) {
	codexupdate.RememberCLIVersion(runID, version)
}

func (e LaunchEffects) AgyClone(ctx context.Context, bot db.Bot, host, from, cwd, runID string) start.AgyCopy {
	if e.AgyCopies == nil {
		return start.AgyCopy{Code: "not_wired", Cause: ErrNotWired.Error()}
	}
	id, err := e.AgyCopies.CloneConversation(ctx, host, bot.Identity, from, &cwd)
	if err != nil {
		var orphan *agycopy.OrphanCopyError
		if errors.As(err, &orphan) {
			e.AgyCopies.DiscardOrRegisterBase(ctx, host, bot.Identity, bot.ID, orphan.ID)
		}
		code := "base_fork_failed"
		if agycopy.IsSQLite3Missing(err) {
			code = agycopy.SQLite3Missing
		}
		return start.AgyCopy{Code: code, Cause: err.Error()}
	}
	err = e.Store.Write(ctx, func(q db.CoreConn) error {
		return agycopy.RecordCopy(ctx, q, id, bot.ID, host, bot.Identity, "run", &runID)
	})
	if err != nil {
		e.AgyCopies.DiscardOrRegisterBase(ctx, host, bot.Identity, bot.ID, id)
	}
	return start.AgyCopy{SessionID: id, Err: err}
}
