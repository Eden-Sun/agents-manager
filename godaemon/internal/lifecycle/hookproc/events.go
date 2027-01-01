package hookproc

import (
	"context"
	"database/sql"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumecontext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
)

const (
	agyPermissionLabel = "agy 等待工具權限確認：到「終端」分頁回答"
	grokResumeLatest   = "-1"
)

var errRollback = errors.New("rollback")

func (p *Processor) confirmDeliveryByToolUse(ctx context.Context, run db.Run, at *string) error {
	when := db.Now()
	if at != nil {
		when = *at
	}
	var turn string
	var found bool
	if err := p.write(ctx, func(q db.CoreConn) error {
		var err error
		turn, found, err = scalar[string](ctx, q, "UPDATE turns SET delivery_verified = 1\n"+
			"          WHERE run_id = ? AND status = 'in_flight' AND delivery = 'ok' AND delivery_verified = 0\n"+
			"            AND delivered_at IS NOT NULL AND julianday(delivered_at) <= julianday(?)\n"+
			"          RETURNING id", run.ID, when)
		return err
	}); err != nil {
		return err
	}
	if found {
		p.Host.EmitTurn(ctx, ports.TurnID(turn))
	}
	return nil
}

func quotaLine(k hookrecv.HookKind) (string, bool) {
	if k.QuotaLine == nil || !classify.IsQuotaExhaustion(*k.QuotaLine) {
		return "", false
	}
	return *k.QuotaLine, true
}

func limitLine(e *event) (string, bool) {
	if e.provider != muse.Kind {
		return quotaLine(e.kind)
	}
	candidates := []string{deref(e.kind.Detail)}
	for _, key := range []string{"last_assistant_message", "lastAssistantMessage", "error_details", "errorDetails"} {
		if v, ok := str(e.body.Payload, key); ok {
			candidates = append(candidates, v)
		}
	}
	if d := hookrecv.FailureDetail(e.body.Payload); d != nil {
		candidates = append(candidates, *d)
	}
	for _, text := range candidates {
		if _, ok := classify.MuseQuotaRefusal(text); ok {
			return strings.TrimSpace(text), true
		}
	}
	return "", false
}

func (p *Processor) recordLimitHitOnly(ctx context.Context, e *event) error {
	if e.kind.Type != hookrecv.TurnFailed || e.kind.Reason == hookrecv.FailureInterrupted || e.run == nil {
		return nil
	}
	if e.bot.Model != nil && muse.IsMetaClaudeBot(e.bot.Kind, *e.bot.Model) {
		return nil
	}
	line, ok := limitLine(e)
	if !ok || p.hostMoved(ctx, e.bot, e.run.ID) {
		return nil
	}
	owner, err := p.classifyOwner(ctx, e.bot.ID, *e.run, e.body)
	if err != nil {
		return err
	}
	if _, ok := owner.Admit(e.run.ID); !ok {
		return nil
	}
	seen, err := p.seenTurn(ctx, e.bot.ID, e.kind.SessionID, e.kind.TurnID)
	if err != nil || seen != "" {
		return err
	}
	return p.markLimitHit(ctx, e.bot, line)
}

