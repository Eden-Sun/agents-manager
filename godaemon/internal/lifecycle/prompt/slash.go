package prompt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

const (
	setPaneTypedSQL    = "UPDATE runs SET pane_typed = 1 WHERE id = ?"
	insertSupplementSQ = "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, sent_via, relay_from, relay_unverified, relay_auth, reply_quote_json, created_at)\n         VALUES (?,?,?,'user',?,'web','supplement',?,?,?,?,?)"
	compactTurnSQL     = "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at)\n             VALUES (?,?,?,'external','in_flight','ok',?,?)"
	dropCompactTurnSQL = "DELETE FROM turns WHERE id=? AND status='in_flight' AND native_turn_id IS NULL"

	slashTypeSettle    = 800 * time.Millisecond
	slashEnterSettle   = 1200 * time.Millisecond
	slashAnswerSettle  = 1000 * time.Millisecond
	slashSettleMax     = 6000 * time.Millisecond
	slashSettlePoll    = 500 * time.Millisecond
	switchModelStuckMs = "claude 的換模型確認框沒有關掉，已按 Esc 退出"
)

type PaneTypedMemo interface {
	RememberPaneTyped(run ports.RunID)
}

type ExecTargets interface {
	ExecutionTarget(ctx context.Context, c Client, run db.Run, bot db.Bot) (string, error)
}

type MessageSink interface {
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
	Insert(ctx context.Context, m messages.NewMessage) (db.Message, error)
}

type CodexLive interface {
	Apply(ctx context.Context, c Client, pane string, bot live.Settings, wasFast *bool, fields []string, runningVersion, defaultEffort string) (live.CodexRuntime, error)
	ApplyFastDuringTurn(ctx context.Context, c Client, pane string, bot live.Settings, wasFast *bool) (live.CodexRuntime, error)
	InterruptForApply(ctx context.Context, c Client, pane string) error
	SendResume(ctx context.Context, c Client, pane string) error
	ModelDefaultEffort(ctx context.Context, bot db.Bot, runtimeModel *string) string
	RunningVersion(run db.Run) string
}

type RuntimeDebt struct {
	RunID         string
	BotID         string
	BaselineRev   string
	TargetRev     string
	RuntimeModel  *string
	RuntimeEffort *string
	RuntimeFast   *int64
	CreatedAt     string
}

type LiveDebt interface {
	RetryOnce(ctx context.Context, run ports.RunID) error
	PersistAndCommit(ctx context.Context, debt RuntimeDebt) (reason string, ok bool)
	LaunchRev(bot db.Bot) string
}

type BotStatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

type Interruption interface {
	Owes(bot ports.BotID, turn ports.TurnID) bool
	CloseTurn(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID, note string) error
}

type AgyServices interface {
	ModelUnlisted(ctx context.Context, bot db.Bot, host, model string) bool
	BlockingDialog(screen string) (reason string, ok bool)
	IsBusy(screen string) bool
}

type APINative interface {
	APINativePrompt(ctx context.Context, bot ports.BotID, text, clientRequestID string) error
}

type ProgressArm interface {
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
}

type SlashDeps struct {
	Store       *db.CoreStore
	Locks       ports.BotLock
	Clock       ports.Clock
	Runs        Runs
	Targets     ExecTargets
	Memo        PaneTypedMemo
	Messages    MessageSink
	Codex       CodexLive
	Debt        LiveDebt
	Status      BotStatusEmitter
	Interrupt   Interruption
	Maintenance ports.MaintenancePort
	Agy         AgyServices
	API         APINative
	Progress    ProgressArm
	Windows     *LiveApplyWindows
	Fast        bool
}

type Slash struct {
	d SlashDeps

	afterEnter    func(pane string)
	beforeConfirm func(pane string)
	afterAnswer   func(pane string)
	beforeSettle  func(pane string)
}

func NewSlash(d SlashDeps) (*Slash, error) {
	if d.Store == nil || d.Locks == nil || d.Clock == nil || d.Runs == nil || d.Targets == nil || d.Memo == nil || d.Messages == nil ||
		d.Codex == nil || d.Debt == nil || d.Status == nil || d.Interrupt == nil || d.Maintenance == nil || d.Agy == nil || d.API == nil ||
		d.Progress == nil || d.Windows == nil {
		return nil, ErrMissingDeps
	}
	return &Slash{d: d}, nil
}

func lcNotFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}
func ownLock(guard ports.BotLockGuard, bot string) *ports.LcError {
	if !guard.Held() || string(guard.BotID()) != bot {
		return lcUpstream("bot lock is not held for " + bot)
	}
	return nil
}

func lcUpstream(msg string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
}
func lcUp(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}
func lcConflict(reason string, extra map[string]any) *ports.LcError {
	return ports.NewLcConflict(reason, extra)
}
func lcBadValue(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
}

func detachAfterLock(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return ctx, func() {}, err
	}
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		detached, cancel = context.WithTimeout(detached, time.Until(deadline))
		return detached, cancel, nil
	}
	return detached, func() {}, nil
}

