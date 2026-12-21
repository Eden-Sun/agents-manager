package runtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
)

const (
	localHost = "local"

	sqlStartActiveRun = "SELECT id FROM runs WHERE bot_id=? AND state IN ('starting','running') LIMIT 1"
	sqlStartSession   = "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL"
	sqlStartInsertRun = "INSERT INTO runs(id,bot_id,state,agent_status,started_at,host) SELECT ?,b.id,'starting','unknown',?,'local' FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND b.managed_by!='child' AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.bot_id=b.id AND r.state IN ('starting','running','stopping'))"
	sqlStartRunExists = "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=?)"

	startGuardTimeout = 3 * time.Second
)

type StartLimits struct {
	MaxOutputTokens     int64
	MaxTurnCostMicrousd int64
}

type StartPreflight interface {
	HostConnected(ctx context.Context, host string) bool
	Limits(ctx context.Context, bot db.Bot) (StartLimits, string)
	SandboxAvailable(ctx context.Context) bool
	KeyReady(ctx context.Context, bot db.Bot, project db.Project, limits StartLimits) string
}

type StartErrorKind int

const (
	StartUnconfirmed StartErrorKind = iota
	StartClearedButUnconfirmed
	StartRefused
	StartModelChanged
	StartActiveRun
)

type StartError struct {
	Kind     StartErrorKind
	Reason   string
	From, To string
	RunID    string
}

func (e StartError) Error() string {
	switch e.Kind {
	case StartRefused:
		return e.Reason
	case StartModelChanged:
		return "api_model_changed"
	case StartActiveRun:
		return "api_run_already_active"
	case StartClearedButUnconfirmed:
		return "api_native_start_cleared_but_unconfirmed"
	case StartUnconfirmed:
	}
	return "api_native_start_unconfirmed"
}

var startUnconfirmed = StartError{Kind: StartUnconfirmed}

func startRefused(reason string) StartError { return StartError{Kind: StartRefused, Reason: reason} }

type StartMode struct {
	Fresh    *FreshTarget
	Required bool
}

type StartResult struct {
	RunID   string
	Resumed bool
}

type startOut struct {
	res StartResult
	err error
}

func refusedStep(bot, step string) {
	slog.Warn("api native start not confirmed", "bot", bot, "step", step)
}

func failedStep(bot, step string, err any) {
	slog.Warn("api native start not confirmed", "bot", bot, "step", step, "error", err)
}

func (n *Native) Start(ctx context.Context, bot string, mode StartMode) (StartResult, error) {
	if !n.ready() {
		return StartResult{}, startUnconfirmed
	}
	out := detached(n, ctx, startOut{err: startUnconfirmed}, func(ctx context.Context) startOut {
		res, err := n.startBody(ctx, bot, mode)
		return startOut{res, err}
	})
	return out.res, out.err
}

func (n *Native) startBody(ctx context.Context, bot string, mode StartMode) (StartResult, error) {
	rt := n.deps.Runtime
	if !rt.Ready() || rt.ShuttingDown() {
		refusedStep(bot, "startup_gate_not_ready_or_shutdown")
		return StartResult{}, startUnconfirmed
	}
	lock, err := n.acquire(ctx, bot)
	if err != nil {
		failedStep(bot, "bot_lock", err)
		return StartResult{}, startUnconfirmed
	}
	defer lock.Unlock()
	if rt.ExplicitRetireQuarantined(bot) {
		refusedStep(bot, "retire_quarantined")
		return StartResult{}, startUnconfirmed
	}
	if mode.Fresh == nil && !mode.Required {
		var run string
		var found bool
		if rerr := n.deps.Store.Read(func(q db.CoreConn) error {
			found, err = scanRow(ctx, q, sqlStartActiveRun, []any{bot}, &run)
			return nil
		}); rerr != nil || err != nil {
			failedStep(bot, "active_run_lookup", err)
			return StartResult{}, startUnconfirmed
		}
		if found {
			slog.Info("api native start: run already active, reusing it", "bot", bot, "run_id", run)
			return StartResult{}, StartError{Kind: StartActiveRun, RunID: run}
		}
	}
	if err := n.dependenciesReady(ctx, bot); err != nil {
		return StartResult{}, err
	}
	cleared, required := false, mode.Required
	if mode.Fresh != nil {
		if err := n.retireLocked(ctx, lock, *mode.Fresh); err != nil {
			failedStep(bot, "fresh_retire", err)
			return StartResult{}, startUnconfirmed
		}
		cleared, required = true, false
	}
	res, err := n.createRun(ctx, bot, required, cleared)
	var se StartError
	if err != nil && cleared && errors.As(err, &se) && se.Kind == StartUnconfirmed {
		return StartResult{}, StartError{Kind: StartClearedButUnconfirmed}
	}
	return res, err
}