func (p *Processor) dispatch(ctx context.Context, e *event, eventID *string) (string, error) {
	switch e.kind.Type {
	case hookrecv.UserInterrupt:
		return p.userInterrupt(ctx, e)
	case hookrecv.TurnFailed:
		return p.turnFailed(ctx, e)
	case hookrecv.StatusLine:
		if e.provider == "agy" {
			return "", p.agyStatusline(ctx, e)
		}
		return "", p.statusline(ctx, e)
	case hookrecv.CompactStarting, hookrecv.CompactEnding:
		p.compactMark(ctx, e)
		return "", nil
	case hookrecv.SubagentEvent:
		return "", p.subagent(ctx, e)
	case hookrecv.SpawnHint:
		for _, pane := range e.kind.PaneIDs {
			if err := p.spawn.Record(ctx, ports.BotID(e.bot.ID), pane); err != nil {
				return "", err
			}
		}
		p.reconcileAfterSpawnHint(ctx, e.bot.ID)
		return "", nil
	case hookrecv.AskAnswered:
		_, err := lcaux.RecordAskInFlight(ctx, p.DB, p.Sink, p.Clock, e.bot.ID, e.conv, []lcaux.AskRecord{*e.kind.Ask})
		return "", err
	case hookrecv.RelayAnnounce:
		return "", p.relayAnnounce(ctx, e)
	case hookrecv.SpawnClaim:
		if err := p.spawn.ClaimForRun(ctx, ports.BotID(e.bot.ID), ports.RunID(e.kind.ParentRunID), e.kind.PaneID); err != nil {
			if !errors.Is(err, spawnhints.ErrPaneHeld) {
				return "", err
			}
			slog.Warn("spawn claim refused; the pane is held by another live bot", "bot", e.bot.Name, "pane", e.kind.PaneID)
			return "", nil
		}
		p.reconcileAfterSpawnHint(ctx, e.bot.ID)
		return "", nil
	case hookrecv.ClaimCollisionCheck:
		k := e.kind
		return "", p.Host.CheckClaimCollision(ctx, ClaimAsk{ProjectID: e.bot.ProjectID, Caller: ports.BotID(e.bot.ID),
			Issue: k.Issue, Title: k.Title, Child: k.Child, ChildBotID: k.ChildBotID, ClaimID: k.ClaimID, Branch: k.Branch})
	case hookrecv.Identity:
		return "", p.identity(ctx, e)
	case hookrecv.Ignore:
		return "", p.ignored(ctx, e, eventID)
	case hookrecv.TurnComplete:
		return p.turnComplete(ctx, e, eventID)
	}
	return "", nil
}

func (p *Processor) reconcileAfterSpawnHint(ctx context.Context, bot string) {
	host, err := p.botHost(ctx, bot)
	if err != nil {
		slog.Debug("spawn hint: cannot read the bot's host; adoption waits for the next pass", "bot", bot, "error", err)
		return
	}
	p.Host.ScheduleDeferredPass(host)
}

func (p *Processor) userInterrupt(ctx context.Context, e *event) (string, error) {
	if e.run == nil {
		return "", nil
	}
	if e.run.NativeSessionID != nil && e.kind.SessionID != nil && *e.run.NativeSessionID != *e.kind.SessionID {
		return "", nil
	}
	turn, err := p.inFlight(ctx, e.run.ID)
	if err != nil || turn == nil {
		return "", err
	}
	var remembered *string
	if prompt, ok := p.Interrupts.PromptOfTurn(ports.BotID(e.bot.ID), ports.RunID(e.run.ID), ports.TurnID(turn.ID)); ok {
		remembered = &prompt
	}
	if !hookrecv.InterruptTargetsTurn(e.kind.PromptID, remembered) {
		return "", nil
	}
	fromUser := e.kind.Source != nil && *e.kind.Source == "user"
	if err := p.Interrupts.TerminalInterruptedLocked(ctx, e.bot, *e.run, *turn, fromUser); err != nil {
		return "", err
	}
	p.Host.EmitTurn(ctx, ports.TurnID(turn.ID))
	return turn.ID, nil
}

func (p *Processor) vettedTranscript(ctx context.Context, bot db.Bot, path *string) *string {
	if path == nil || strings.TrimSpace(*path) == "" {
		return nil
	}
	if p.Host.TranscriptAllowed(ctx, bot, *path) {
		return path
	}
	slog.Warn("ignoring a hook transcript_path outside the bot's own transcript directory", "bot", bot.Name, "path", *path)
	return nil
}

func (p *Processor) nativeEvidence(ctx context.Context, bot string, session, turn *string) (turnctl.NativeEvidence, error) {
	ev := turnctl.NativeEvidence{SessionID: session, TurnID: turn}
	if session == nil || turn == nil {
		return ev, nil
	}
	err := p.read(func(q db.CoreConn) error {
		_, taken, err := scalar[string](ctx, q, "SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n"+
			"              WHERE c.bot_id <> ? AND t.native_session_id = ? AND t.native_turn_id = ? LIMIT 1", bot, *session, *turn)
		if taken {
			slog.Warn("native turn id already belongs to another bot's turn; not recorded on this one", "bot", bot, "session", *session, "turn", *turn)
			ev.TurnID = nil
		}
		return err
	})
	return ev, err
}