func (s *Slash) lock(ctx context.Context, bot string) (ports.BotLockGuard, context.Context, context.CancelFunc, error) {
	if bot == "" {
		return nil, ctx, func() {}, lcNotFound("bot")
	}
	guard, err := s.d.Locks.LockBot(ctx, ports.BotID(bot))
	if err != nil {
		return nil, ctx, func() {}, err
	}
	detached, cancel, err := detachAfterLock(ctx)
	if err != nil {
		guard.Unlock()
		return nil, ctx, func() {}, err
	}
	return guard, detached, cancel, nil
}

func readBot(ctx context.Context, store *db.CoreStore, id string) (bot *db.Bot, err error) {
	err = store.Read(func(q db.CoreConn) error {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func readActiveRun(ctx context.Context, store *db.CoreStore, bot string) (run *db.Run, err error) {
	err = store.Read(func(q db.CoreConn) error {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func readInFlight(ctx context.Context, store *db.CoreStore, run string) (turn *db.Turn, err error) {
	err = store.Read(func(q db.CoreConn) error {
		turn, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return turn, err
}

func readBotHost(ctx context.Context, store *db.CoreStore, bot string) (host string, err error) {
	err = store.Read(func(q db.CoreConn) error {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (s *Slash) botAndRun(ctx context.Context, botID string) (*db.Bot, *db.Run, error) {
	bot, err := readBot(ctx, s.d.Store, botID)
	if err != nil {
		return nil, nil, lcUp(err)
	}
	if bot == nil {
		return nil, nil, lcNotFound("bot")
	}
	run, err := readActiveRun(ctx, s.d.Store, botID)
	if err != nil {
		return nil, nil, lcUp(err)
	}
	return bot, run, nil
}

func (s *Slash) MarkPaneTyped(ctx context.Context, runID string) error {
	if runID == "" {
		return errors.New("pane_typed_not_persisted: empty run id")
	}
	s.d.Memo.RememberPaneTyped(ports.RunID(runID))
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, setPaneTypedSQL, runID)
		return err
	}); err != nil {
		slog.Warn("could not record that the daemon types into this pane; not typing", "run", runID, "error", err)
		return fmt.Errorf("pane_typed_not_persisted: %w", err)
	}
	return nil
}

func (s *Slash) SendKeys(ctx context.Context, botID string, keys []string, expectRunID *string) error {
	g, ctx, cancel, err := s.lock(ctx, botID)
	if err != nil {
		return err
	}
	defer g.Unlock()
	defer cancel()
	bot, run, err := s.botAndRun(ctx, botID)
	if err != nil {
		return err
	}
	if run == nil {
		return lcNotFound("run")
	}
	if expectRunID != nil && *expectRunID != run.ID {
		return lcConflict("run mismatch", map[string]any{"run_id": run.ID})
	}
	c, err := s.d.Runs.ClientForRun(ctx, *run)
	if err != nil {
		return err
	}
	target, err := s.d.Targets.ExecutionTarget(ctx, c, *run, *bot)
	if err != nil {
		return err
	}
	if err := c.AgentSendKeys(ctx, target, keys); err != nil {
		return lcUp(err)
	}
	return nil
}

type RelaySrc struct {
	From       *string
	Unverified bool
	QueueClass ports.QueueClass
	Auth       *string
	CacheTTL   *int64
	Daemon     bool
	ReplyJSON  *string
}

func TrustedRelay(from *string) RelaySrc {
	class := ports.QueueClassUser
	if from != nil {
		class = ports.QueueClassRelay
	}
	return RelaySrc{From: from, QueueClass: class}
}

func UserRelay(from *string) RelaySrc { return RelaySrc{From: from, QueueClass: ports.QueueClassUser} }

func DaemonNoticeRelay(from *string) RelaySrc {
	return RelaySrc{From: from, QueueClass: ports.QueueClassDaemonNotice, Daemon: true}
}

func DaemonSystemRelay() RelaySrc { return RelaySrc{QueueClass: ports.QueueClassUser, Daemon: true} }

func (s *Slash) SendTextRecorded(ctx context.Context, botID, text string, enter bool, expectRunID *string, record bool) (*db.Message, error) {
	g, ctx, cancel, err := s.lock(ctx, botID)
	if err != nil {
		return nil, err
	}
	defer g.Unlock()
	defer cancel()
	run, err := readActiveRun(ctx, s.d.Store, botID)
	if err != nil {
		return nil, lcUp(err)
	}
	if run == nil {
		return nil, lcNotFound("run")
	}
	if expectRunID != nil && *expectRunID != run.ID {
		return nil, lcConflict("run mismatch", map[string]any{"run_id": run.ID})
	}
	pane, ok := trimmedPane(*run)
	if !ok {
		return nil, lcNotFound("pane")
	}
	c, err := s.d.Runs.ClientForRun(ctx, *run)
	if err != nil {
		return nil, err
	}
	if s.d.Runs.PaneTargetStale(ctx, c, *run) {
		return nil, lcConflict("pane_reused", map[string]any{"run_id": run.ID, "pane_id": pane, "sent": false})
	}
	if text != "" || enter {
		if err := s.MarkPaneTyped(ctx, run.ID); err != nil {
			return nil, lcUpstream(err.Error())
		}
	}
	if text != "" {
		if err := c.PaneSendText(ctx, pane, text); err != nil {
			return nil, lcUp(err)
		}
	}
	if enter {
		if err := c.PaneSendKeys(ctx, pane, []string{"enter"}); err != nil {
			return nil, lcUp(err)
		}
	}
	if !record || strings.TrimSpace(text) == "" {
		return nil, nil
	}
	m, err := s.recordSupplement(ctx, botID, run.ID, text)
	if err != nil {
		slog.Warn("補充的字已經打進 pane，但記成訊息失敗", "bot", botID, "error", err)
		return nil, nil
	}
	return m, nil
}

func (s *Slash) recordSupplement(ctx context.Context, botID, runID, text string) (*db.Message, error) {
	turn, err := readInFlight(ctx, s.d.Store, runID)
	if err != nil || turn == nil {
		return nil, err
	}
	m, err := s.InsertSupplement(ctx, botID, *turn, text, TrustedRelay(nil))
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Slash) InsertSupplement(ctx context.Context, botID string, turn db.Turn, text string, relay RelaySrc) (db.Message, error) {
	id := db.NewULID()
	var out db.Message
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, insertSupplementSQ, id, turn.ConversationID, turn.ID, text, relay.From, relay.Unverified, relay.Auth, relay.ReplyJSON, db.Now()); err != nil {
			return err
		}
		m, err := db.Fetch[db.Message](ctx, q, id)
		if err != nil {
			return err
		}
		if m == nil {
			return fmt.Errorf("message %s not found", id)
		}
		out = *m
		return nil
	})
	if err != nil {
		return db.Message{}, err
	}
	s.d.Messages.EmitMessageAdded(ctx, ports.BotID(botID), out)
	return out, nil
}

type LiveApplyOutcomeKind int

const (
	LiveApplied LiveApplyOutcomeKind = iota
	LiveBookkeepingPending
	LiveFailed
)

type LiveApplyOutcome struct {
	Kind   LiveApplyOutcomeKind
	RunID  string
	Reason string
}

type runtimeSnapshot struct {
	model  *string
	effort *string
	fast   *int64
}

type liveApplyReceipt struct {
	runID    string
	botID    string
	snapshot runtimeSnapshot
}

func (s *Slash) ApplyLiveSetting(ctx context.Context, botID string, fields []string) *string {
	out := s.applyWithRun(ctx, botID, fields)
	if out.Kind == LiveApplied {
		return nil
	}
	r := out.Reason
	return &r
}

func (s *Slash) applyWithRun(ctx context.Context, botID string, fields []string) LiveApplyOutcome {
	g, ctx, cancel, err := s.lock(ctx, botID)
	if err != nil {
		return LiveApplyOutcome{Kind: LiveFailed, Reason: "bot_missing"}
	}
	defer g.Unlock()
	defer cancel()
	bot, err := readBot(ctx, s.d.Store, botID)
	if err != nil {
		return LiveApplyOutcome{Kind: LiveFailed, Reason: "bot_read_failed: " + err.Error()}
	}
	if bot == nil {
		return LiveApplyOutcome{Kind: LiveFailed, Reason: "bot_missing"}
	}
	return s.applyLocked(ctx, botID, fields, "", s.d.Debt.LaunchRev(*bot), nil)
}

func (s *Slash) ApplyLiveSettingWithRevision(ctx context.Context, botID string, fields []string, baseline, target string) LiveApplyOutcome {
	g, ctx, cancel, err := s.lock(ctx, botID)
	if err != nil {
		return LiveApplyOutcome{Kind: LiveFailed, Reason: "bot_missing"}
	}
	defer g.Unlock()
	defer cancel()
	return s.applyLocked(ctx, botID, fields, baseline, target, nil)
}

func (s *Slash) ApplyLiveSettingInterrupting(ctx context.Context, botID string, fields []string, baseline, target string) (LiveApplyOutcome, bool) {
	g, ctx, cancel, err := s.lock(ctx, botID)
	if err != nil {
		return LiveApplyOutcome{Kind: LiveFailed, Reason: "bot_missing"}, false
	}
	defer g.Unlock()
	defer cancel()
	interrupted := false
	out := s.applyLocked(ctx, botID, fields, baseline, target, &interrupted)
	return out, interrupted
}

func (s *Slash) applyLocked(ctx context.Context, botID string, fields []string, baseline, target string, interrupt *bool) LiveApplyOutcome {
	run, err := readActiveRun(ctx, s.d.Store, botID)
	if err != nil {
		return LiveApplyOutcome{Kind: LiveFailed, Reason: "active_run_read_failed: " + err.Error()}
	}
	if run != nil {
		if err := s.d.Debt.RetryOnce(ctx, ports.RunID(run.ID)); err != nil {
			return LiveApplyOutcome{Kind: LiveBookkeepingPending, RunID: run.ID, Reason: "live_bookkeeping_still_pending: " + err.Error()}
		}
	}
	var result LiveApplyOutcome
	receipt, why := s.applyInner(ctx, botID, fields, target, interrupt)
	if why != "" {
		result = LiveApplyOutcome{Kind: LiveFailed, Reason: why}
	} else {
		debt := RuntimeDebt{RunID: receipt.runID, BotID: receipt.botID, BaselineRev: baseline, TargetRev: target,
			RuntimeModel: receipt.snapshot.model, RuntimeEffort: receipt.snapshot.effort, RuntimeFast: receipt.snapshot.fast, CreatedAt: db.Now()}
		if reason, ok := s.d.Debt.PersistAndCommit(ctx, debt); ok {
			s.d.Status.EmitBotStatus(ctx, ports.BotID(botID))
			result = LiveApplyOutcome{Kind: LiveApplied, RunID: receipt.runID}
		} else {
			result = LiveApplyOutcome{Kind: LiveBookkeepingPending, RunID: receipt.runID, Reason: reason}
		}
	}
	switch result.Kind {
	case LiveFailed:
		slog.Info("設定沒能當場套用，改用重啟", "bot_id", botID, "fields", fields, "reason", result.Reason)
	case LiveBookkeepingPending:
		slog.Warn("live apply readback succeeded but runtime bookkeeping is pending", "bot_id", botID, "fields", fields, "run_id", result.RunID, "reason", result.Reason)
	case LiveApplied:
		slog.Info("設定已當場套用，不需要重啟", "bot_id", botID, "fields", fields, "run_id", result.RunID)
	}
	return result
}

func boolPtrFromFast(v *int64) *bool {
	if v == nil {
		return nil
	}
	b := *v != 0
	return &b
}

func codexSettings(bot db.Bot) live.Settings {
	return live.Settings{Model: str(bot.Model), Effort: str(bot.Effort), Fast: bot.Fast != 0}
}

func receiptFrom(run, bot string, seen live.CodexRuntime) liveApplyReceipt {
	model := seen.Model
	var effort *string
	if seen.Effort != "" {
		e := seen.Effort
		effort = &e
	}
	fast := int64(0)
	if seen.Fast {
		fast = 1
	}
	return liveApplyReceipt{runID: run, botID: bot, snapshot: runtimeSnapshot{model: &model, effort: effort, fast: &fast}}
}

func trimmedOpt(p *string) (string, bool) {
	if p == nil {
		return "", false
	}
	v := strings.TrimSpace(*p)
	return v, v != ""
}

func (s *Slash) applyInner(ctx context.Context, botID string, fields []string, target string, interrupt *bool) (liveApplyReceipt, string) {
	bot, err := readBot(ctx, s.d.Store, botID)
	if err != nil || bot == nil {
		return liveApplyReceipt{}, "bot_missing"
	}
	if s.d.Debt.LaunchRev(*bot) != target {
		return liveApplyReceipt{}, "live_target_revision_changed"
	}
	run, err := readActiveRun(ctx, s.d.Store, botID)
	if err != nil || run == nil {
		return liveApplyReceipt{}, "no_active_run"
	}
	turn, err := readInFlight(ctx, s.d.Store, run.ID)
	inFlight := err != nil || turn != nil
	pane, duringTurn, blocked := LiveGate(*run, inFlight, bot.Kind, fields)
	if blocked == SlashAgentBusy || blocked == SlashTurnInFlight {
		interruptible := bot.Kind == "codex" && run.AgentStatus != "blocked" && hasAny(fields, "model", "effort")
		if interrupt != nil && interruptible {
			return s.interruptAndApply(ctx, *bot, *run, fields, interrupt)
		}
		return liveApplyReceipt{}, "slash_gate: " + blocked.Reason()
	}
	if blocked != SlashOK {
		return liveApplyReceipt{}, "slash_gate: " + blocked.Reason()
	}
	c, err := s.d.Runs.ClientForRun(ctx, *run)
	if err != nil {
		return liveApplyReceipt{}, "no_herdr_client"
	}
	if bot.Kind == "codex" {
		wasFast := boolPtrFromFast(run.RuntimeFast)
		running := s.d.Codex.RunningVersion(*run)
		defEffort := s.d.Codex.ModelDefaultEffort(ctx, *bot, run.RuntimeModel)
		if !duringTurn {
			release := s.d.Windows.Enter(run.ID, nil)
			defer release()
		}
		if err := s.MarkPaneTyped(ctx, run.ID); err != nil {
			return liveApplyReceipt{}, err.Error()
		}
		var seen live.CodexRuntime
		if duringTurn {
			seen, err = s.d.Codex.ApplyFastDuringTurn(ctx, c, pane, codexSettings(*bot), wasFast)
		} else {
			seen, err = s.d.Codex.Apply(ctx, c, pane, codexSettings(*bot), wasFast, fields, running, defEffort)
		}
		if err != nil {
			return liveApplyReceipt{}, "codex: " + err.Error()
		}
		slog.Info("codex applied live", "bot_id", botID, "model", seen.Model, "effort", seen.Effort, "fast", seen.Fast)
		return receiptFrom(run.ID, botID, seen), ""
	}
	if len(fields) != 1 {
		return liveApplyReceipt{}, "not_a_single_field"
	}
	field := fields[0]
	var raw *string
	switch field {
	case "effort":
		raw = bot.Effort
	case "model":
		raw = bot.Model
	}
	value, ok := trimmedOpt(raw)
	if !ok {
		return liveApplyReceipt{}, field + "_cleared_to_default"
	}
	if bot.Kind == "agy" && field == "model" {
		if !runaux.AgyModelAllowed(value) {
			return liveApplyReceipt{}, "agy_model_disallowed"
		}
		host, err := readBotHost(ctx, s.d.Store, bot.ID)
		if err != nil {
			host = localHost
		}
		if s.d.Agy.ModelUnlisted(ctx, *bot, host, value) {
			return liveApplyReceipt{}, "agy_model_not_in_account_list"
		}
	}
	line, ok := LiveSlashCommand(bot.Kind, field, value, bot.Effort)
	if !ok {
		return liveApplyReceipt{}, "no_slash_command_for_" + field
	}
	release := s.d.Windows.Enter(run.ID, &line)
	defer release()
	if err := s.MarkPaneTyped(ctx, run.ID); err != nil {
		return liveApplyReceipt{}, err.Error()
	}
	if err := s.sendSlashLine(ctx, c, pane, line); err != nil {
		return liveApplyReceipt{}, "slash_send_failed: " + err.Error()
	}
	settled, err := s.waitComposerSettled(ctx, c, pane, bot.Kind)
	if err != nil {
		return liveApplyReceipt{}, "slash_settle_read_failed: " + err.Error()
	}
	if settled == nil {
		return liveApplyReceipt{}, "slash_composer_not_settled"
	}
	if why := grokReadback(*bot, field, *settled); why != "" {
		return liveApplyReceipt{}, why
	}
	var agyEffortModel *string
	if bot.Kind == "agy" {
		switch field {
		case "model":
			if !agyModelMatchesScreen(*settled, runaux.CanonicalModel("agy", value)) {
				return liveApplyReceipt{}, "agy_model_readback_mismatch"
			}
		case "effort":
			seen, ok := agyEffortMatchesScreen(*settled, asciiLower(value))
			if !ok {
				return liveApplyReceipt{}, "agy_effort_readback_mismatch"
			}
			agyEffortModel = &seen
		}
	}
	snap := runtimeSnapshot{model: run.RuntimeModel, effort: run.RuntimeEffort, fast: run.RuntimeFast}
	v := value
	switch field {
	case "effort":
		snap.effort = &v
		if agyEffortModel != nil && snap.model != nil {
			snap.model = agyEffortModel
		}
	case "model":
		snap.model = &v
	default:
		return liveApplyReceipt{}, "not_a_single_field"
	}
	if field == "model" && bot.Kind == "grok" {
		if e, ok := trimmedOpt(bot.Effort); ok {
			le := asciiLower(e)
			snap.effort = &le
		}
	}
	slog.Info("applied live via slash command", "bot_id", botID, "line", line)
	return liveApplyReceipt{runID: run.ID, botID: botID, snapshot: snap}, ""
}

func grokReadback(bot db.Bot, field, screen string) string {
	if bot.Kind != "grok" {
		return ""
	}
	if field == "model" {
		if m, ok := trimmedOpt(bot.Model); ok {
			want := runaux.CanonicalModel("grok", m)
			if got, ok := grokModelFromScreen(screen); !ok || got != want {
				return "grok_model_readback_mismatch"
			}
		}
	}
	if field == "effort" || field == "model" {
		if want, ok := trimmedOpt(bot.Effort); ok && runaux.GrokEffortFromScreen(screen) != asciiLower(want) {
			return "grok_effort_readback_mismatch"
		}
	}
	return ""
}

func hasAny(fields []string, want ...string) bool {
	for _, f := range fields {
		for _, w := range want {
			if f == w {
				return true
			}
		}
	}
	return false
}

func fieldNames(fields []string) string {
	var parts []string
	for _, f := range fields {
		switch f {
		case "model":
			parts = append(parts, "模型")
		case "effort":
			parts = append(parts, "強度")
		case "fast":
			parts = append(parts, "fast")
		}
	}
	return strings.Join(parts, "、")
}

func (s *Slash) interruptAndApply(ctx context.Context, bot db.Bot, run db.Run, fields []string, interrupted *bool) (liveApplyReceipt, string) {
	busy := "codex: " + string(live.ReasonBusyNotReady)
	pane, ok := trimmedPane(run)
	if !ok {
		return liveApplyReceipt{}, "slash_gate: no_pane"
	}
	turn, err := readInFlight(ctx, s.d.Store, run.ID)
	if err != nil || turn == nil {
		return liveApplyReceipt{}, busy
	}
	if turn.Delivery != "ok" || s.d.Interrupt.Owes(ports.BotID(bot.ID), ports.TurnID(turn.ID)) {
		return liveApplyReceipt{}, busy
	}
	held, unreadable, err := s.d.Maintenance.WindowHeld(ctx)
	if err != nil || held != nil || unreadable != nil {
		return liveApplyReceipt{}, busy
	}
	c, err := s.d.Runs.ClientForRun(ctx, run)
	if err != nil {
		return liveApplyReceipt{}, "no_herdr_client"
	}
	if err := s.MarkPaneTyped(ctx, run.ID); err != nil {
		return liveApplyReceipt{}, err.Error()
	}
	if err := s.d.Codex.InterruptForApply(ctx, c, pane); err != nil {
		return liveApplyReceipt{}, "codex: " + err.Error()
	}
	*interrupted = true
	wasFast := boolPtrFromFast(run.RuntimeFast)
	running := s.d.Codex.RunningVersion(run)
	defEffort := s.d.Codex.ModelDefaultEffort(ctx, bot, run.RuntimeModel)
	seen, applyErr := s.d.Codex.Apply(ctx, c, pane, codexSettings(bot), wasFast, fields, running, defEffort)
	resumeErr := s.d.Codex.SendResume(ctx, c, pane)
	slog.Info("codex live apply interrupted the turn", "bot_id", bot.ID, "fields", fields, "applied", applyErr, "resumed", resumeErr)
	what := fieldNames(fields)
	if resumeErr != nil {
		note := fmt.Sprintf("改%s時已按 Esc 停下這個回合，但接著跑的 `%s` 沒能送出（%v）；回合到此為止，請到終端輸入 continue 或重新下指令。", what, live.ResumeText, resumeErr)
		if err := s.d.Interrupt.CloseTurn(ctx, ports.BotID(bot.ID), ports.RunID(run.ID), ports.TurnID(turn.ID), note); err != nil {
			slog.Warn("could not close the turn after a failed resume", "bot_id", bot.ID, "turn", turn.ID, "error", err)
		}
	} else {
		note := fmt.Sprintf("改%s：已按 Esc 停下這個回合、套用新設定，並送出 `%s` 接著跑。", what, live.ResumeText)
		if applyErr != nil {
			note = fmt.Sprintf("改%s：已按 Esc 停下這個回合，但新設定沒套上（%v），已送出 `%s` 接著跑；設定需重啟才會生效。", what, applyErr, live.ResumeText)
		}
		if _, err := s.recordSupplement(ctx, bot.ID, run.ID, live.ResumeText); err != nil {
			slog.Warn("the resume text was typed but could not be recorded as a supplement", "bot_id", bot.ID, "error", err)
		}
		tid := turn.ID
		if _, err := s.d.Messages.Insert(ctx, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &tid, Role: "system", Content: note, Source: "system"}); err != nil {
			slog.Warn("could not write the interrupted-apply note", "bot_id", bot.ID, "error", err)
		}
	}
	if applyErr != nil {
		return liveApplyReceipt{}, "codex: " + applyErr.Error()
	}
	return receiptFrom(run.ID, bot.ID, seen), ""
}

func (s *Slash) settle(ctx context.Context, d time.Duration) error {
	return s.d.Clock.Sleep(ctx, paneSettle(d, s.d.Fast))
}

func (s *Slash) readText(ctx context.Context, c Client, pane string, lines uint32) (string, error) {
	r, err := c.PaneRead(ctx, pane, "visible", lines)
	if err != nil {
		return "", err
	}
	return r.Text, nil
}

func (s *Slash) sendSlashLine(ctx context.Context, c Client, pane, line string) error {
	if err := c.PaneSendText(ctx, pane, line); err != nil {
		return lcUp(err)
	}
	if err := s.settle(ctx, slashTypeSettle); err != nil {
		return err
	}
	if err := c.PaneSendKeys(ctx, pane, []string{"Enter"}); err != nil {
		return lcUp(err)
	}
	if err := s.settle(ctx, slashEnterSettle); err != nil {
		return err
	}
	if s.afterEnter != nil {
		s.afterEnter(pane)
	}
	screen, err := s.readText(ctx, c, pane, 60)
	if err != nil {
		return lcUp(err)
	}
	if !tuiprompts.IsSwitchModelDialog(screen) {
		return nil
	}
	if s.beforeConfirm != nil {
		s.beforeConfirm(pane)
	}
	latest, err := s.readText(ctx, c, pane, 60)
	if err != nil {
		return lcUp(err)
	}
	if !tuiprompts.IsSwitchModelDialog(latest) {
		return nil
	}
	slog.Info("claude asked to confirm the model switch; answering Yes", "pane_id", pane, "line", line)
	if err := c.PaneSendKeys(ctx, pane, []string{"1"}); err != nil {
		return lcUp(err)
	}
	if err := s.settle(ctx, slashAnswerSettle); err != nil {
		return err
	}
	if s.afterAnswer != nil {
		s.afterAnswer(pane)
	}
	screen, err = s.readText(ctx, c, pane, 60)
	if err != nil {
		return lcUp(err)
	}
	if !tuiprompts.IsSwitchModelDialog(screen) {
		return nil
	}
	_ = c.PaneSendKeys(ctx, pane, []string{"Escape"})
	slog.Warn("model-switch confirmation would not close; backed out with Esc", "pane_id", pane, "line", line)
	return lcUpstream(switchModelStuckMs)
}

func (s *Slash) waitComposerSettled(ctx context.Context, c Client, pane, kind string) (*string, error) {
	deadline := s.d.Clock.MonoNow() + ports.MonoTime(slashSettleMax)
	var prev *string
	for {
		if s.beforeSettle != nil {
			s.beforeSettle(pane)
		}
		screen, err := s.readText(ctx, c, pane, 60)
		if err != nil {
			return nil, lcUp(err)
		}
		if ComposerSettled(kind, prev, screen) {
			return &screen, nil
		}
		if s.d.Clock.MonoNow() >= deadline {
			return nil, nil
		}
		p := screen
		prev = &p
		if err := s.d.Clock.Sleep(ctx, slashSettlePoll); err != nil {
			return nil, err
		}
	}
}

type LoginOut struct {
	RunID   string `json:"run_id"`
	Kind    string `json:"kind"`
	Command string `json:"command"`
}

func (s *Slash) gatedTyping(ctx context.Context, botID string, command func(kind string) (string, bool), unsupported, what string) (LoginOut, error) {
	g, ctx, cancel, err := s.lock(ctx, botID)
	if err != nil {
		return LoginOut{}, err
	}
	defer g.Unlock()
	defer cancel()
	bot, err := readBot(ctx, s.d.Store, botID)
	if err != nil {
		return LoginOut{}, lcUp(err)
	}
	if bot == nil {
		return LoginOut{}, lcNotFound("bot")
	}
	line, ok := command(bot.Kind)
	if !ok {
		return LoginOut{}, lcBadValue(map[string]any{"error": unsupported, "kind": bot.Kind, "message": fmt.Sprintf("%s has no %s", bot.Kind, what)})
	}
	run, err := readActiveRun(ctx, s.d.Store, botID)
	if err != nil {
		return LoginOut{}, lcUp(err)
	}
	if run == nil {
		return LoginOut{}, lcConflict(SlashNotRunning.Reason(), map[string]any{"bot_id": botID})
	}
	turn, err := readInFlight(ctx, s.d.Store, run.ID)
	if err != nil {
		return LoginOut{}, lcUp(err)
	}
	pane, blocked := SlashGate(*run, turn != nil)
	if blocked != SlashOK {
		return LoginOut{}, lcConflict(blocked.Reason(), map[string]any{"bot_id": botID, "run_id": run.ID})
	}
	c, err := s.d.Runs.ClientForRun(ctx, *run)
	if err != nil {
		return LoginOut{}, err
	}
	if err := s.MarkPaneTyped(ctx, run.ID); err != nil {
		return LoginOut{}, lcUpstream(err.Error())
	}
	if err := s.sendSlashLine(ctx, c, pane, line); err != nil {
		return LoginOut{}, err
	}
	slog.Info("sent "+line, "bot_id", botID, "kind", bot.Kind)
	return LoginOut{RunID: run.ID, Kind: bot.Kind, Command: line}, nil
}

func (s *Slash) Login(ctx context.Context, botID string) (LoginOut, error) {
	return s.gatedTyping(ctx, botID, LoginSlashCommand, "login_unsupported", "in-session login command")
}

func (s *Slash) Compact(ctx context.Context, botID string, expectedRunID *string) (LoginOut, error) {
	g, ctx, cancel, err := s.lock(ctx, botID)
	if err != nil {
		return LoginOut{}, err
	}
	defer g.Unlock()
	defer cancel()
	return s.CompactLocked(ctx, g, botID, expectedRunID)
}

func (s *Slash) CompactLocked(ctx context.Context, guard ports.BotLockGuard, botID string, expectedRunID *string) (LoginOut, error) {
	if guard == nil || botID == "" {
		return LoginOut{}, lcNotFound("bot")
	}
	if err := ownLock(guard, botID); err != nil {
		return LoginOut{}, err
	}
	detached, cancel, derr := detachAfterLock(ctx)
	if derr != nil {
		return LoginOut{}, lcUp(derr)
	}
	defer cancel()
	ctx = detached
	bot, err := readBot(ctx, s.d.Store, botID)
	if err != nil {
		return LoginOut{}, lcUp(err)
	}
	if bot == nil {
		return LoginOut{}, lcNotFound("bot")
	}
	line, ok := CompactSlashCommand(bot.Kind)
	if !ok {
		return LoginOut{}, lcBadValue(map[string]any{"error": "compact_unsupported", "kind": bot.Kind, "message": bot.Kind + " has no /compact command"})
	}
	run, err := readActiveRun(ctx, s.d.Store, botID)
	if err != nil {
		return LoginOut{}, lcUp(err)
	}
	if run == nil {
		return LoginOut{}, lcConflict(SlashNotRunning.Reason(), map[string]any{"bot_id": botID})
	}
	superseded := func(want string) *ports.LcError {
		return lcConflict("superseded_run", map[string]any{"expected_run_id": want, "run_id": run.ID, "agent_status": run.AgentStatus})
	}
	if kinds.IsAPI(bot.Kind) {
		if expectedRunID != nil {
			if run.ID != *expectedRunID || run.AgentStatus != "idle" {
				return LoginOut{}, superseded(*expectedRunID)
			}
		} else if run.AgentStatus != "idle" {
			return LoginOut{}, lcConflict("busy", map[string]any{"bot_id": botID, "run_id": run.ID, "agent_status": run.AgentStatus})
		}
		turn, err := readInFlight(ctx, s.d.Store, run.ID)
		if err != nil {
			return LoginOut{}, lcUp(err)
		}
		if turn != nil {
			return LoginOut{}, lcConflict("turn_in_flight", map[string]any{"bot_id": botID, "run_id": run.ID})
		}
		if err := s.d.API.APINativePrompt(ctx, ports.BotID(botID), line, db.NewULID()); err != nil {
			return LoginOut{}, lcConflict("prompt_failed", map[string]any{"bot_id": botID, "error": err.Error()})
		}
		slog.Info("sent /compact via api_native_prompt", "bot_id", botID, "kind", bot.Kind)
		return LoginOut{RunID: run.ID, Kind: bot.Kind, Command: line}, nil
	}
	if expectedRunID != nil && (run.ID != *expectedRunID || run.AgentStatus != "idle") {
		return LoginOut{}, superseded(*expectedRunID)
	}
	turn, err := readInFlight(ctx, s.d.Store, run.ID)
	if err != nil {
		return LoginOut{}, lcUp(err)
	}
	pane, blocked := SlashGate(*run, turn != nil)
	if blocked != SlashOK {
		return LoginOut{}, lcConflict(blocked.Reason(), map[string]any{"bot_id": botID, "run_id": run.ID})
	}
	c, err := s.d.Runs.ClientForRun(ctx, *run)
	if err != nil {
		return LoginOut{}, err
	}
	if bot.Kind == "agy" {
		screen, err := c.ReadStyled(ctx, pane, delivery.ScanSource, delivery.DeliverScanLines)
		if err != nil {
			return LoginOut{}, lcUp(err)
		}
		if reason, ok := s.d.Agy.BlockingDialog(screen); ok {
			return LoginOut{}, lcConflict(reason, map[string]any{"bot_id": botID, "run_id": run.ID})
		}
		if s.d.Agy.IsBusy(screen) {
			return LoginOut{}, lcConflict(SlashAgentBusy.Reason(), map[string]any{"bot_id": botID, "run_id": run.ID})
		}
		switch s.agyBoxState(screen) {
		case composer.BoxNonEmpty:
			return LoginOut{}, lcConflict("composer_busy", map[string]any{"bot_id": botID, "run_id": run.ID})
		case composer.BoxUnready:
			return LoginOut{}, lcConflict("composer_unreadable", map[string]any{"bot_id": botID, "run_id": run.ID})
		case composer.BoxEmpty:
		}
	}
	if bot.Kind == "codex" {
		screen, err := c.ReadStyled(ctx, pane, delivery.ScanSource, delivery.DeliverScanLines)
		if err != nil {
			return LoginOut{}, lcUp(err)
		}
		if reason := codexCompactBlocked(screen); reason != "" {
			return LoginOut{}, lcConflict(reason, map[string]any{"bot_id": botID, "run_id": run.ID})
		}
	}
	if err := s.MarkPaneTyped(ctx, run.ID); err != nil {
		return LoginOut{}, lcUpstream(err.Error())
	}
	tid := ""
	if bot.Kind == "codex" {
		conv, err := db.EnsureConversationID(ctx, s.d.Store, botID)
		if err != nil {
			return LoginOut{}, lcUp(err)
		}
		tid = db.NewULID()
		if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, compactTurnSQL, tid, conv, run.ID, line, db.Now())
			return err
		}); err != nil {
			return LoginOut{}, lcUp(err)
		}
	}
	if err := s.sendSlashLine(ctx, c, pane, line); err != nil {
		if tid != "" {
			s.dropCompactTurn(context.WithoutCancel(ctx), tid)
		}
		return LoginOut{}, err
	}
	if tid != "" {
		s.d.Messages.EmitTurn(ctx, ports.TurnID(tid))
		s.d.Progress.ArmProgress(ctx, ports.RunID(run.ID), ports.BotID(botID), ports.TurnID(tid))
	}
	slog.Info("sent /compact", "bot_id", botID, "kind", bot.Kind)
	return LoginOut{RunID: run.ID, Kind: bot.Kind, Command: line}, nil
}

func codexCompactBlocked(screen string) string {
	plain := composer.StripANSI(screen)
	if delivery.CodexDialogOpen(plain) || tuiprompts.AwaitsMenuChoice(plain) {
		return "dialog_open"
	}
	if delivery.CodexHasQueuedFollowup(plain) {
		return "composer_busy"
	}
	switch composer.BoxStateFor("codex", screen) {
	case composer.BoxNonEmpty:
		return "composer_busy"
	case composer.BoxUnready:
		return "composer_unreadable"
	case composer.BoxEmpty:
	}
	return ""
}

func (s *Slash) dropCompactTurn(ctx context.Context, tid string) {
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, dropCompactTurnSQL, tid)
		return err
	}); err != nil {
		slog.Warn("could not drop the turn of a /compact that was not sent", "turn", tid, "error", err)
	}
}

func (s *Slash) agyBoxState(screen string) composer.BoxState {
	if _, ok := s.d.Agy.BlockingDialog(screen); ok {
		return composer.BoxUnready
	}
	return composer.BoxStateFor("agy", screen)
}

func (s *Slash) SendText(ctx context.Context, botID, text string, enter bool, expectRunID *string) error {
	_, err := s.SendTextRecorded(ctx, botID, text, enter, expectRunID, false)
	return err
}

func (s *Slash) ApplyGrokStartupEffort(context.Context, db.Bot, string, string, Client) error {
	return nil
}
