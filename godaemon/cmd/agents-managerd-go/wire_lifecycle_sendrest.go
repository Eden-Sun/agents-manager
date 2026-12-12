package main

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexnotice"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumegate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/composerwatch"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/sessionpause"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

func (c *core) bindSendRest() error {
	p, in, io := &c.lcSend.peers, &c.events.in, liveIO{c}
	emit := func(ctx context.Context, kind string, payload map[string]any) { c.runnerEmit(ctx, kind, payload) }

	gate, err := resumegate.New(resumegate.Deps{Store: c.store, Clock: c.rt.Clock, Messages: c.lcPoll.messages})
	if err != nil {
		return err
	}
	p.ResumeGate = gate.Check

	files := sendAttachments{s: runwire.StartingSends{Store: c.store}, store: c.store}
	p.Attachments, p.AttachTx = files, files

	p.AgyDialog = func(screen string) (string, string, bool) {
		d, ok := agyscreen.BlockingDialog(screen)
		if !ok {
			return "", "", false
		}
		return d.Reason(), d.Label(), true
	}

	notices, err := codexnotice.New(codexnotice.Deps{
		Store: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks, Lifetime: c.lifetime(),
		Insert: c.lcPoll.messages.Insert, Emit: emit, ObserveCodex: p.ObserveCodexScreen, Capture: pollEffects{c}.CaptureUsageNotices,
	})
	if err != nil {
		return err
	}
	p.CodexNotices, in.CodexNotice = notices, notices
	c.lcRun.peers.ScheduleCodexNoticeCapture = notices.ScheduleCodexNoticeCapture

	drafts, err := composerwatch.New(composerwatch.Deps{
		Store: c.store, Clock: c.rt.Clock, Tasks: c.rt.BgTasks, Lifetime: c.lifetime(),
		Pane: func(ctx context.Context, run db.Run) (composerdraft.Pane, bool) {
			pane, ok := c.apiPaneForRun(ctx, run)
			return apiDraftPane{pane}, ok
		},
		Snapshot: c.lcSend.send.Draft.Snapshot, Emit: emit,
	})
	if err != nil {
		return err
	}
	in.Composer = drafts

	paused, err := sessionpause.New(sessionpause.Deps{
		Store: c.store, Clock: c.rt.Clock, Tasks: c.rt.BgTasks, Lifetime: c.lifetime(), Marks: c.lcObs.paused,
		ReadVisible:          io.ReadVisible,
		ToolConfirmation:     func(run ports.RunID) bool { return p.AgyBusy != nil && p.AgyBusy.ToolConfirmationPending(run) },
		EmitBotStatus:        io.emitStatus,
		FlushQueued:          c.lcSend.send.Queue.ScheduleFlushQueued,
		ComposerIdle:         drafts.OnIdle,
		CloseAfterMenuClosed: c.lcPoll.stuck.CloseAfterSessionPaused,
	})
	if err != nil {
		return err
	}
	in.SessionPause = paused

	auth, err := agyauth.New(agyauth.Deps{
		Agy:             func() *rq.AgyDeps { return c.run.agy },
		BillingIdentity: supervisorQuota{c: c}.BillingIdentity,
		Identity:        pendingIdentities{c}.ForHost,
		Emit:            emit,
		Push:            turnAuthPush{c}.SpawnAuthPush,
	})
	if err != nil {
		return err
	}
	c.lcTurn.in.AgyAuth = auth

	c.schedules.peers.AgySessions = scheduleAgySessions{c}
	return nil
}

type sendAttachments struct {
	s     runwire.StartingSends
	store *db.CoreStore
}

var (
	_ prompt.Attachments = sendAttachments{}
	_ prompt.AttachTx    = sendAttachments{}
)

func startAttachments(files []prompt.Attachment) []start.Attachment {
	out := make([]start.Attachment, len(files))
	for i, f := range files {
		out[i] = start.Attachment(f)
	}
	return out
}

func (a sendAttachments) Resolve(ctx context.Context, bot ports.BotID, ids []string) ([]prompt.Attachment, error) {
	files, err := a.s.ResolveAttachments(ctx, bot, ids)
	if err != nil {
		return nil, err
	}
	out := make([]prompt.Attachment, len(files))
	for i, f := range files {
		out[i] = prompt.Attachment(f)
	}
	return out, nil
}

func (a sendAttachments) Bind(ctx context.Context, msgID string, files []prompt.Attachment) error {
	if len(files) == 0 {
		return nil
	}
	return a.store.Write(ctx, func(q db.CoreConn) error { return a.BindTx(ctx, q, msgID, files) })
}

func (a sendAttachments) BindTx(ctx context.Context, q db.CoreConn, msgID string, files []prompt.Attachment) error {
	return a.s.BindAttachmentsTx(ctx, q, msgID, startAttachments(files))
}

func (a sendAttachments) DeliverText(text string, files []prompt.Attachment) string {
	return a.s.DeliverText(text, startAttachments(files))
}

type scheduleAgySessions struct{ c *core }

var _ schedules.AgySessions = scheduleAgySessions{}

func (s scheduleAgySessions) BindAgySession(ctx context.Context, run db.Run, host string) error {
	rt, err := s.c.lcObs.hooks.runtime()
	if err != nil {
		return err
	}
	bot, err := s.c.pollBot(ctx, run.BotID)
	if err != nil {
		return err
	}
	if bot == nil {
		return fmt.Errorf("bot `%s` is gone", run.BotID)
	}
	b, r := pollBotRow(*bot), pollRunRow(run)
	site, ok, err := rt.transcript.H.SiteFor(ctx, b, r)
	if err != nil || !ok {
		return err
	}
	if site.Host != host {
		return fmt.Errorf("bot `%s` moved from `%s` to `%s`", run.BotID, host, site.Host)
	}
	_, _, _, err = rt.transcript.LoadAgy(ctx, b, r, site)
	return err
}