func (p *Processor) turnFailed(ctx context.Context, e *event) (string, error) {
	k, bot := e.kind, ports.BotID(e.bot.ID)
	if k.Reason == hookrecv.FailureInterrupted {
		return "", p.Interrupts.SettleLocked(ctx, bot, stop.EvidenceEcho)
	}
	apiBot := e.bot.Kind == muse.Kind && e.bot.Model != nil && muse.IsAPIModel(*e.bot.Model)
	metaClaude := e.bot.Model != nil && muse.IsMetaClaudeBot(e.bot.Kind, *e.bot.Model)
	billing := false
	var museTexts []string
	if e.provider == muse.Kind {
		field := func(keys ...string) string {
			for _, key := range keys {
				if v, ok := str(e.body.Payload, key); ok {
					if t := strings.TrimSpace(v); t != "" {
						return t
					}
				}
			}
			return ""
		}
		detail := ""
		if d := hookrecv.FailureDetail(e.body.Payload); d != nil {
			detail = strings.TrimSpace(*d)
		}
		museTexts = []string{
			field("last_assistant_message", "lastAssistantMessage"),
			field("error_details", "errorDetails"),
			detail,
		}
		if apiBot {
			for _, text := range museTexts {
				if text != "" && muse.IsAPIBillingFailureLine(text) {
					billing = true
					break
				}
			}
			if !billing && muse.IsAPIBillingFailureLine(deref(k.Detail)) {
				billing = true
			}
		}
	}
	if metaClaude && !billing {
		if muse.IsAPIBillingFailureLine(deref(k.Detail)) {
			billing = true
		} else if d := hookrecv.FailureDetail(e.body.Payload); d != nil && muse.IsAPIBillingFailureLine(*d) {
			billing = true
		}
	}
	if k.Reason == hookrecv.FailureAuth && e.admitted != nil {
		flagLogin := (e.provider == "claude" || e.provider == "agy") && !metaClaude
		if e.provider == muse.Kind && !apiBot {
			for _, text := range museTexts {
				if text != "" && muse.IsAuthFailureLine(text) {
					flagLogin = true
					break
				}
			}
		}
		if flagLogin {
			if err := p.TurnClose.TurnCloseAuthFailure(ctx, bot, e.fence); err != nil {
				slog.Warn("could not flag the login of a bot after an auth failure", "bot", e.bot.Name, "error", err)
			}
		}
	}
	seen, err := p.seenTurn(ctx, e.bot.ID, k.SessionID, k.TurnID)
	if err != nil {
		return "", err
	}
	if e.admitted != nil && seen == "" && !apiBot && !metaClaude {
		if line, ok := limitLine(e); ok {
			if err := p.markLimitHit(ctx, e.bot, line); err != nil {
				return "", err
			}
		}
	}
	if e.run != nil {
		inFlight, err := p.inFlight(ctx, e.run.ID)
		if err != nil {
			return "", err
		}
		echo, err := p.Interrupts.SettleInterruptEchoLocked(ctx, bot, ports.RunID(e.run.ID), stop.FailureEvidence{
			SessionID: deref(k.SessionID), PromptID: deref(k.TurnID), StampedAt: parseTime(e.body.ReceivedAt),
		}, inFlight)
		if err != nil || echo {
			return "", err
		}
		transcript := p.vettedTranscript(ctx, e.bot, k.TranscriptPath)
		if _, err := p.exec(ctx, "UPDATE runs SET native_session_id = COALESCE(native_session_id, ?),\n"+
			"                     transcript_path = COALESCE(?, transcript_path) WHERE id = ?", k.SessionID, transcript, e.run.ID); err != nil {
			return "", err
		}
	}
	if seen != "" || e.run == nil || e.admitted == nil || e.agyOlder != nil {
		return "", nil
	}
	turn, err := p.inFlight(ctx, e.run.ID)
	if err != nil || turn == nil {
		return "", err
	}
	native, err := p.nativeEvidence(ctx, e.bot.ID, k.SessionID, k.TurnID)
	if err != nil {
		return "", err
	}
	reason := k.Reason
	if billing {
		reason = hookrecv.FailureAPI
	}
	detail := strings.TrimSpace(deref(k.Detail))
	note := "這一回合失敗收尾（" + reason.Label() + "）：agent 沒有給原因。"
	if detail != "" {
		note = "這一回合失敗收尾（" + reason.Label() + "）：" + detail
	}
	if billing {
		note = "這一回合失敗收尾（" + reason.Label() + "）：" + muse.APIBillingProblemMessage
		if detail != "" {
			note += "：" + detail
		}
	}
	var message db.Message
	err = p.write(ctx, func(q db.CoreConn) error {
		claimed, err := turnctl.FailWithNativeEvidence(ctx, q, turn.ID, *e.admitted, native)
		if err != nil {
			return err
		}
		if claimed.Kind != turnctl.Applied {
			return errRollback
		}
		message, err = messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: e.conv, TurnID: &turn.ID, Role: "system", Content: note, Source: "hook"})
		return err
	})
	if errors.Is(err, errRollback) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	p.Host.EmitMessageAdded(ctx, bot, message)
	p.Host.EmitTurn(ctx, ports.TurnID(turn.ID))
	apiLike := k.Reason == hookrecv.FailureAPI || k.Reason == hookrecv.FailureUnknown || k.Reason == hookrecv.FailureRateLimit
	if kinds.Harness(e.bot.Kind) == "claude" && apiLike && k.QuotaLine == nil && !billing {
		p.Host.AfterAPIStopFailure(bot, ports.RunID(e.run.ID))
	}
	return turn.ID, nil
}

