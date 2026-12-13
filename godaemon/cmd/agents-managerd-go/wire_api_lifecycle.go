package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority/lpops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func (c *core) apiSendGate(names ...string) error {
	if c.lcSend.send == nil {
		return apiPortMissing("lcSend")
	}
	absent := c.lcSend.send.Missing()
	known := sendwire.FieldNames()
	for _, name := range names {
		if !slices.Contains(known, name) || slices.Contains(absent, name) {
			return apiPortMissing("lcSend.peers." + name)
		}
	}
	return nil
}

func (c *core) apiRunGate(names ...string) error {
	if c.lcRun.peers == nil || c.lcRun.stop == nil || c.lcRun.start == nil {
		return apiPortMissing("lcRun")
	}
	peers := reflect.ValueOf(c.lcRun.peers).Elem()
	for _, name := range names {
		if f := peers.FieldByName(name); !f.IsValid() || !apiPeerReady(f) {
			return apiPortMissing("lcRun.peers." + name)
		}
	}
	return nil
}

func (c *core) apiRunAuthGate() error {
	if c.lcRun.auth == nil || c.lcRun.auth.current() == nil {
		return apiPortMissing("lcRun.auth")
	}
	return nil
}

func (c *core) apiLauncherGate() error {
	src := c.lcRun.launcher
	switch {
	case src == nil:
		return apiPortMissing("lcRun.launcher")
	case src.Share == nil:
		return apiPortMissing("lcRun.launcher.Share")
	case src.Identities == nil:
		return apiPortMissing("lcRun.launcher.Identities")
	case src.Models == nil:
		return apiPortMissing("lcRun.launcher.Models")
	case src.StartupDigest == nil:
		return apiPortMissing("lcRun.launcher.StartupDigest")
	}
	return nil
}

func (c *core) apiBotStartGate() error {
	if err := c.apiSendGate(); err != nil {
		return err
	}
	if c.sup.w == nil || c.apibot.native == nil || c.hosts.cclass == nil {
		return apiPortMissing("bot_lifecycle")
	}
	return firstErr(
		func() error { return c.apiSendGate(c.lcSend.send.Missing()...) },
		c.apiRunAuthGate,
		func() error { return c.apiRunGate(schedulesStartPeers...) },
		c.apiLauncherGate,
		c.apiStatusGate,
	)
}

func apiPeerReady(f reflect.Value) bool {
	if f.Kind() != reflect.Func || f.IsNil() {
		return false
	}
	t := f.Type()
	if t.NumIn() != 0 || t.NumOut() != 1 || !nilable(t.Out(0).Kind()) {
		return true
	}
	out := f.Call(nil)[0]
	return !out.IsNil() && !isTypedNil(out)
}

func (c *core) apiStatusGate() error {
	if c.events.project == nil {
		return apiPortMissing("events.project")
	}
	return nil
}

func (c *core) apiBotKind(ctx context.Context, bot string) (string, bool, error) {
	var row *db.Bot
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		row, err = db.Fetch[db.Bot](ctx, q, bot)
		return err
	}); err != nil {
		return "", false, apiUpstream(err)
	}
	if row == nil {
		return "", false, nil
	}
	return row.Kind, true, nil
}

