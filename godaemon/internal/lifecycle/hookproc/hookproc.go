package hookproc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/compaction"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/fence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const agySubagentReason = "agy built-in subagent event (rootConversationId is another conversation)"

type ClaimAsk struct {
	ProjectID  string
	Caller     ports.BotID
	Issue      *uint64
	Title      string
	Child      string
	ChildBotID *string
	ClaimID    *string
	Branch     *string
}

type Host interface {
	compaction.Host
	Emit(ctx context.Context, event string, data map[string]any)
	ObservePermissionNotification(ctx context.Context, run db.Run, at time.Time) error
	AfterTurnEnd(ctx context.Context, body hookrecv.HookBody, run *string, turn string) error
	CheckClaimCollision(ctx context.Context, ask ClaimAsk) error
	TranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	AdmittedHostFence(ctx context.Context, bot db.Bot) *ports.HostFence
	TargetEpoch(ctx context.Context, fence ports.HostFence) (int64, bool)
	MarkClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error
	MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error
	OweClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error
	OweAgyLimitHit(ctx context.Context, bot db.Bot, line string) error
	SettleOwedDeliveries(ctx context.Context, bot ports.BotID) error
	ContextLost(ctx context.Context, bot db.Bot, reason string, expected *string) error
	RetireContextLost(ctx context.Context, bot ports.BotID, session string)
	PokeResumeNudge(bot ports.BotID)
	AfterAPIStopFailure(bot ports.BotID, run ports.RunID)
	ScheduleDeferredPass(host string)
	AdoptStatuslineModel(ctx context.Context, run db.Run, payload any)
	HostTools(ctx context.Context) map[string]tools.HostTools
	IdentityForRun(bot db.Bot, run *db.Run) *string
	QuotaBaseForHost(ctx context.Context, host, kind string, identity *string) string
	SetQuota(ctx context.Context, host, key string, q quota.Quota)
	AgyContextWindow(ctx context.Context) uint64
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	BackgroundStop(ctx context.Context, run db.Run, payload any)
	ScheduleCodexNoticeCapture(bot ports.BotID, run ports.RunID)
	ClearLimitHitOlderThan(ctx context.Context, bot db.Bot, successAt time.Time)
	LocalCodexHome(ctx context.Context, bot db.Bot) (string, bool)
}

type Interrupts interface {
	RememberPrompt(bot ports.BotID, run ports.RunID, turn ports.TurnID, promptID string)
	PromptOfTurn(bot ports.BotID, run ports.RunID, turn ports.TurnID) (string, bool)
	TerminalInterruptedLocked(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn, fromUser bool) error
	SettleInterruptEchoLocked(ctx context.Context, bot ports.BotID, run ports.RunID, ev stop.FailureEvidence, inFlight *db.Turn) (bool, error)
	SettleLocked(ctx context.Context, bot ports.BotID, evidence stop.Evidence) error
}

type Deps struct {
	DB             *db.CoreStore
	Clock          ports.Clock
	Files          ports.LocalFS
	Locks          ports.BotLock
	Sink           ports.EventSink
	Host           Host
	Interrupts     Interrupts
	TurnClose      ports.TurnCloseServices
	Compacting     *compacting.Tracker
	Paused         *sessionpaused.Tracker
	AgyBusy        *agybusy.Tracker
	Relays         *agentrelay.Store
	CacheClock     *cacheclock.Clock
	AgyCompactions *statusline.Compactions
	Sessions       spawnhints.Sessions
}

type Processor struct {
	Deps
	spawn      spawnhints.Store
	compaction compaction.Recorder
	race       func(point, id string)
}

func New(d Deps) *Processor {
	return &Processor{
		Deps:       d,
		race:       func(string, string) {},
		spawn:      spawnhints.Store{DB: d.DB, Clock: d.Clock, Sessions: d.Sessions},
		compaction: compaction.Recorder{DB: d.DB, Clock: d.Clock, Files: d.Files, Host: d.Host},
	}
}

func (p *Processor) read(fn func(q db.CoreConn) error) error { return p.DB.Read(fn) }

func (p *Processor) write(ctx context.Context, fn func(q db.CoreConn) error) error {
	return p.DB.Write(ctx, fn)
}

func (p *Processor) exec(ctx context.Context, query string, args ...any) (n int64, err error) {
	err = p.write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func scalar[T any](ctx context.Context, q db.CoreConn, query string, args ...any) (out T, found bool, err error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return out, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return out, false, rows.Err()
	}
	if err := rows.Scan(&out); err != nil {
		return out, false, err
	}
	return out, true, rows.Err()
}