func (n *Native) dependenciesReady(ctx context.Context, botID string) error {
	rt := n.deps.Runtime
	gctx, cancel := context.WithTimeout(ctx, startGuardTimeout)
	defer cancel()
	stop := context.AfterFunc(rt.shutdown, cancel)
	defer stop()
	release, err := rt.BotGate(gctx, botID)
	if err != nil {
		slog.Warn("api native start not confirmed: bot gate busy for 3s", "bot", botID)
		return startUnconfirmed
	}
	defer release()
	if rt.ShuttingDown() {
		return startUnconfirmed
	}
	if !rt.Ready() || rt.ExplicitRetireQuarantined(botID) {
		slog.Warn("api native start not confirmed: startup gate not ready or bot quarantined", "bot", botID)
		return startUnconfirmed
	}
	var bot *db.Bot
	var project *db.Project
	if err := n.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil {
			return err
		}
		project, err = db.Fetch[db.Project](ctx, q, bot.ProjectID)
		return err
	}); err != nil {
		slog.Warn("api native start not confirmed: bot or project lookup failed", "bot", botID, "error", err)
		return startUnconfirmed
	}
	if bot == nil || !kinds.IsAPI(bot.Kind) || bot.DeletedAt != nil {
		slog.Warn("api native start not confirmed: bot missing, deleted or not claude-api", "bot", botID)
		return startUnconfirmed
	}
	if project == nil || project.DeletedAt != nil || project.HandedOffTo != nil {
		slog.Warn("api native start not confirmed: project missing, deleted or handed off", "bot", botID)
		return startUnconfirmed
	}
	pre := n.deps.Preflight
	remote := project.Host != localHost
	if remote && !pre.HostConnected(ctx, project.Host) {
		return startRefused("api_bot_host_offline")
	}
	limits, reason := pre.Limits(ctx, *bot)
	if reason != "" {
		return startRefused(reason)
	}
	if !rt.hasDeps.Load() {
		openai := bot.Kind == kinds.OpenAIAPI
		factor := int64(1)
		model := config.APIBotModel
		if bot.Model != nil {
			model = *bot.Model
		}
		if bot.Fast != 0 && (openai || config.APIBotFastSupported(model)) {
			factor = 2
		}
		reserve := (32_768*5 + limits.MaxOutputTokens*20) * factor
		if !openai && limits.MaxTurnCostMicrousd < reserve {
			return startRefused("api_bot_turn_cost_cap_too_low")
		}
		if !remote && !pre.SandboxAvailable(ctx) {
			return startRefused("api_bot_sandbox_unavailable")
		}
		if reason := pre.KeyReady(ctx, *bot, *project, limits); reason != "" {
			return startRefused(reason)
		}
	}
	return nil
}