func apiUpstream(err error) error {
	var lc *ports.LcError
	if err == nil || errors.As(err, &lc) {
		return err
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func firstErr(errs ...func() error) error {
	for _, f := range errs {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

type apiStops struct{ c *core }

var (
	_ apicore.Stopper   = apiStops{}
	_ apicore.Abandoner = apiStops{}
)

func (a apiStops) gate(ctx context.Context, bot string, cli ...string) error {
	if err := firstErr(func() error { return a.c.apiRunGate("Messages") }, a.c.apiStatusGate); err != nil {
		return err
	}
	kind, found, err := a.c.apiBotKind(ctx, bot)
	if err != nil || !found {
		return err
	}
	if kinds.IsAPI(kind) {
		return a.c.apiRunGate("StopAPIBots")
	}
	need := append([]string{"AgyBusy", "RecordDelivery", "CancelAPIErrorNudge"}, cli...)
	switch kinds.Harness(kind) {
	case "claude":
		need = append(need, "TranscriptRoots")
	case "agy":
		need = append(need, "RestoreAgyEcho")
	case "codex":
		need = append(need, "CodexHistory")
	}
	return a.c.apiRunGate(need...)
}

func (a apiStops) StopBot(ctx context.Context, bot ports.BotID) (bool, error) {
	if err := a.gate(ctx, bot, "StopPreview", "Reconcile", "Queue"); err != nil {
		return false, err
	}
	ok, err := a.c.lcRun.stop.StopBot(ctx, bot)
	return ok, apiUpstream(err)
}

func (a apiStops) InterruptTurn(ctx context.Context, bot ports.BotID, expect *ports.TurnID) error {
	if err := a.gate(ctx, bot); err != nil {
		return err
	}
	return apiUpstream(a.c.lcRun.stop.InterruptTurn(ctx, bot, expect))
}

func (a apiStops) AbortTurns(ctx context.Context, bot ports.BotID, target *stop.AbortTarget) (stop.AbortResult, error) {
	if err := a.gate(ctx, bot); err != nil {
		return stop.AbortResult{}, err
	}
	out, err := a.c.lcRun.stop.AbortTurns(ctx, bot, target)
	return out, apiUpstream(err)
}

func (a apiStops) AbandonTurn(ctx context.Context, turn ports.TurnID) error {
	if err := firstErr(func() error { return a.c.apiRunGate("Messages", "AgyBusy") }, a.c.apiStatusGate); err != nil {
		return err
	}
	return apiUpstream(a.c.lcRun.stop.AbandonTurn(ctx, turn))
}

type apiWithdraws struct{ c *core }

var _ apicore.Withdrawer = apiWithdraws{}

func (a apiWithdraws) gate() error {
	return firstErr(func() error { return a.c.apiRunGate("Queue") }, func() error { return a.c.apiSendGate("Messages") })
}

func (a apiWithdraws) WithdrawTurn(ctx context.Context, turn ports.TurnID) (start.WithdrawnPrompt, error) {
	if err := a.gate(); err != nil {
		return start.WithdrawnPrompt{}, err
	}
	out, err := a.c.lcRun.start.WithdrawTurn(ctx, turn)
	return out, apiUpstream(err)
}

func (a apiWithdraws) WithdrawTurnBySender(ctx context.Context, turn ports.TurnID, sender string) error {
	if err := a.gate(); err != nil {
		return err
	}
	return apiUpstream(a.c.lcRun.start.WithdrawTurnBySender(ctx, turn, sender))
}

type apiQueued struct{ c *core }

var _ apicore.QueuedSender = apiQueued{}

func (a apiQueued) SendQueuedNow(ctx context.Context, bot ports.BotID, expectRun *ports.RunID) error {
	if err := a.c.apiSendGate(); err != nil {
		return err
	}
	err := apicore.QueuedNow{Queue: a.c.lcSend.send.Queue, Panes: a.c.lcSend.send.Panes}.SendQueuedNow(ctx, bot, expectRun)
	var gone *queue.NotFoundError
	var clash *queue.ConflictError
	switch {
	case errors.As(err, &gone):
		return &ports.LcError{Kind: ports.LcNotFound, Message: gone.What}
	case errors.As(err, &clash):
		body := map[string]any{"run_id": clash.RunID}
		if clash.Reason != "run mismatch" {
			body["sent"] = false
		}
		return ports.NewLcConflict(clash.Reason, body)
	}
	return apiUpstream(err)
}

type apiPrompts struct{ c *core }

var (
	_ apicore.Prompter         = apiPrompts{}
	_ apicore.StartingPrompter = apiPrompts{}
	_ apicore.DraftSubmitter   = apiPrompts{}
	_ apicore.QueuedTurnSender = apiPrompts{}
)

type promptShape struct {
	attachments, reply, sendNow, queueIfBusy bool
}

func deliveryNeeds(kind string) []string {
	need := []string{"ResumeGate", "Stop", "Messages", "ArmStall", "ArmProgress", "HasHookActivity", "ClearComposerWarning", "DangerousRmNotify", "RunIfCurrent"}
	switch kinds.Harness(kind) {
	case "claude":
		need = append(need, "LocalTranscriptAllowed")
	case "codex":
		need = append(need, "CodexHistory", "CodexHome", "CodexNotices", "ObserveCodexScreen")
	case "agy":
		need = append(need, "LocalTranscriptAllowed", "AgyBusy", "AgyDialog", "AgyImagesBegin", "AgyLastWrite", "CollectHooks")
	case "grok":
		need = append(need, "GrokPretrust")
	}
	return need
}

func (a apiPrompts) gate(ctx context.Context, bot string, s promptShape) error {
	if err := a.c.apiSendGate(); err != nil {
		return err
	}
	kind, found, err := a.c.apiBotKind(ctx, bot)
	if err != nil || !found {
		return err
	}
	if kinds.IsAPI(kind) {
		return a.c.apiSendGate("APINativePromptTTL", "IngestUserPrompt")
	}
	need := append(deliveryNeeds(kind), "IdleWakeLocked", "IngestUserPrompt")
	if s.attachments {
		need = append(need, "Attachments", "AttachTx")
	}
	if s.reply {
		need = append(need, "ReplyCompose")
	}
	if s.queueIfBusy {
		need = append(need, "OwnsBot", "RelayQueueDenial", "Quota.TryLimitHitForBot")
		if kinds.Harness(kind) == "claude" {
			need = append(need, "Observed")
		}
	}
	if s.sendNow {
		switch kind {
		case "codex":
			need = append(need, "CodexInstantInterrupt")
		case "agy":
			need = append(need, "AgySendNowSteer")
		}
	}
	return firstErr(
		func() error { return a.c.apiSendGate(need...) },
		func() error { return a.c.apiRunGate("Messages", "AgyBusy", "RecordDelivery", "Idle") },
		a.c.apiStatusGate,
	)
}

func (a apiPrompts) PromptFromAPI(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	if err := a.gate(ctx, bot, promptShape{attachments: len(attachments) > 0, reply: relay.ReplyJSON != nil, sendNow: sendNow}); err != nil {
		return ports.PromptOut{}, err
	}
	out, err := a.c.lcSend.send.Orchestrator.PromptFromAPI(ctx, bot, text, crid, attachments, relay, sendNow, clearDraft)
	return out, apiUpstream(err)
}

func (a apiPrompts) PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	if err := a.gate(ctx, bot, promptShape{attachments: len(attachments) > 0, reply: relay.ReplyJSON != nil, sendNow: sendNow, queueIfBusy: true}); err != nil {
		return ports.PromptOut{}, err
	}
	out, err := a.c.lcSend.send.Orchestrator.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, attachments, relay, sendNow, clearDraft)
	return out, apiUpstream(err)
}

func (a apiPrompts) SendQueuedTurnNow(ctx context.Context, turn ports.TurnID, expectRun string) (ports.PromptOut, error) {
	var bot string
	if err := a.c.store.Read(func(q db.CoreConn) (err error) {
		_, bot, err = db.TurnWithOwner(ctx, q, turn)
		return err
	}); err != nil {
		return ports.PromptOut{}, apiUpstream(err)
	}
	if err := a.gate(ctx, bot, promptShape{attachments: true, reply: true, sendNow: true, queueIfBusy: true}); err != nil {
		return ports.PromptOut{}, err
	}
	out, err := a.c.lcSend.send.Orchestrator.SendQueuedTurnNow(ctx, turn, expectRun)
	return out, apiUpstream(err)
}

func (a apiPrompts) PromptStartingOrQueue(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, queueIfBusy bool) (ports.PromptOut, error) {
	if err := a.startingGate(ctx, bot, promptShape{attachments: len(attachments) > 0, reply: relay.ReplyJSON != nil, queueIfBusy: queueIfBusy}); err != nil {
		return ports.PromptOut{}, err
	}
	src := start.Relay{From: relay.From, Unverified: relay.Unverified, Daemon: relay.Daemon, Auth: relay.Auth, ReplyJSON: relay.ReplyJSON, QueueClass: relay.QueueClass}
	out, err := a.c.lcRun.start.PromptStartingOrQueue(ctx, bot, text, crid, attachments, src, queueIfBusy)
	return out, apiUpstream(err)
}

func (a apiPrompts) startingGate(ctx context.Context, bot string, s promptShape) error {
	if err := a.c.apiRunGate(); err != nil {
		return err
	}
	kind, found, err := a.c.apiBotKind(ctx, bot)
	if err != nil {
		return err
	}
	if found && kinds.IsAPI(kind) {
		return nil
	}
	if err := a.gate(ctx, bot, s); err != nil {
		return err
	}
	need := []string{"Messages", "Queue", "Prompt", "Prompts", "Nudger", "WatchPane", "StartHerdr", "StartForkSources", "StartNamingPolicy", "StartIdentities", "StartLauncher",
		"StartFlags", "StartTranscripts", "StartEffects", "StartChildOps", "StartChildSafety", "StartSends", "StartPreflight"}
	if s.reply {
		need = append(need, "ComposeReply")
	}
	return firstErr(a.c.apiRunAuthGate, func() error { return a.c.apiRunGate(need...) }, a.c.apiLauncherGate)
}

func (a apiPrompts) SubmitComposerDraft(ctx context.Context, bot, expectDraft, crid string) (ports.PromptOut, error) {
	if err := a.gate(ctx, bot, promptShape{}); err != nil {
		return ports.PromptOut{}, err
	}
	out, err := a.c.lcSend.send.DraftSubmit.Submit(ctx, bot, expectDraft, crid)
	return out, apiUpstream(err)
}

type apiKeys struct{ c *core }

var (
	_ apicore.Typist    = apiKeys{}
	_ apicore.Compactor = apiKeys{}
	_ apicore.BotLogin  = apiKeys{}
)

func (a apiKeys) SendKeys(ctx context.Context, bot string, keys []string, expectRunID *string) error {
	if err := a.c.apiSendGate(); err != nil {
		return err
	}
	return apiUpstream(a.c.lcSend.send.Slash.SendKeys(ctx, bot, keys, expectRunID))
}

func (a apiKeys) SendTextRecorded(ctx context.Context, bot, text string, enter bool, expectRunID *string, record bool) (*db.Message, error) {
	var need []string
	if record && strings.TrimSpace(text) != "" {
		need = append(need, "Messages")
	}
	if err := a.c.apiSendGate(need...); err != nil {
		return nil, err
	}
	m, err := a.c.lcSend.send.Slash.SendTextRecorded(ctx, bot, text, enter, expectRunID, record)
	return m, apiUpstream(err)
}

func (a apiKeys) Compact(ctx context.Context, bot string, expectedRunID *string) (prompt.LoginOut, error) {
	if err := a.c.apiSendGate(); err != nil {
		return prompt.LoginOut{}, err
	}
	kind, _, err := a.c.apiBotKind(ctx, bot)
	if err != nil {
		return prompt.LoginOut{}, err
	}
	var need []string
	switch {
	case kinds.IsAPI(kind):
		need = []string{"APINativePrompt"}
	case kind == "codex":
		need = []string{"Messages", "ArmProgress"}
	case kind == "agy":
		need = []string{"AgyDialog"}
	}
	if err := a.c.apiSendGate(need...); err != nil {
		return prompt.LoginOut{}, err
	}
	out, err := a.c.lcSend.send.Slash.Compact(ctx, bot, expectedRunID)
	return out, apiUpstream(err)
}

func (a apiKeys) Login(ctx context.Context, bot string) (prompt.LoginOut, error) {
	if err := a.c.apiSendGate(); err != nil {
		return prompt.LoginOut{}, err
	}
	out, err := a.c.lcSend.send.Slash.Login(ctx, bot)
	return out, apiUpstream(err)
}

type apiKeepWarm struct{ c *core }

var _ apicore.KeepWarmSkipper = apiKeepWarm{}

func (a apiKeepWarm) SkipRoute(ctx context.Context, bot string, skip bool) (bool, error) {
	if a.c.lcTurn.keepWarm == nil {
		return false, apiPortMissing("keep_warm")
	}
	if err := a.c.apiStatusGate(); err != nil {
		return false, err
	}
	return a.c.lcTurn.keepWarm.SkipRoute(ctx, bot, skip)
}

type apiLowPriority struct{ c *core }

var _ apicore.LowPriorityPress = apiLowPriority{}

func (a apiLowPriority) Press(ctx context.Context, bot db.Bot) (lowpriority.Action, string, error) {
	var none lowpriority.Action
	if err := a.c.apiSendGate("Quota.TryLimitHitForBot"); err != nil {
		return none, "", err
	}
	ops, err := lpops.New(lpops.Deps{
		Store: a.c.store, Limits: apiLimitHits(a), Sender: a.c.lcSend.send.Slash, Runs: apiPromptRuns(a),
		Clock: a.c.rt.Clock, Spawn: a.c.rt.BgTasks,
	})
	if err != nil {
		return none, "", apiPortMissing("low priority")
	}
	action, run, err := ops.Press(ctx, bot)
	return action, run, apiUpstream(err)
}

type apiLimitHits struct{ c *core }

func (a apiLimitHits) TryLimitHitForBot(ctx context.Context, bot db.Bot) (*quota.LimitHit, error) {
	if try := a.c.lcSend.peers.Quota.TryLimitHitForBot; try != nil {
		return try(ctx, bot)
	}
	return nil, apiPortMissing("lcSend.peers.Quota.TryLimitHitForBot")
}

type apiPromptRuns struct{ c *core }

func (a apiPromptRuns) ClientForRun(ctx context.Context, run db.Run) (prompt.Client, error) {
	got, err := a.c.lcSend.send.Panes.ClientForRun(ctx, run)
	if err != nil {
		return nil, err
	}
	client, ok := got.(prompt.Client)
	if !ok {
		return nil, apiPortMissing("lcSend.Panes")
	}
	return client, nil
}

func (a apiPromptRuns) PaneTargetStale(ctx context.Context, client prompt.Client, run db.Run) bool {
	_, err := a.c.lcSend.send.Panes.ExecutionTarget(ctx, client, run, db.Bot{})
	return err != nil
}

type apiPane struct {
	herdr   ports.HerdrPort
	fence   ports.HostFence
	session ports.SessionID
}

func (c *core) apiPaneForRun(ctx context.Context, run db.Run) (apiPane, bool) {
	hosts := c.rt.HostRuntime
	if hosts == nil || c.rt.HerdrPort == nil {
		return apiPane{}, false
	}
	var to *string
	var host string
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		if to, err = db.BotHandedOffTo(ctx, q, run.BotID); err != nil || to != nil {
			return err
		}
		host, err = db.BotHost(ctx, q, run.BotID)
		return err
	}); err != nil || to != nil {
		return apiPane{}, false
	}
	fence, err := hosts.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return apiPane{}, false
	}
	session := run.HerdrSession
	if session == nil || *session == "" {
		if session, err = hosts.SessionForBot(ctx, run.BotID, host); err != nil || session == nil {
			return apiPane{}, false
		}
	}
	return apiPane{herdr: c.rt.HerdrPort, fence: *fence, session: *session}, true
}