func (p *Processor) bot(ctx context.Context, id string) (bot *db.Bot, err error) {
	err = p.read(func(q db.CoreConn) error {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (p *Processor) activeRun(ctx context.Context, bot string) (run *db.Run, err error) {
	err = p.read(func(q db.CoreConn) error {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func (p *Processor) inFlight(ctx context.Context, run string) (turn *db.Turn, err error) {
	err = p.read(func(q db.CoreConn) error {
		turn, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return turn, err
}

func (p *Processor) botHost(ctx context.Context, bot string) (host string, err error) {
	err = p.read(func(q db.CoreConn) error {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (p *Processor) handedOffTo(ctx context.Context, bot string) (to *string, err error) {
	err = p.read(func(q db.CoreConn) error {
		to, err = db.BotHandedOffTo(ctx, q, bot)
		return err
	})
	return to, err
}

func member(payload any, keys ...string) (any, bool) {
	m, _ := payload.(map[string]any)
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	return nil, false
}

func str(payload any, keys ...string) (string, bool) {
	v, _ := member(payload, keys...)
	s, ok := v.(string)
	return s, ok
}

func nonEmpty(payload any, keys ...string) *string {
	s, ok := str(payload, keys...)
	if s = strings.TrimSpace(s); !ok || s == "" {
		return nil
	}
	return &s
}

func parseTime(s *string) *time.Time {
	if s == nil {
		return nil
	}
	t, ok := rstime.ParseRFC3339(*s)
	if !ok {
		return nil
	}
	at := t.Instant.UTC()
	return &at
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func asUint32(payload any, keys ...string) uint32 {
	v, _ := member(payload, keys...)
	n, ok := v.(json.Number)
	if !ok {
		return 0
	}
	u, err := strconv.ParseUint(n.String(), 10, 64)
	if err != nil {
		return 0
	}
	return uint32(u)
}

func asBool(payload any, keys ...string) bool {
	v, _ := member(payload, keys...)
	b, _ := v.(bool)
	return b
}

func blankOrAbsent(payload any, key string) bool {
	v, ok := member(payload, key)
	return !ok || v == nil || v == ""
}

func (p *Processor) Process(ctx context.Context, body hookrecv.HookBody) error {
	return p.ProcessFor(ctx, body, nil)
}

func (p *Processor) ProcessFor(ctx context.Context, body hookrecv.HookBody, eventID *string) error {
	event, _ := str(body.Payload, "hook_event_name")
	notification, _ := str(body.Payload, "notification_type")
	if strings.EqualFold(body.Provider, "claude") && event == "Notification" && notification == "permission_prompt" {
		return p.permissionNotification(ctx, body)
	}
	if hookrecv.IsClaimCollision(body) {
		_, err := p.processLocked(ctx, body, eventID)
		return err
	}
	guard, err := p.Locks.LockBot(ctx, ports.BotID(body.BotID))
	if err != nil {
		return err
	}
	defer guard.Unlock()
	accepted, err := p.processLocked(ctx, body, eventID)
	if err != nil || accepted == "" {
		return err
	}
	var run *string
	if err := p.read(func(q db.CoreConn) error {
		id, found, err := scalar[sql.NullString](ctx, q, "SELECT run_id FROM turns WHERE id = ?", accepted)
		if found && id.Valid {
			run = &id.String
		}
		return err
	}); err != nil {
		return err
	}
	return p.Host.AfterTurnEnd(ctx, body, run, accepted)
}

func (p *Processor) ProcessLocked(ctx context.Context, guard ports.BotLockGuard, body hookrecv.HookBody) error {
	if !guard.Held() || string(guard.BotID()) != body.BotID {
		return errors.New("processing a hook needs the lock of its own bot")
	}
	_, err := p.processLocked(ctx, body, nil)
	return err
}

func (p *Processor) permissionNotification(ctx context.Context, body hookrecv.HookBody) error {
	if body.Truncated || !blankOrAbsent(body.Payload, "agent_id") || !blankOrAbsent(body.Payload, "agent_type") {
		return nil
	}
	at := parseTime(body.ReceivedAt)
	if at == nil || p.Clock.Now().Sub(*at).Abs() >= 121*time.Second {
		return nil
	}
	bot, err := p.bot(ctx, body.BotID)
	if err != nil || bot == nil || bot.Kind != "claude" || bot.DeletedAt != nil {
		return err
	}
	if to, err := p.handedOffTo(ctx, bot.ID); err != nil || to != nil {
		return err
	}
	run, err := p.activeRun(ctx, bot.ID)
	if err != nil || run == nil {
		return err
	}
	session, _ := str(body.Payload, "session_id")
	if session == "" || body.RunID == nil || *body.RunID != run.ID || run.NativeSessionID == nil || *run.NativeSessionID != session {
		return nil
	}
	return p.Host.ObservePermissionNotification(ctx, *run, *at)
}

type event struct {
	body     hookrecv.HookBody
	bot      db.Bot
	run      *db.Run
	kind     hookrecv.HookKind
	provider string
	conv     string
	admitted *fence.Admitted
	fence    *ports.HostFence
	agyOlder *db.Turn
}

func (p *Processor) hostMoved(ctx context.Context, bot db.Bot, run string) bool {
	var was sql.NullInt64
	err := p.read(func(q db.CoreConn) error {
		var err error
		was, _, err = scalar[sql.NullInt64](ctx, q, "SELECT host_generation FROM runs WHERE id = ?", run)
		return err
	})
	if err != nil || !was.Valid {
		return false
	}
	f := p.Host.AdmittedHostFence(ctx, bot)
	if f == nil {
		return false
	}
	now, ok := p.Host.TargetEpoch(ctx, *f)
	return ok && now != was.Int64
}

func (p *Processor) classifyOwner(ctx context.Context, bot string, run db.Run, body hookrecv.HookBody) (owner fence.Ownership, err error) {
	err = p.read(func(q db.CoreConn) error {
		owner = fence.Classify(ctx, q, bot, run, fence.EventIdentity{RunID: body.RunID, SessionID: hookrecv.HookSessionID(body.Payload)})
		return nil
	})
	return owner, err
}

func (p *Processor) emitStatus(ctx context.Context, bot string) {
	p.Host.EmitBotStatus(ctx, ports.BotID(bot))
}

func (p *Processor) processLocked(ctx context.Context, body hookrecv.HookBody, eventID *string) (string, error) {
	found, err := p.bot(ctx, body.BotID)
	if err != nil || found == nil {
		return "", err
	}
	e := &event{body: body, bot: *found}
	if e.bot.DeletedAt != nil {
		slog.Info("hook for a deleted bot; ignored", "bot", e.bot.Name)
		return "", nil
	}
	handedOff, handoffUnknown := p.handedOffTo(ctx, e.bot.ID)
	if handoffUnknown == nil && handedOff != nil {
		slog.Info("hook for a handed-off project; ignored", "bot", e.bot.Name, "handed_off_to", *handedOff)
		return "", nil
	}
	if !hookrecv.ProviderMatchesKind(body.Provider, e.bot.Kind) {
		slog.Warn("hook from another provider; ignored", "bot", e.bot.Name, "kind", e.bot.Kind, "provider", body.Provider)
		return "", nil
	}
	e.provider = strings.ToLower(body.Provider)
	if e.conv, err = db.EnsureConversationID(ctx, p.DB, e.bot.ID); err != nil {
		return "", err
	}
	if e.run, err = p.activeRun(ctx, e.bot.ID); err != nil {
		return "", err
	}
	e.kind = hookrecv.Classify(e.provider, body.Payload)
	if e.provider == "agy" {
		sub, err := p.agySubagentEvent(ctx, e)
		if err != nil {
			return "", err
		}
		if sub {
			e.kind = hookrecv.HookKind{Type: hookrecv.Ignore, Why: agySubagentReason}
		}
	}
	if body.Truncated || e.kind.Type == hookrecv.Ignore && strings.HasPrefix(e.kind.Why, "unparseable payload") {
		slog.Warn("hook payload was truncated or unparseable; the event itself is lost and the turn will close via the terminal fallback",
			"bot", e.bot.Name, "provider", body.Provider, "truncated", body.Truncated)
	}
	if e.provider == "agy" && e.kind.Type == hookrecv.TurnComplete && e.run != nil {
		predates, err := p.AgyBusy.StopPredatesEvidence(ctx, *e.run, body.ReceivedAt)
		if err != nil {
			return "", err
		}
		if predates {
			slog.Info("agy 的 fullyIdle:true 比在途回合的背景工作證據早：當成還沒結束", "bot", e.bot.Name, "run", e.run.ID)
			e.kind = hookrecv.HookKind{Type: hookrecv.Ignore, Why: hookrecv.AgyNotIdleReason}
		}
	}
	hookName, _ := str(body.Payload, "hook_event_name")
	if e.provider == "claude" && hookName == "PostToolUse" && e.run != nil {
		if err := p.confirmDeliveryByToolUse(ctx, *e.run, body.ReceivedAt); err != nil {
			return "", err
		}
	}
	if handoffUnknown != nil {
		if err := p.oweLimitHitOnly(ctx, e); err != nil {
			return "", err
		}
		return "", fmt.Errorf("could not tell whether the hook's project was handed off; retrying: %w", handoffUnknown)
	}
	p.noteCompaction(ctx, e, hookName)
	admit, err := p.admit(ctx, e)
	if err != nil || !admit {
		return "", err
	}
	complete := e.kind.Type == hookrecv.TurnComplete
	if e.provider == "agy" && (complete || e.kind.Type == hookrecv.TurnFailed) && e.run != nil {
		if e.agyOlder, err = p.agyOlderOwner(ctx, e); err != nil {
			return "", err
		}
		if e.agyOlder == nil && complete {
			if err := p.AgyBusy.ClearStored(ctx, ports.RunID(e.run.ID)); err != nil {
				return "", err
			}
		}
	}
	if complete {
		p.beforeTurnComplete(ctx, e)
	}
	if complete || e.kind.Type == hookrecv.TurnFailed {
		if err := p.Interrupts.SettleLocked(ctx, ports.BotID(e.bot.ID), stop.EvidenceNothing); err != nil {
			return "", err
		}
		if err := p.Host.SettleOwedDeliveries(ctx, ports.BotID(e.bot.ID)); err != nil {
			return "", err
		}
	}
	return p.dispatch(ctx, e, eventID)
}

func (p *Processor) noteCompaction(ctx context.Context, e *event, hookName string) {
	source, _ := str(e.body.Payload, "source")
	mainAgent := e.kind.AgentID == nil && e.kind.AgentType == nil
	ends := e.kind.Type == hookrecv.TurnComplete || e.kind.Type == hookrecv.TurnFailed ||
		e.kind.Type == hookrecv.CompactEnding && mainAgent ||
		e.kind.Type == hookrecv.Identity && mainAgent && source == "compact"
	if ends && e.run != nil {
		turnclose.EndCompacting(ctx, p.Compacting, p.Host, ports.RunID(e.run.ID), ports.BotID(e.bot.ID))
	}
	mainConversation := blankOrAbsent(e.body.Payload, "agent_id") && blankOrAbsent(e.body.Payload, "agent_type")
	activity := hookName == "PreToolUse" || hookName == "PostToolUse" || hookName == "UserPromptSubmit" || hookName == "Notification"
	if mainConversation && activity && e.run != nil && p.Compacting.MainActivity(ports.RunID(e.run.ID), p.Clock.Now()) {
		p.emitStatus(ctx, e.bot.ID)
	}
}

func (p *Processor) fenced(ctx context.Context, e *event, prior, why string) {
	p.Host.Emit(ctx, "hook_fenced", map[string]any{
		"bot_id": e.bot.ID, "provider": e.body.Provider, "run_id": e.run.ID,
		"prior_run_id": prior, "session_id": hookrecv.HookSessionID(e.body.Payload), "why": why,
	})
}

func (p *Processor) admit(ctx context.Context, e *event) (bool, error) {
	if e.run == nil {
		return true, nil
	}
	if p.hostMoved(ctx, e.bot, e.run.ID) {
		slog.Warn("run 啟動時的遠端主機已換代（repoint）：丟棄，不讓上一代主機的事件改到這一代的狀態（issue #1035）",
			"bot", e.bot.Name, "provider", e.body.Provider, "kind", e.kind, "run", e.run.ID)
		p.fenced(ctx, e, "", "host_generation")
		return false, nil
	}
	owner, err := p.classifyOwner(ctx, e.bot.ID, *e.run, e.body)
	if err != nil {
		return false, err
	}
	if !owner.MayMutate() && e.kind.Type != hookrecv.SpawnClaim {
		prior, why := "", "unknown"
		if owner.Kind == fence.Stale {
			prior, why = owner.PriorRunID, owner.Why
		}
		slog.Warn("上一代的 hook：丟棄，不讓它改到這一代的狀態（issue #69）",
			"bot", e.bot.Name, "provider", e.body.Provider, "kind", e.kind, "run", e.run.ID, "prior_run", prior, "why", why)
		p.fenced(ctx, e, prior, why)
		return false, nil
	}
	if admitted, ok := owner.Admit(e.run.ID); ok {
		e.admitted = &admitted
		e.fence = p.Host.AdmittedHostFence(ctx, e.bot)
	}
	return true, nil
}

func (p *Processor) seenTurn(ctx context.Context, bot string, session, turn *string) (id string, err error) {
	if session == nil || turn == nil {
		return "", nil
	}
	err = p.read(func(q db.CoreConn) error {
		id, _, err = scalar[string](ctx, q, "SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n"+
			"          WHERE c.bot_id=? AND t.native_session_id=? AND t.native_turn_id=?", bot, *session, *turn)
		return err
	})
	return id, err
}

func (p *Processor) markLimitHit(ctx context.Context, bot db.Bot, line string) error {
	switch bot.Kind {
	case "claude":
		return p.Host.MarkClaudeLimitHit(ctx, bot, line)
	case "agy":
		return p.Host.MarkAgyLimitHit(ctx, bot, line)
	}
	return nil
}

func (p *Processor) oweLimitHit(ctx context.Context, bot db.Bot, line string) error {
	switch bot.Kind {
	case "claude":
		return p.Host.OweClaudeLimitHit(ctx, bot, line)
	case "agy":
		return p.Host.OweAgyLimitHit(ctx, bot, line)
	}
	return nil
}
