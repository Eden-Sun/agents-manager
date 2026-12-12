package bgstuck

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	Poll       = 60 * time.Second
	noticeFrom = "daemon"
	noticeText = "[daemon 通知，不是新請求] 你有 %d 個背景工作已持續超過 60 分鐘。請確認還需不需要：不需要就停掉（Claude 用 TaskStop；其他 CLI 用自己記下的 PID kill）；要長駐的請改放 herdr shell pane。AG Man 不會替你停，這一段只提醒這一次。"
	noticeCRID = "bg-stuck:%s:%d"
)

type Reader interface {
	Read(fn func(q db.CoreConn) error) error
}

type BotStatus interface {
	BotStatusChanged(ctx context.Context, bot ports.BotID) error
}

type Prompter interface {
	PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error)
}

type Deps struct {
	Clock    ports.Clock
	Counts   *lcaux.BackgroundCounts
	Store    Reader
	Status   BotStatus
	Prompter Prompter
}

type Notifier struct {
	d Deps
}

func New(d Deps) *Notifier {
	return &Notifier{d: d}
}

func (n *Notifier) Run(ctx context.Context) {
	for {
		if n.d.Clock.Sleep(ctx, Poll) != nil {
			return
		}
		n.NotifyDue(ctx)
	}
}

func (n *Notifier) NotifyDue(ctx context.Context) {
	for _, job := range n.d.Counts.TakeNewlyStuckNow() {
		var run *db.Run
		err := n.d.Store.Read(func(q db.CoreConn) (err error) {
			run, err = db.Fetch[db.Run](ctx, q, job.RunID)
			return err
		})
		if err != nil {
			slog.Warn("background stuck notice: run lookup failed", "error", err, "run", job.RunID)
			continue
		}
		if run == nil {
			continue
		}
		slog.Info("background work stuck over 1h; notifying bot", "run", job.RunID, "bot", run.BotID, "n", job.Count, "since", job.Since)
		if err := n.d.Status.BotStatusChanged(ctx, run.BotID); err != nil {
			slog.Warn("bot_status not emitted", "bot", run.BotID, "error", err)
		}
		from := noticeFrom
		text := fmt.Sprintf(noticeText, job.Count)
		crid := fmt.Sprintf(noticeCRID, job.RunID, job.Since)
		if _, err := n.d.Prompter.PromptFromAPIQueueIfBusy(ctx, run.BotID, text, crid, nil, prompt.DaemonNoticeRelay(&from), false, nil); err != nil {
			slog.Warn("background stuck notice: queue failed", "error", err, "run", job.RunID, "bot", run.BotID)
		}
	}
}