type apiDraftPane struct{ apiPane }

var _ composerdraft.Pane = apiDraftPane{}

func (p apiDraftPane) ReadSnapshot(ctx context.Context, pane, source string, lines uint32) (composerdraft.Read, error) {
	r, err := p.herdr.PaneReadANSI(ctx, p.fence, p.session, pane, ports.PaneReadSource(source), lines)
	if composer.AnsiUnsupported(err) {
		r, err = p.herdr.PaneRead(ctx, p.fence, p.session, pane, ports.PaneReadSource(source), lines)
	}
	if err != nil {
		return composerdraft.Read{}, err
	}
	return composerdraft.Read{PaneID: r.PaneID, Source: r.Source, Format: r.Format, Text: r.Text, Revision: r.Revision, Truncated: r.Truncated}, nil
}

func (p apiDraftPane) SendKeys(ctx context.Context, pane string, keys []string) error {
	return p.herdr.PaneSendKeys(ctx, p.fence, p.session, pane, keys)
}

func (p apiDraftPane) PaneSize(ctx context.Context, pane string) (uint32, bool, error) {
	size, ok, err := p.herdr.PaneSize(ctx, p.fence, p.session, pane)
	return size.Cols, ok, err
}

type apiDrafts struct{ c *core }

var _ apicore.DraftReader = apiDrafts{}