func (p *Processor) agyStatusline(ctx context.Context, e *event) error {
	if e.run == nil {
		return nil
	}
	run, payload, bot := *e.run, e.body.Payload, ports.BotID(e.bot.ID)
	trimmed := func(a, b string) string {
		v, _ := str(payload, a, b)
		return strings.TrimSpace(v)
	}
	state := trimmed("agent_state", "agentState")
	subagentsRaw, _ := member(payload, "subagents")
	subagentWaiting := statusline.HasWaitingSubagent(subagentsRaw)
	confirm := statusline.ConfirmationPending(payload)
	reported := parseTime(e.body.ReceivedAt)
	applied, err := p.AgyBusy.ApplyStatusline(ctx, run, agybusy.Report{
		AgentState: state, TaskCount: asUint32(payload, "task_count", "taskCount"),
		PendingInputCount: asUint32(payload, "pending_input_count", "pendingInputCount"), ToolConfirmationPending: confirm, SubagentWaiting: subagentWaiting, ReportedAt: reported,
	})
	if err != nil || !applied {
		return err
	}
	emit := false
	if conv := trimmed("conversationId", "conversation_id"); conv != "" {
		n, err := p.exec(ctx, "UPDATE runs SET native_session_id = ? WHERE id = ? AND native_session_id IS NOT ?", conv, run.ID, conv)
		if err != nil {
			return err
		}
		emit = n > 0
	}
	runID := ports.RunID(run.ID)
	if confirm {
		if run.AgentStatus != "blocked" {
			if moved, err := p.casAgentStatus(ctx, run, run.AgentStatus, "blocked"); err == nil && moved {
				label := agyPermissionLabel
				p.Paused.RecordForced(runID, run.AgentStatus, &label)
				emit = true
			}
		}
	} else if prev, epoch, ok := p.Paused.Forced(runID); ok {
		if label := p.Paused.AgyLabel(runID); label != nil && *label == agyPermissionLabel {
			switch moved, err := p.casAgentStatus(ctx, run, "blocked", prev); {
			case err != nil:
			case moved:
				p.Paused.Retire(runID, epoch)
				emit = true
				p.Host.ScheduleFlushQueued(bot)
			default:
				p.Paused.Retire(runID, epoch)
			}
		}
	}
	model := run.RuntimeModel
	if model == nil {
		model = e.bot.Model
	}
	if rich, ok := statusline.StatusJSONFromStatusline(payload, run.StatusJSON, model, p.Host.AgyContextWindow(ctx)); ok {
		if pre, ok := p.AgyCompactions.PreCompactTokens(run.ID); ok {
			if held, stale := statusline.StaleHeldContext(rich, run.StatusJSON, pre); stale {
				rich = held
			} else {
				p.AgyCompactions.ForgetPreCompact(run.ID)
			}
		}
		inFlight, err := p.inFlight(ctx, run.ID)
		if err != nil {
			return err
		}
		rich = p.AgyBusy.StampReportedAt(runID, rich, run.StatusJSON, reported, inFlight != nil)
		if run.StatusJSON == nil || *run.StatusJSON != rich {
			p.CacheClock.OnStatusline(run.ID, run.StatusJSON, &rich, db.Now())
			if _, err := p.exec(ctx, "UPDATE runs SET status_json = ? WHERE id = ?", rich, run.ID); err != nil {
				return err
			}
			emit = true
		}
	}
	moved, err := p.adoptStatuslineModel(ctx, run, e.bot, payload)
	if err != nil {
		return err
	}
	emit = emit || moved
	p.Host.AdoptStatuslineModel(ctx, run, payload)
	if emit {
		p.emitStatus(ctx, e.bot.ID)
	}
	if state == "idle" && !confirm {
		p.Host.ScheduleFlushQueued(bot)
	}
	return nil
}

