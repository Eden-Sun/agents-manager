package spawnwire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core/pricing"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	OpenAIDefaultModel = "gpt-6.2-astra"

	sqlPrompt           = "SELECT prompt_text FROM turns WHERE id=? AND run_id=? AND status='in_flight'"
	sqlCacheTTL         = "SELECT cache_ttl_secs FROM turns WHERE id=?"
	sqlQueueClass       = "SELECT queue_class FROM turns WHERE id=?"
	sqlScheduled        = "SELECT EXISTS(SELECT 1 FROM schedule_occurrences WHERE turn_id=?) OR EXISTS(SELECT 1 FROM schedule_attempts WHERE turn_id=?)"
	sqlAttachments      = "SELECT attachments_json FROM messages WHERE turn_id=? AND role='user' ORDER BY id ASC LIMIT 1"
	sqlSameConversation = "SELECT EXISTS(SELECT 1 FROM turns old JOIN turns next ON next.conversation_id=old.conversation_id WHERE old.id=? AND old.run_id=? AND next.id=? AND next.run_id=? AND next.status='in_flight' AND (next.delivery='ok' OR (? AND next.delivery='pending')))"
	sqlSessionExists    = "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL)"
	sqlSessionOwner     = "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL"
	sqlAdmitDelivery    = "UPDATE turns SET delivery='ok',delivery_verified=1 WHERE id=? AND run_id=? AND status='in_flight' AND delivery='pending' AND EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id JOIN conversations c ON c.id=turns.conversation_id AND c.bot_id=b.id WHERE r.id=turns.run_id AND r.id=? AND r.bot_id=? AND r.state='running' AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND b.cwd IS ? AND p.path=?)"
	sqlAdmitReadback    = "SELECT EXISTS(SELECT 1 FROM turns t JOIN runs r ON r.id=t.run_id JOIN conversations c ON c.id=t.conversation_id WHERE t.id=? AND r.id=? AND r.bot_id=? AND c.bot_id=r.bot_id AND t.delivery='ok')"
	sqlFailPending      = "UPDATE turns SET status='failed', delivery='failed', start_error=?, completed_at=? WHERE id=? AND run_id=? AND status='in_flight' AND delivery='pending' AND EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id WHERE r.id=turns.run_id AND r.id=? AND r.bot_id=? AND r.state='running' AND b.deleted_at IS NULL)"
)

type Deps struct {
	Runtime        *runtime.Runtime
	Store          *db.CoreStore
	Config         func(ctx context.Context) (config.Config, error)
	ReadKey        func(ctx context.Context, path string) (string, error)
	HTTP           ports.APIHTTPPort
	Clock          ports.Clock
	Tools          func(ctx context.Context, bot db.Bot, project db.Project, limits config.APIBotLimits) (runner.Tools, error)
	SystemText     func(ctx context.Context, bot db.Bot, project db.Project, agentName string) string
	WebAccess      func(ctx context.Context, cfg config.Config, bot db.Bot, project db.Project) (search, fetch bool)
	ReadAttachment func(ctx context.Context, id string) (mime string, data []byte, err error)
	Events         runner.Events
	Progress       runner.ProgressSink
	Hooks          Hooks
}

type Hooks struct {
	DeliveryLostAck func(turn string) bool
}

type owner struct {
	cwd  *string
	path string
}

type Ports struct {
	d      Deps
	mu     sync.Mutex
	owners map[runtime.FullKey]owner
}

var _ runtime.SpawnPorts = (*Ports)(nil)

func (*Ports) String() string { return "Ports(<ports>)" }

func (*Ports) GoString() string { return "spawnwire.Ports(<ports>)" }

func (*Ports) LogValue() slog.Value { return slog.StringValue("Ports(<ports>)") }

func (Deps) String() string { return "Deps(<ports>)" }

func (Deps) GoString() string { return "spawnwire.Deps(<ports>)" }

func (Deps) LogValue() slog.Value { return slog.StringValue("Deps(<ports>)") }

func (Hooks) String() string { return "Hooks(<ports>)" }

func (Hooks) GoString() string { return "spawnwire.Hooks(<ports>)" }

func (Hooks) LogValue() slog.Value { return slog.StringValue("Hooks(<ports>)") }

