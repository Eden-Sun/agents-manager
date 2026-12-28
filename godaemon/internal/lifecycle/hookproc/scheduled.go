package hookproc

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func (p *Processor) scheduledRow(ctx context.Context, e *event) (transcriptread.ScheduledRow, bool) {
	promptID := nonEmpty(e.body.Payload, "prompt_id")
	path, _ := str(e.body.Payload, "transcript_path")
	if promptID == nil || path == "" || e.conv == "" || !p.Host.LocalTranscriptAllowed(ctx, e.bot, path) {
		return transcriptread.ScheduledRow{}, false
	}
	tail, ok := transcriptread.ReadTail(ctx, p.Files, path, transcriptTail)
	if !ok {
		return transcriptread.ScheduledRow{}, false
	}
	return transcriptread.ScheduledByPromptID(tail, *promptID)
}

func (p *Processor) markScheduledEcho(ctx context.Context, e *event) {
	row, ok := p.scheduledRow(ctx, e)
	if !ok {
		return
	}
	var marked []db.Message
	if err := p.write(ctx, func(q db.CoreConn) (err error) {
		marked, err = turnclose.MarkScheduled(ctx, q, e.conv, []transcriptread.ScheduledRow{row})
		return err
	}); err != nil {
		slog.Warn("could not mark the echo of a scheduled prompt", "bot", e.bot.ID, "error", err)
		return
	}
	for _, m := range marked {
		p.Host.EmitMessageAdded(ctx, ports.BotID(e.bot.ID), m)
	}
}