func (a apiDrafts) ComposerDraft(ctx context.Context, botID string) (map[string]any, error) {
	if err := a.c.apiSendGate(); err != nil {
		return nil, err
	}
	var run *db.Run
	var bot *db.Bot
	if err := a.c.store.Read(func(q db.CoreConn) (err error) {
		if run, err = db.ActiveRun(ctx, q, botID); err != nil || run == nil {
			return err
		}
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	}); err != nil {
		return nil, apiUpstream(err)
	}
	if run == nil {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "run"}
	}
	if bot == nil {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	}
	if bot.Kind == "agy" {
		if err := a.c.apiSendGate("AgyDialog"); err != nil {
			return nil, err
		}
	}
	pane, ok := a.c.apiPaneForRun(ctx, *run)
	if !ok {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "no Herdr session is available for run `" + run.ID + "`"}
	}
	out, err := a.c.lcSend.send.Draft.Snapshot(ctx, apiDraftPane{pane}, *run, *bot)
	return out, apiUpstream(err)
}

type apiTerminals struct{ c *core }

var _ apicore.TerminalSource = apiTerminals{}

func (a apiTerminals) ClientForRun(ctx context.Context, run db.Run) (apicore.TerminalClient, bool) {
	pane, ok := a.c.apiPaneForRun(ctx, run)
	if !ok {
		return nil, false
	}
	return apiTerminal{apiPane: pane, ctx: ctx}, true
}

type apiTerminal struct {
	apiPane
	ctx context.Context
}

func terminalRead(r ports.HerdrPaneRead, err error) (herdr.PaneRead, error) {
	if err != nil {
		return herdr.PaneRead{}, err
	}
	return herdr.PaneRead{PaneID: r.PaneID, Source: r.Source, Format: r.Format, Text: r.Text, Revision: r.Revision, Truncated: r.Truncated}, nil
}

func (t apiTerminal) PaneRead(pane, source string, lines uint32) (herdr.PaneRead, error) {
	return terminalRead(t.herdr.PaneRead(t.ctx, t.fence, t.session, pane, ports.PaneReadSource(source), lines))
}

func (t apiTerminal) PaneReadANSI(pane, source string, lines uint32) (herdr.PaneRead, error) {
	return terminalRead(t.herdr.PaneReadANSI(t.ctx, t.fence, t.session, pane, ports.PaneReadSource(source), lines))
}

func (t apiTerminal) PaneSize(pane string) (herdr.LayoutPane, bool, error) {
	size, ok, err := t.herdr.PaneSize(t.ctx, t.fence, t.session, pane)
	return herdr.LayoutPane{PaneID: size.PaneID, Width: size.Cols, Height: size.Rows}, ok, err
}