func New(d Deps) (*Ports, error) {
	if d.Runtime == nil || d.Store == nil || d.Config == nil || d.ReadKey == nil || d.HTTP == nil || d.Clock == nil || d.Tools == nil ||
		d.SystemText == nil || d.WebAccess == nil || d.ReadAttachment == nil || d.Events == nil {
		return nil, errors.New("spawnwire.New：Deps 除 Progress、Hooks 外每個欄位都必填")
	}
	return &Ports{d: d, owners: map[runtime.FullKey]owner{}}, nil
}

func (p *Ports) Events() runner.Events { return p.d.Events }

func (p *Ports) Clock() ports.Clock { return p.d.Clock }

func (p *Ports) Progress() runner.ProgressSink { return p.d.Progress }

func (p *Ports) scalar(ctx context.Context, query string, args []any, dest any) (bool, error) {
	found := false
	err := p.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(dest); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return found, err
}

type validated struct {
	bot     db.Bot
	project db.Project
	run     db.Run
	prompt  string
}

func (p *Ports) validatedTurn(ctx context.Context, key runtime.FullKey) (validated, error) {
	var v validated
	var bot *db.Bot
	var project *db.Project
	var run *db.Run
	fetch := func(fn func(q db.CoreConn) error) error {
		if p.d.Store.Read(fn) != nil {
			return stop.APIUpstream
		}
		return nil
	}
	if err := fetch(func(q db.CoreConn) (err error) { bot, err = db.Fetch[db.Bot](ctx, q, key.BotID); return }); err != nil {
		return v, err
	}
	if bot == nil || bot.DeletedAt != nil || !kinds.IsAPI(bot.Kind) {
		return v, stop.APIIdentityMismatch
	}
	if err := fetch(func(q db.CoreConn) (err error) { project, err = db.Fetch[db.Project](ctx, q, bot.ProjectID); return }); err != nil {
		return v, err
	}
	if project == nil || project.DeletedAt != nil || project.HandedOffTo != nil {
		return v, stop.APIIdentityMismatch
	}
	if err := fetch(func(q db.CoreConn) (err error) { run, err = db.Fetch[db.Run](ctx, q, key.RunID); return }); err != nil {
		return v, err
	}
	if run == nil || run.BotID != key.BotID || run.State != "running" {
		return v, stop.APIIdentityMismatch
	}
	var prompt sql.NullString
	found, err := p.scalar(ctx, sqlPrompt, []any{key.TurnID, key.RunID}, &prompt)
	if err != nil {
		return v, stop.APIUpstream
	}
	if !found || strings.TrimSpace(prompt.String) == "" {
		return v, stop.APIIdentityMismatch
	}
	return validated{bot: *bot, project: *project, run: *run, prompt: prompt.String}, nil
}

func (p *Ports) Plan(ctx context.Context, key runtime.FullKey, native bool) (runtime.TurnPlan, error) {
	v, err := p.validatedTurn(ctx, key)
	if err != nil {
		return runtime.TurnPlan{}, err
	}
	var ttl sql.NullInt64
	found, err := p.scalar(ctx, sqlCacheTTL, []any{key.TurnID}, &ttl)
	if err != nil {
		return runtime.TurnPlan{}, stop.APIUpstream
	}
	cacheTTL := int64(300)
	if found && ttl.Valid {
		cacheTTL = ttl.Int64
	}
	plan := runtime.TurnPlan{OpenAI: v.bot.Kind == kinds.OpenAIAPI, Prompt: v.prompt}
	if err := p.rest(ctx, key, native, v, cacheTTL, &plan); err != nil {
		return runtime.TurnPlan{Deferred: err}, nil
	}
	p.mu.Lock()
	p.owners[key] = owner{cwd: v.bot.Cwd, path: v.project.Path}
	p.mu.Unlock()
	return plan, nil
}