func (n *Native) createRun(ctx context.Context, bot string, required, cleared bool) (StartResult, error) {
	rt := n.deps.Runtime
	if !rt.Ready() || rt.ShuttingDown() || rt.ExplicitRetireQuarantined(bot) {
		refusedStep(bot, "gate_not_ready_or_quarantined")
		return StartResult{}, startUnconfirmed
	}
	id := db.NewULID()
	gctx, cancel := context.WithTimeout(ctx, startGuardTimeout)
	defer cancel()
	stop := context.AfterFunc(rt.shutdown, cancel)
	defer stop()
	guard, err := rt.NativeStartGuard(gctx, RunKey{BotID: bot, RunID: id})
	switch {
	case rt.ShuttingDown():
		if guard != nil {
			guard.Release()
		}
		refusedStep(bot, "shutdown")
		return StartResult{}, startUnconfirmed
	case err != nil && gctx.Err() != nil:
		refusedStep(bot, "start_guard_timeout")
		return StartResult{}, startUnconfirmed
	case err != nil:
		failedStep(bot, "start_guard_busy", err)
		return StartResult{}, startUnconfirmed
	}
	defer guard.Release()
	errShutdown := errors.New("shutdown before commit")
	var stepErr error
	resumed := false
	werr := n.deps.Store.Write(ctx, func(q db.CoreConn) error {
		var owner *string
		found, err := scanRow(ctx, q, sqlStartSession, []any{bot}, &owner)
		if err != nil {
			failedStep(bot, "read_session", err)
			stepErr = startUnconfirmed
			return stepErr
		}
		switch {
		case found && owner != nil && !cleared:
			if _, err := ProveResumeOn(ctx, q, bot, *owner, nil); err != nil {
				stepErr = startProofError(bot, err)
				return stepErr
			}
			resumed = true
		case !found && !required:
		default:
			refusedStep(bot, "resume_required_without_session_or_orphan_session")
			stepErr = startUnconfirmed
			return stepErr
		}
		res, err := q.ExecContext(ctx, sqlStartInsertRun, id, db.Now(), bot)
		if err != nil {
			failedStep(bot, "insert_run", err)
			stepErr = startUnconfirmed
			return stepErr
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			refusedStep(bot, "run_insert_matched_no_row")
			stepErr = startUnconfirmed
			return stepErr
		}
		idle := "idle"
		if moved, err := runstate.Transition(ctx, q, id, []string{"starting"}, "running", &idle); err != nil || moved != runstate.Applied {
			refusedStep(bot, "run_transition_not_applied")
			stepErr = startUnconfirmed
			return stepErr
		}
		if rt.ShuttingDown() {
			stepErr = errShutdown
			return stepErr
		}
		return nil
	})
	switch {
	case stepErr == errShutdown:
		return StartResult{}, startUnconfirmed
	case stepErr != nil:
		return StartResult{}, stepErr
	case werr != nil:
		_ = n.deps.Store.Read(func(q db.CoreConn) error {
			var exists bool
			_, _ = scanRow(ctx, q, sqlStartRunExists, []any{id, bot}, &exists)
			return nil
		})
		failedStep(bot, "commit", werr)
		return StartResult{}, startUnconfirmed
	}
	return StartResult{RunID: id, Resumed: resumed}, nil
}

func startProofError(bot string, err error) error {
	var pe ResumeProofError
	if !errors.As(err, &pe) {
		failedStep(bot, "resume_proof", "unconfirmed")
		return startUnconfirmed
	}
	switch pe.Kind {
	case ResumeModelChanged:
		refusedStep(bot, "resume_proof:api_model_changed")
		return StartError{Kind: StartModelChanged, From: pe.From, To: pe.To}
	case ResumeContextUnsettled, ResumeSessionExpired, ResumeCheckpointTooLarge, ResumeReceiptUnsettled:
		reason, _ := pe.StableReason()
		refusedStep(bot, "resume_proof:"+reason)
		return startRefused(reason)
	case ResumeUnconfirmed:
	}
	failedStep(bot, "resume_proof", "unconfirmed")
	return startUnconfirmed
}