func (p *Processor) casAgentStatus(ctx context.Context, run db.Run, expected, next string) (bool, error) {
	n, err := p.exec(ctx, "UPDATE runs SET agent_status=? WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running') AND agent_status=?",
		next, run.ID, run.BotID, run.PaneID, expected)
	return n > 0, err
}

func same(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (p *Processor) statusline(ctx context.Context, e *event) error {
	host, err := p.botHost(ctx, e.bot.ID)
	if err != nil {
		return err
	}
	identity := p.Host.IdentityForRun(e.bot, e.run)
	if e.run != nil {
		run := *e.run
		text := nonEmpty(e.body.Payload, "status_line")
		var value any = e.body.Payload
		if payload, ok := value.(map[string]any); ok {
			object := make(map[string]any, len(payload))
			for k, v := range payload {
				if k != "status_line" && k != "status_line_pending" && k != "hook_event_name" {
					object[k] = v
				}
			}
			email, warning := hookrecv.ClaudeAccountFromTools(p.Host.HostTools(ctx), host, identity)
			if email != nil {
				object["account_email"] = *email
			}
			if warning != nil {
				object["account_warning"] = *warning
			}
			if e.provider == "claude" {
				resumecontext.RetainResumeCache(object, run.StatusJSON)
				resumecontext.RetainUntilUsage(object, run.StatusJSON)
			}
			value = object
		}
		var rich *string
		if s, err := serdejson.MarshalSortedString(value); err == nil {
			rich = &s
		}
		changed := !same(text, run.StatusLine) || !same(rich, run.StatusJSON)
		restored := resumecontext.IsRestored(run.StatusJSON) || resumecontext.IsRestored(rich)
		if !restored {
			p.CacheClock.OnStatuslineReceived(run.ID, db.Now())
		}
		if changed {
			if !restored {
				p.CacheClock.OnStatusline(run.ID, run.StatusJSON, rich, db.Now())
			}
			if _, err := p.exec(ctx, "UPDATE runs SET status_line = COALESCE(?, status_line), status_json = ? WHERE id = ?", text, rich, run.ID); err != nil {
				slog.Debug("could not store the status line", "run", run.ID, "error", err)
			}
			if e.provider == "claude" {
				if err := p.compaction.SettleFromStatusline(ctx, ports.BotID(e.bot.ID), run.StatusJSON, rich); err != nil {
					return err
				}
			}
			p.emitStatus(ctx, e.bot.ID)
		}
		if e.provider == "claude" {
			p.Host.AdoptStatuslineModel(ctx, run, e.body.Payload)
		}
	}
	if q := quota.QuotaFromStatusline(e.body.Payload, identity); q != nil && !(e.bot.Model != nil && muse.IsMetaClaudeBot(e.bot.Kind, *e.bot.Model)) {
		if key, err := p.Host.ResolveQuotaBase(ctx, host, "claude", identity); err != nil {
			slog.Debug("status line quota skipped", "bot", e.bot.ID, "error", err)
		} else {
			p.Host.SetQuota(ctx, host, key, *q)
		}
	}
	if session, ok := str(e.body.Payload, "session_id"); ok && e.run != nil && e.run.NativeSessionID == nil {
		if _, err := p.exec(ctx, "UPDATE runs SET native_session_id = COALESCE(native_session_id, ?) WHERE id = ?", session, e.run.ID); err != nil {
			slog.Debug("could not store the status line session", "run", e.run.ID, "error", err)
		}
	}
	return nil
}

var claudeRuntimeHooks = map[string]bool{
	"PreToolUse": true, "PostToolUse": true, "PostToolUseFailure": true,
	"PermissionRequest": true, "PermissionDenied": true, "Stop": true,
}

func (p *Processor) adoptHookModelInfo(ctx context.Context, e *event, hookName string) {
	if e.provider != "claude" || e.run == nil || !claudeRuntimeHooks[hookName] {
		return
	}
	if !blankOrAbsent(e.body.Payload, "agent_id") || !blankOrAbsent(e.body.Payload, "agent_type") {
		return
	}
	if e.kind.Model != nil {
		p.Host.AdoptStatuslineModel(ctx, *e.run, e.body.Payload)
	}
	if e.kind.ContextWindowSize == nil || resumecontext.IsRestored(e.run.StatusJSON) {
		return
	}
	object := map[string]any{}
	if e.run.StatusJSON != nil {
		if v, err := serdejson.DecodeAny(*e.run.StatusJSON); err == nil {
			if m, ok := v.(map[string]any); ok {
				object = m
			}
		}
	}
	cw, _ := object["context_window"].(map[string]any)
	if cw == nil {
		cw = map[string]any{}
	}
	cw["context_window_size"] = *e.kind.ContextWindowSize
	object["context_window"] = cw
	rich, err := serdejson.MarshalSortedString(object)
	if err != nil {
		return
	}
	if e.run.StatusJSON != nil && rich == *e.run.StatusJSON {
		return
	}
	if _, err := p.exec(ctx, "UPDATE runs SET status_json = ? WHERE id = ?", rich, e.run.ID); err != nil {
		slog.Debug("could not store the hook context window size", "run", e.run.ID, "error", err)
		return
	}
	p.emitStatus(ctx, e.bot.ID)
}

func (p *Processor) compactMark(ctx context.Context, e *event) {
	if e.kind.AgentID != nil || e.kind.AgentType != nil || e.run == nil {
		return
	}
	run := ports.RunID(e.run.ID)
	var changed bool
	if e.kind.Type == hookrecv.CompactStarting {
		changed = p.Compacting.Begin(run, p.Clock.Now())
	} else {
		changed = p.Compacting.End(run)
	}
	if changed {
		p.emitStatus(ctx, e.bot.ID)
	}
}

func (p *Processor) subagent(ctx context.Context, e *event) error {
	if e.run == nil {
		return nil
	}
	snapshot, err := serdejson.MarshalSortedString(map[string]any{
		"event": e.kind.Event, "agent_id": e.kind.AgentID, "agent_type": e.kind.AgentType,
		"transcript_path": e.kind.TranscriptPath, "at": db.Now(),
	})
	if err != nil {
		return err
	}
	_, err = p.exec(ctx, "UPDATE runs SET subagent_json = ? WHERE id = ?", snapshot, e.run.ID)
	return err
}

func (p *Processor) relayAnnounce(ctx context.Context, e *event) error {
	k := e.kind
	host, err := p.botHost(ctx, e.bot.ID)
	if err != nil {
		return err
	}
	sentAt := db.Now()
	if e.body.ReceivedAt != nil {
		sentAt = *e.body.ReceivedAt
	}
	var fromTurn *string
	var run *db.Run
	if err := p.read(func(q db.CoreConn) error {
		var err error
		if fromTurn, err = turnclose.SenderTurnAt(ctx, q, ports.BotID(e.bot.ID), sentAt); err != nil {
			return err
		}
		run, err = db.Fetch[db.Run](ctx, q, k.ToRunID)
		return err
	}); err != nil || run == nil {
		return err
	}
	if run.BotID != k.ToBotID || run.State != "running" {
		return nil
	}
	if to, err := p.botHost(ctx, k.ToBotID); err != nil || to != host {
		return err
	}
	recipient, err := p.bot(ctx, k.ToBotID)
	if err != nil || recipient == nil {
		return err
	}
	var handedOff sql.NullString
	if err := p.read(func(q db.CoreConn) error {
		v, found, err := scalar[sql.NullString](ctx, q, "SELECT handed_off_to FROM projects WHERE id=?", recipient.ProjectID)
		if err == nil && !found {
			err = sql.ErrNoRows
		}
		handedOff = v
		return err
	}); err != nil {
		return err
	}
	if recipient.DeletedAt != nil || handedOff.Valid {
		return nil
	}
	if p.Relays.AnnounceDelivery(ports.HostID(host), ports.BotID(e.bot.ID), ports.RunID(k.ToRunID), k.DeliveryID, k.Text, fromTurn) {
		return p.relayBackfill(ctx, e.bot.ID, fromTurn, k.ToRunID, k.Text)
	}
	return nil
}

func (p *Processor) relayBackfill(ctx context.Context, fromBot string, fromTurn *string, toRun, text string) error {
	host, err := p.botHost(ctx, fromBot)
	if err != nil {
		return err
	}
	since := p.Clock.Now().Add(-5 * time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	var id, content, toBot string
	if err := p.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT m.id, m.content, b.id FROM messages m\n"+
			"           JOIN conversations c ON c.id = m.conversation_id\n"+
			"           JOIN bots b ON b.id = c.bot_id\n"+
			"           JOIN projects p ON p.id = b.project_id\n"+
			"           JOIN runs r ON r.bot_id = b.id AND r.state = 'running' AND r.id = ?\n"+
			"          WHERE p.host = ? AND b.id <> ? AND m.role = 'user' AND m.source IN ('hook','terminal_fallback')\n"+
			"            AND m.relay_from IS NULL AND m.created_at >= ?\n"+
			"            AND EXISTS (SELECT 1 FROM turns t WHERE t.id = m.turn_id AND t.run_id = r.id)\n"+
			"          ORDER BY m.created_at DESC, m.rowid DESC LIMIT 20", toRun, host, fromBot, since)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m, c, b string
			if err := rows.Scan(db.StrictDests(&m, &c, &b)...); err != nil {
				return err
			}
			if id == "" && agentrelay.SamePrompt(text, c) {
				id, content, toBot = m, c, b
			}
		}
		return rows.Err()
	}); err != nil || id == "" {
		return err
	}
	if _, err := p.exec(ctx, "UPDATE messages SET relay_from = ?, relay_unverified = 0, relay_turn_id = ?, updated_at = ? WHERE id = ? AND relay_from IS NULL",
		fromBot, fromTurn, db.Now(), id); err != nil {
		return err
	}
	p.Relays.Claim(ports.HostID(host), ports.RunID(toRun), content)
	var message *db.Message
	if err := p.read(func(q db.CoreConn) error {
		var err error
		message, err = db.Fetch[db.Message](ctx, q, id)
		return err
	}); err != nil || message == nil {
		return err
	}
	p.Host.EmitMessageAdded(ctx, ports.BotID(toBot), *message)
	return nil
}