func (p *Ports) rest(ctx context.Context, key runtime.FullKey, native bool, v validated, cacheTTL int64, plan *runtime.TurnPlan) error {
	cfg, err := p.d.Config(ctx)
	if err != nil {
		return stop.APIUpstream
	}
	openaiKind := plan.OpenAI
	var limits *config.APIBotLimits
	var capUSD *float64
	var capSince *string
	if openaiKind {
		limits, err = cfg.OpenAIAPI.APIBot.Validated(cfg.OpenAIAPI.Enabled)
		capUSD, capSince = cfg.OpenAIAPI.APIBot.TotalCapUSD, cfg.OpenAIAPI.APIBot.TotalCapSince
	} else {
		limits, err = cfg.ClaudeAPI.APIBot.Validated(cfg.ClaudeAPI.Enabled)
		capUSD, capSince = cfg.ClaudeAPI.APIBot.TotalCapUSD, cfg.ClaudeAPI.APIBot.TotalCapSince
	}
	if err != nil || limits == nil {
		return stop.APIUpstream
	}
	tools, err := p.d.Tools(ctx, v.bot, v.project, *limits)
	if err != nil || tools == nil {
		return stop.APIUpstream
	}
	if v.bot.Effort == nil {
		return stop.APIUpstream
	}
	search, fetch := p.d.WebAccess(ctx, cfg, v.bot, v.project)
	model := config.APIBotModel
	if v.bot.Model != nil {
		model = *v.bot.Model
	}
	options := core.Options{
		Model: model, Effort: *v.bot.Effort, Fast: v.bot.Fast != 0, MaxTokens: limits.MaxOutputTokens,
		CompactAtInputTokens: limits.CompactAtInputTokens, ClearToolUsesAtInputTokens: limits.ClearToolUsesAtInputTokens,
		ClearToolUsesKeep: limits.ClearToolUsesKeep, ClearToolUsesClearAtLeast: limits.ClearToolUsesClearAtLeast,
		CacheTTL1h: cacheTTL == 3600, WebSearch: search, WebFetch: fetch,
	}
	var newProvider func() (core.Provider, error)
	var endpoint string
	if openaiKind {
		model = OpenAIDefaultModel
		if v.bot.Model != nil {
			model = *v.bot.Model
		}
		session := core.SessionOptions{Model: model, Effort: options.Effort, MaxOutputTokens: limits.MaxOutputTokens}
		newProvider = func() (core.Provider, error) {
			return runner.ForID(openai.ID, session, openai.OpenAiQuote{}, p.d.HTTP, p.d.Clock)
		}
		endpoint = openai.OfficialEndpoint
	} else {
		session := anthropic.SessionOptions(options)
		newProvider = func() (core.Provider, error) {
			return runner.ForID(anthropic.ID, session, pricing.DirectGlobal{}, p.d.HTTP, p.d.Clock)
		}
		endpoint = anthropic.OfficialEndpoint
	}
	plan.Model, plan.NewProvider = options.Model, newProvider
	if native {
		if _, err := newProvider(); err != nil {
			plan.SystemText = ""
			return nil
		}
	}
	if !openaiKind && options.Validate() != nil {
		return stop.APIUpstream
	}
	agentName := v.bot.Name
	if v.run.AgentName != nil {
		agentName = *v.run.AgentName
	}
	plan.SystemText = p.d.SystemText(ctx, v.bot, v.project, agentName)
	var queueClass sql.NullString
	if _, err := p.scalar(ctx, sqlQueueClass, []any{key.TurnID}, &queueClass); err != nil {
		return stop.APIUpstream
	}
	var scheduled bool
	if _, err := p.scalar(ctx, sqlScheduled, []any{key.TurnID, key.TurnID}, &scheduled); err != nil {
		return stop.APIUpstream
	}
	var class *string
	if queueClass.Valid {
		class = &queueClass.String
	}
	plan.Limits = runner.Limits{
		MaxCheckpointBytes: int(limits.MaxCheckpointBytes), MaxTurnMicrousd: limits.MaxTurnCostMicrousd,
		MaxRequestsPerHour: runtime.HourlyFuseFor(class, scheduled, limits.MaxRequestsPerHour),
		TotalCapUSD:        capUSD, TotalCapSince: capSince,
	}
	if !openaiKind {
		plan.Limits.AutoLowerEffortTurnCostMicrousd = limits.AutoLowerEffortTurnCostMicrousd
	}
	kind := v.bot.Kind
	plan.HTTP = runner.HTTPConfig{
		Endpoint: endpoint, Timeout: time.Duration(limits.TurnTimeoutSecs) * time.Second,
		MaxResponseBytes: int(min(limits.MaxCheckpointBytes, 8*1024*1024)),
		Key: runtime.ConfigKeySource{
			Valid:   func(ctx context.Context) bool { _, ok := p.keyFile(ctx, kind); return ok },
			KeyFile: func(ctx context.Context) string { file, _ := p.keyFile(ctx, kind); return file },
			Read:    p.d.ReadKey,
		},
	}
	plan.Tools, plan.MaxCalls, plan.TurnTimeoutSecs = tools, int(limits.MaxAPICallsPerTurn), limits.TurnTimeoutSecs
	var raw sql.NullString
	if _, err := p.scalar(ctx, sqlAttachments, []any{key.TurnID}, &raw); err != nil {
		return stop.APIUpstream
	}
	var listed []struct {
		ID string `json:"id"`
	}
	if raw.Valid && json.Unmarshal([]byte(raw.String), &listed) != nil {
		listed = nil
	}
	if openaiKind {
		for range listed {
			plan.Attachments = append(plan.Attachments, runtime.Attachment{})
		}
		return nil
	}
	for _, a := range listed {
		mime, data, err := p.d.ReadAttachment(ctx, a.ID)
		if err != nil {
			return stop.APIUpstream
		}
		plan.Attachments = append(plan.Attachments, runtime.Attachment{MIME: mime, Bytes: data})
	}
	return nil
}

