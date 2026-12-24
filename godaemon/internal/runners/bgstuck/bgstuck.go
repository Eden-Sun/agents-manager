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
	LoopName = "background-stuck"
	Poll     = 60 * time.Second
)

type Jobs interface {
	TakeNewlyStuckNow() []lcaux.StuckJob
	ReturnStuck(job lcaux.StuckJob)
}

type Prompter interface {
	PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error)
}

type StatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

type Deps struct {
	Store  *db.CoreStore
	Jobs   Jobs
	Status StatusEmitter
	Prompt Prompter
	Clock  ports.Clock
}

func Text(n uint32) string {
	return fmt.Sprintf("[daemon 通知，不是新請求] 你有 %d 個背景工作已持續超過 60 分鐘。請確認還需不需要：不需要就停掉（Claude 用 TaskStop；其他 CLI 用自己記下的 PID kill）；要長駐的請改放 herdr shell pane。AG Man 不會替你停，這一段只提醒這一次。", n)
}

func ClientRequestID(runID string, since int64) string {
	return fmt.Sprintf("bg-stuck:%s:%d", runID, since)
}

func Run(ctx context.Context, d Deps) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.Clock.After(Poll):
		}
		NotifyDue(ctx, d)
	}
}

func NotifyDue(ctx context.Context, d Deps) {
	from := "daemon"
	for _, job := range d.Jobs.TakeNewlyStuckNow() {
		var run *db.Run
		err := d.Store.Read(func(q db.CoreConn) error {
			var err error
			run, err = db.Fetch[db.Run](ctx, q, job.RunID)
			return err
		})
		if err != nil {
			slog.Warn("background stuck notice: run lookup failed", "run", job.RunID, "error", err)
			continue
		}
		if run == nil {
			continue
		}
		slog.Info("background work stuck over 1h; notifying bot", "run", job.RunID, "bot", run.BotID, "n", job.Count, "since", job.Since)
		d.Status.EmitBotStatus(ctx, run.BotID)
		if _, err := d.Prompt.PromptFromAPIQueueIfBusy(ctx, run.BotID, Text(job.Count), ClientRequestID(job.RunID, job.Since), nil, prompt.DaemonNoticeRelay(&from), false, nil); err != nil {
			slog.Warn("background stuck notice: queue failed", "run", job.RunID, "bot", run.BotID, "error", err)
			d.Jobs.ReturnStuck(job)
		}
	}
}