func (p *Processor) consumeResumeSession(ctx context.Context, bot db.Bot, run db.Run, reported *string) error {
	if run.ResumeSessionID == nil || reported == nil {
		return nil
	}
	expected := *run.ResumeSessionID
	latest := bot.Kind == "grok" && expected == grokResumeLatest
	mismatch := !latest && *reported != expected
	if latest {
		if err := p.read(func(q db.CoreConn) error {
			n, _, err := scalar[int64](ctx, q, "SELECT COUNT(*) FROM runs WHERE native_session_id = ? AND bot_id <> ?", *reported, bot.ID)
			mismatch = n > 0
			return err
		}); err != nil {
			return err
		}
	}
	outcome := "verified"
	if mismatch {
		outcome = "mismatch"
	}
	n, err := p.exec(ctx, "UPDATE runs SET resume_session_id = NULL, resume_outcome = ?, native_session_id = COALESCE(native_session_id, ?)\n"+
		"          WHERE id = ? AND resume_session_id IS NOT NULL", outcome, *reported, run.ID)
	if err != nil || n == 0 {
		return err
	}
	id := ports.BotID(bot.ID)
	if mismatch {
		if err := resumecontext.Invalidate(ctx, p.DB, ports.RunID(run.ID), *reported); err != nil {
			return err
		}
		var lost *string
		if !latest {
			lost = &expected
		}
		if err := p.Host.ContextLost(ctx, bot, "resume_mismatch", lost); err != nil {
			return err
		}
	} else {
		p.Host.RetireContextLost(ctx, id, expected)
	}
	p.Host.ScheduleFlushQueued(id)
	p.Host.PokeResumeNudge(id)
	return nil
}