func (p *Ports) keyFile(ctx context.Context, kind string) (string, bool) {
	cfg, err := p.d.Config(ctx)
	if err != nil {
		return "", false
	}
	if kind == kinds.OpenAIAPI {
		limits, err := cfg.OpenAIAPI.APIBot.Validated(cfg.OpenAIAPI.Enabled)
		return cfg.OpenAIAPI.KeyFile, err == nil && limits != nil
	}
	limits, err := cfg.ClaudeAPI.APIBot.Validated(cfg.ClaudeAPI.Enabled)
	return cfg.ClaudeAPI.KeyFile, err == nil && limits != nil
}

func (p *Ports) VerifyProof(ctx context.Context, proof *runtime.Finalized) bool {
	probe, err := runner.ProbeAfterJoin(ctx, p.d.Store, proof.Identity, proof.Payload)
	return err == nil && probe.Kind == runner.ProbeApplied && probe.Committed != nil && probe.Committed.SessionRevision == proof.Revision
}

func (p *Ports) SameConversation(ctx context.Context, priorTurn string, key runtime.FullKey, native bool) (bool, error) {
	var same bool
	_, err := p.scalar(ctx, sqlSameConversation, []any{priorTurn, key.RunID, key.TurnID, key.RunID, native}, &same)
	return same, err
}

func (p *Ports) ExistingSessionOwner(ctx context.Context, bot string) (string, bool, error) {
	var exists bool
	if _, err := p.scalar(ctx, sqlSessionExists, []any{bot}, &exists); err != nil || !exists {
		return "", false, err
	}
	var old sql.NullString
	_, err := p.scalar(ctx, sqlSessionOwner, []any{bot}, &old)
	return old.String, true, err
}

func (p *Ports) ProveNativeResume(ctx context.Context, bot, run, old string) (runtime.SessionCursor, error) {
	return runtime.ProveNativeResume(ctx, p.d.Store, bot, run, old)
}

func (p *Ports) AdmitNativeDelivery(ctx context.Context, key runtime.FullKey) error {
	p.mu.Lock()
	o, ok := p.owners[key]
	delete(p.owners, key)
	p.mu.Unlock()
	if !ok {
		return stop.APIUnconfirmed
	}
	rolledBack := errors.New("api native delivery not admitted")
	err := p.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlAdmitDelivery, key.TurnID, key.RunID, key.RunID, key.BotID, o.cwd, o.path)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 || p.d.Runtime.ShuttingDown() {
			return rolledBack
		}
		return nil
	})
	if err == nil && p.d.Hooks.DeliveryLostAck != nil && p.d.Hooks.DeliveryLostAck(key.TurnID) {
		err = rolledBack
	}
	if err != nil {
		var ok bool
		_, _ = p.scalar(ctx, sqlAdmitReadback, []any{key.TurnID, key.RunID, key.BotID}, &ok)
		return stop.APIUnconfirmed
	}
	return nil
}

func (p *Ports) FailPendingTurn(ctx context.Context, key runtime.FullKey, cause error) error {
	reason := "init_error"
	var ie *runner.ProviderInitError
	if errors.As(cause, &ie) {
		reason = ie.Reason
	}
	code := "api_provider_init_failed:" + reason
	var changed int64
	_ = p.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlFailPending, code, db.Now(), key.TurnID, key.RunID, key.RunID, key.BotID)
		if err != nil {
			return err
		}
		changed, err = res.RowsAffected()
		return err
	})
	slog.Warn("API turn failed before handoff", "reason", code, "bot_id", key.BotID, "run_id", key.RunID, "turn_id", key.TurnID, "changed", changed)
	if changed == 1 {
		p.d.Events.EmitTurn(ctx, key.TurnID)
	}
	return nil
}