func (p *Processor) identity(ctx context.Context, e *event) error {
	k := e.kind
	if k.AgentID != nil || k.AgentType != nil || e.run == nil {
		return nil
	}
	run := *e.run
	if e.provider == "claude" || e.provider == "agy" || e.provider == "muse" {
		if err := p.consumeResumeSession(ctx, e.bot, run, k.SessionID); err != nil {
			return err
		}
	}
	source, _ := str(e.body.Payload, "source")
	if e.provider == "claude" && source == "startup" && run.NativeSessionID != nil && k.SessionID != nil && *run.NativeSessionID != *k.SessionID {
		slog.Warn("SessionStart 回報的 session id 不是 daemon 啟動時指定的那個", "bot", e.bot.Name, "run", run.ID, "assigned", *run.NativeSessionID, "seen", *k.SessionID)
	}
	transcript := p.vettedTranscript(ctx, e.bot, k.TranscriptPath)
	hookName, _ := str(e.body.Payload, "hook_event_name")
	absent := func(key string) bool {
		v, ok := member(e.body.Payload, key)
		return !ok || v == nil
	}
	wake := e.provider == "claude" && !e.body.Truncated && e.admitted != nil && e.body.RunID != nil && *e.body.RunID == run.ID &&
		strings.TrimSpace(deref(k.SessionID)) != "" && hookName == "SessionStart" && absent("agent_id") && absent("agent_type")
	if err := p.write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "UPDATE runs SET native_session_id = COALESCE(?, native_session_id),\n"+
			"                     transcript_path = COALESCE(?, transcript_path) WHERE id = ?", k.SessionID, transcript, run.ID); err != nil {
			return err
		}
		if !wake {
			return nil
		}
		_, err := q.ExecContext(ctx, "DELETE FROM bot_sleeps WHERE bot_id=? AND julianday(slept_at)<julianday(?)", e.bot.ID, run.StartedAt)
		return err
	}); err != nil {
		return err
	}
	if e.provider == "claude" {
		if err := resumecontext.OnIdentity(ctx, p.DB, run, k.SessionID, source == "compact"); err != nil {
			return err
		}
		if entry, ok := resumecontext.ResumeCacheFromSessionStart(e.body.Payload, deref(k.SessionID), db.Now()); ok {
			if err := resumecontext.RecordResumeCache(ctx, p.DB, ports.RunID(run.ID), entry); err != nil {
				slog.Warn("could not record the resume cache estimate", "bot", e.bot.Name, "error", err)
			}
		}
	}
	p.emitStatus(ctx, e.bot.ID)
	if e.provider == "claude" && source == "compact" {
		if err := p.compaction.Record(ctx, e.bot, run, e.body.Payload, transcript); err != nil {
			slog.Warn("could not record a claude compaction", "bot", e.bot.Name, "error", err)
		}
	}
	if e.provider == "agy" {
		host, err := p.botHost(ctx, e.bot.ID)
		if err := p.confirmAgyPreInvocationDelivery(ctx, e, err == nil && host == "local"); err != nil {
			return err
		}
		if e.admitted != nil {
			return p.confirmAgySupplement(ctx, e)
		}
	}
	return nil
}
