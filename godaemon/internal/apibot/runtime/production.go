package runtime

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core/pricing"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	openAIAPIBotModel = "gpt-6.2-astra"

	sqlTurnPrompt       = "SELECT prompt_text FROM turns WHERE id=? AND run_id=? AND status='in_flight'"
	sqlTurnCacheTTL     = "SELECT cache_ttl_secs FROM turns WHERE id=?"
	sqlSameConversation = "SELECT EXISTS(SELECT 1 FROM turns old JOIN turns next ON next.conversation_id=old.conversation_id WHERE old.id=? AND old.run_id=? AND next.id=? AND next.run_id=? AND next.status='in_flight' AND (next.delivery='ok' OR (? AND next.delivery='pending')))"
	sqlTurnQueueClass   = "SELECT queue_class FROM turns WHERE id=?"
	sqlTurnScheduled    = "SELECT EXISTS(SELECT 1 FROM schedule_occurrences WHERE turn_id=?) OR EXISTS(SELECT 1 FROM schedule_attempts WHERE turn_id=?)"
	sqlTurnAttachments  = "SELECT attachments_json FROM messages WHERE turn_id=? AND role='user' ORDER BY id ASC LIMIT 1"
	sqlSessionLive      = "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL)"
	sqlSessionOwner     = "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL"
	sqlAdmitDelivery    = "UPDATE turns SET delivery='ok',delivery_verified=1 WHERE id=? AND run_id=? AND status='in_flight' AND delivery='pending' AND EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id JOIN conversations c ON c.id=turns.conversation_id AND c.bot_id=b.id WHERE r.id=turns.run_id AND r.id=? AND r.bot_id=? AND r.state='running' AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND b.cwd IS ? AND p.path=?)"
	sqlFailPendingTurn  = "UPDATE turns SET status='failed', delivery='failed', start_error=?, completed_at=? WHERE id=? AND run_id=? AND status='in_flight' AND delivery='pending' AND EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id WHERE r.id=turns.run_id AND r.id=? AND r.bot_id=? AND r.state='running' AND b.deleted_at IS NULL)"
)

var ErrProductionNotReady = errors.New("api production ports are missing a dependency")

type TurnLimits struct {
	MaxAPICallsPerTurn              uint32
	MaxRequestsPerHour              uint32
	TurnTimeoutSecs                 uint64
	MaxOutputTokens                 uint32
	MaxCheckpointBytes              int
	CommandTimeoutSecs              uint64
	MaxToolOutputBytes              int
	MaxTurnCostMicrousd             int64
	CompactAtInputTokens            uint32
	ClearToolUsesAtInputTokens      uint32
	ClearToolUsesKeep               uint32
	ClearToolUsesClearAtLeast       uint32
	AutoLowerEffortTurnCostMicrousd *int64
	TotalCapUSD                     *float64
	TotalCapSince                   *string
}

type TurnEnv interface {
	Limits(ctx context.Context, openai bool) (limits *TurnLimits, refusal string)
	Tools(ctx context.Context, bot db.Bot, project db.Project, limits TurnLimits) (runner.Tools, error)
	KeySource(openai bool) runner.KeySource
	AgentMD(ctx context.Context, project db.Project) (string, error)
	ConfigWebTools(ctx context.Context, bot db.Bot) (search, fetch bool)
	ReadAttachment(ctx context.Context, id string) (mime string, data []byte, err error)
}

type ProductionDeps struct {
	Runtime *Runtime
	Store   *db.CoreStore
	Clock   ports.Clock
	HTTP    ports.APIHTTPPort
	Events  runner.Events
	Sink    ports.EventSink
	Env     TurnEnv
}

type Production struct{ d ProductionDeps }

func NewProduction(d ProductionDeps) (*Production, error) {
	if d.Runtime == nil || d.Store == nil || d.Clock == nil || d.HTTP == nil || d.Events == nil || d.Sink == nil || d.Env == nil {
		return nil, ErrProductionNotReady
	}
	return &Production{d: d}, nil
}

func (p *Production) Spawn(ctx context.Context, key FullKey) error {
	if !p.d.Runtime.Ready() {
		return stop.APIUpstream
	}
	return p.d.Runtime.Spawn(ctx, &turnPorts{p: p}, key)
}

func (p *Production) SpawnNative(ctx context.Context, key FullKey) error {
	return p.d.Runtime.SpawnNative(ctx, &turnPorts{p: p}, key)
}

type turnPorts struct {
	p       *Production
	botCwd  *string
	path    string
	planned bool
}

var _ SpawnPorts = (*turnPorts)(nil)

func (t *turnPorts) String() string { return "turnPorts(<private>)" }

func (t *turnPorts) GoString() string { return "runtime.turnPorts(<private>)" }

func (t *turnPorts) LogValue() slog.Value { return slog.StringValue("turnPorts(<private>)") }

type storedAttachment struct {
	ID   *string `json:"id"`
	Name *string `json:"name"`
	MIME *string `json:"mime"`
	Size *int64  `json:"size"`
	Path *string `json:"path"`
}

func storedAttachmentIDs(raw sql.NullString) []string {
	if !raw.Valid {
		return nil
	}
	var list []storedAttachment
	if err := serdejson.UnmarshalString(raw.String, &list); err != nil {
		return nil
	}
	ids := make([]string, 0, len(list))
	for _, a := range list {
		if a.ID == nil || a.Name == nil || a.MIME == nil || a.Size == nil || a.Path == nil {
			return nil
		}
		ids = append(ids, *a.ID)
	}
	return ids
}

type turnFacts struct {
	bot           db.Bot
	project       db.Project
	run           db.Run
	prompt        string
	cacheTTL      int64
	queueClass    *string
	scheduled     bool
	attachmentIDs []string
	effective     runtimepolicy.Effective
}

func (t *turnPorts) facts(ctx context.Context, key FullKey) (turnFacts, error) {
	var f turnFacts
	mismatch := false
	err := t.p.d.Store.Read(func(q db.CoreConn) error {
		bot, err := db.Fetch[db.Bot](ctx, q, key.BotID)
		if err != nil {
			return err
		}
		if bot == nil || bot.DeletedAt != nil || !kinds.IsAPI(bot.Kind) {
			mismatch = true
			return nil
		}
		project, err := db.Fetch[db.Project](ctx, q, bot.ProjectID)
		if err != nil {
			return err
		}
		if project == nil || project.DeletedAt != nil || project.HandedOffTo != nil {
			mismatch = true
			return nil
		}
		run, err := db.Fetch[db.Run](ctx, q, key.RunID)
		if err != nil {
			return err
		}
		if run == nil || run.BotID != key.BotID || run.State != "running" {
			mismatch = true
			return nil
		}
		var prompt string
		found, err := scanRow(ctx, q, sqlTurnPrompt, []any{key.TurnID, key.RunID}, &prompt)
		if err != nil {
			return err
		}
		if !found || !trimmedNonEmpty(prompt) {
			mismatch = true
			return nil
		}
		f.bot, f.project, f.run, f.prompt = *bot, *project, *run, prompt
		f.cacheTTL = 300
		if _, err := scanRow(ctx, q, sqlTurnCacheTTL, []any{key.TurnID}, &f.cacheTTL); err != nil {
			return err
		}
		var queueClass string
		if found, err := scanRow(ctx, q, sqlTurnQueueClass, []any{key.TurnID}, &queueClass); err != nil {
			return err
		} else if found {
			f.queueClass = &queueClass
		}
		if _, err := scanRow(ctx, q, sqlTurnScheduled, []any{key.TurnID, key.TurnID}, &f.scheduled); err != nil {
			return err
		}
		var attachments sql.NullString
		if _, err := scanRow(ctx, q, sqlTurnAttachments, []any{key.TurnID}, &attachments); err != nil {
			return err
		}
		f.attachmentIDs = storedAttachmentIDs(attachments)
		if eff, err := runtimepolicy.EffectiveRuntime(ctx, q, bot); err == nil {
			f.effective = eff
		}
		return nil
	})
	if err != nil {
		return turnFacts{}, stop.APIUpstream
	}
	if mismatch {
		return turnFacts{}, stop.APIIdentityMismatch
	}
	return f, nil
}

func (t *turnPorts) Plan(ctx context.Context, key FullKey, _ bool) (TurnPlan, error) {
	d := t.p.d
	f, err := t.facts(ctx, key)
	if err != nil {
		return TurnPlan{}, err
	}
	openAI := f.bot.Kind == kinds.OpenAIAPI
	limits, _ := d.Env.Limits(ctx, openAI)
	if limits == nil {
		return TurnPlan{}, stop.APIUpstream
	}
	tools, err := d.Env.Tools(ctx, f.bot, f.project, *limits)
	if err != nil || tools == nil {
		CloseTools(tools)
		return TurnPlan{}, stop.APIUpstream
	}
	handed := false
	defer func() {
		if !handed {
			CloseTools(tools)
		}
	}()
	if f.bot.Effort == nil {
		return TurnPlan{}, stop.APIUpstream
	}
	cfgSearch, cfgFetch := d.Env.ConfigWebTools(ctx, f.bot)
	if f.effective.WebSearch != nil {
		cfgSearch = *f.effective.WebSearch
	}
	if f.effective.WebFetch != nil {
		cfgFetch = *f.effective.WebFetch
	}
	options := core.Options{
		Model:                      config.APIBotModel,
		Effort:                     *f.bot.Effort,
		Fast:                       f.bot.Fast != 0,
		MaxTokens:                  limits.MaxOutputTokens,
		CompactAtInputTokens:       limits.CompactAtInputTokens,
		ClearToolUsesAtInputTokens: limits.ClearToolUsesAtInputTokens,
		ClearToolUsesKeep:          limits.ClearToolUsesKeep,
		ClearToolUsesClearAtLeast:  limits.ClearToolUsesClearAtLeast,
		CacheTTL1h:                 f.cacheTTL == 3600,
		WebSearch:                  cfgSearch,
		WebFetch:                   cfgFetch,
	}
	if f.bot.Model != nil {
		options.Model = *f.bot.Model
	}
	if !openAI {
		options.Fast = options.Fast && config.APIBotFastSupported(options.Model)
		if err := options.Validate(); err != nil {
			return TurnPlan{}, stop.APIUpstream
		}
	}
	agentName := f.bot.Name
	if f.run.AgentName != nil {
		agentName = *f.run.AgentName
	}
	var remoteHost *string
	if f.project.Host != localHost {
		remoteHost = &f.project.Host
	}
	agentMD, err := d.Env.AgentMD(ctx, f.project)
	if err != nil {
		return TurnPlan{}, stop.APIUpstream
	}
	plan := TurnPlan{
		OpenAI:     openAI,
		Model:      options.Model,
		SystemText: ComposeSystemPrompt(f.bot, agentName, start.BotCwd(f.bot, f.project), remoteHost, &agentMD),
		Prompt:     f.prompt,
		Limits: runner.Limits{
			MaxCheckpointBytes: limits.MaxCheckpointBytes,
			MaxTurnMicrousd:    limits.MaxTurnCostMicrousd,
			MaxRequestsPerHour: HourlyFuseFor(f.queueClass, f.scheduled, limits.MaxRequestsPerHour),
			TotalCapUSD:        limits.TotalCapUSD,
			TotalCapSince:      limits.TotalCapSince,
		},
		HTTP: runner.HTTPConfig{
			Endpoint:         anthropic.OfficialEndpoint,
			Key:              d.Env.KeySource(openAI),
			Timeout:          time.Duration(limits.TurnTimeoutSecs) * time.Second,
			MaxResponseBytes: min(limits.MaxCheckpointBytes, 8*1024*1024),
		},
		Tools:           tools,
		MaxCalls:        int(limits.MaxAPICallsPerTurn),
		TurnTimeoutSecs: limits.TurnTimeoutSecs,
	}
	if plan.HTTP.Key == nil {
		return TurnPlan{}, stop.APIUpstream
	}
	id, session, quote := anthropic.ID, anthropic.SessionOptions(options), core.QuoteProvider(pricing.DirectGlobal{})
	if openAI {
		model := openAIAPIBotModel
		if f.bot.Model != nil {
			model = *f.bot.Model
		}
		plan.HTTP.Endpoint = openai.OfficialEndpoint
		id, session, quote = openai.ID, core.SessionOptions{Model: model, Effort: options.Effort, MaxOutputTokens: limits.MaxOutputTokens}, openai.OpenAiQuote{}
	} else {
		plan.Limits.AutoLowerEffortTurnCostMicrousd = limits.AutoLowerEffortTurnCostMicrousd
	}
	plan.NewProvider = func() (core.Provider, error) {
		return runner.ForID(id, session, quote, d.HTTP, d.Clock)
	}
	for _, attachment := range f.attachmentIDs {
		if openAI {
			plan.Attachments = append(plan.Attachments, Attachment{})
			continue
		}
		mime, data, err := d.Env.ReadAttachment(ctx, attachment)
		if err != nil {
			return TurnPlan{}, stop.APIUpstream
		}
		plan.Attachments = append(plan.Attachments, Attachment{MIME: mime, Bytes: data})
	}
	t.botCwd, t.path, t.planned = f.bot.Cwd, f.project.Path, true
	handed = true
	return plan, nil
}

func (t *turnPorts) VerifyProof(ctx context.Context, proof *Finalized) bool {
	probe, err := runner.ProbeAfterJoin(ctx, t.p.d.Store, proof.Identity, proof.Payload)
	return err == nil && probe.Kind == runner.ProbeApplied && probe.Committed != nil && probe.Committed.SessionRevision == proof.Revision
}

func (t *turnPorts) SameConversation(ctx context.Context, priorTurn string, key FullKey, native bool) (bool, error) {
	return scalarExists(ctx, t.p.d.Store, sqlSameConversation, priorTurn, key.RunID, key.TurnID, key.RunID, native)
}

func (t *turnPorts) ExistingSessionOwner(ctx context.Context, bot string) (string, bool, error) {
	exists, err := scalarExists(ctx, t.p.d.Store, sqlSessionLive, bot)
	if err != nil || !exists {
		return "", false, err
	}
	var owner sql.NullString
	if err := t.p.d.Store.Read(func(q db.CoreConn) error {
		_, err := scanRow(ctx, q, sqlSessionOwner, []any{bot}, &owner)
		return err
	}); err != nil {
		return "", true, nil
	}
	return owner.String, true, nil
}

func (t *turnPorts) ProveNativeResume(ctx context.Context, bot, run, old string) (SessionCursor, error) {
	return ProveNativeResume(ctx, t.p.d.Store, bot, run, old)
}

var errDeliveryNotAdmitted = errors.New("api native delivery not admitted")

func (t *turnPorts) AdmitNativeDelivery(ctx context.Context, key FullKey) error {
	if !t.planned {
		return errDeliveryNotAdmitted
	}
	var cwd any
	if t.botCwd != nil {
		cwd = *t.botCwd
	}
	rt := t.p.d.Runtime
	return t.p.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlAdmitDelivery, key.TurnID, key.RunID, key.RunID, key.BotID, cwd, t.path)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 || rt.ShuttingDown() {
			return errDeliveryNotAdmitted
		}
		return nil
	})
}

func (t *turnPorts) FailPendingTurn(ctx context.Context, key FullKey, cause error) error {
	reason := "init_error"
	var init *runner.ProviderInitError
	if errors.As(cause, &init) {
		reason = init.Reason
	}
	code := "api_provider_init_failed:" + reason
	if errors.Is(cause, ErrSpawnReverted) {
		code = "api_spawn_failed"
	}
	var changed int64
	_ = t.p.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlFailPendingTurn, code, db.Now(), key.TurnID, key.RunID, key.RunID, key.BotID)
		if err != nil {
			return err
		}
		changed, err = res.RowsAffected()
		return err
	})
	slog.Warn("API turn failed before handoff", "reason", code, "bot_id", key.BotID, "run_id", key.RunID, "turn_id", key.TurnID, "changed", changed)
	if changed == 1 {
		t.p.d.Events.EmitTurn(ctx, key.TurnID)
	}
	return nil
}

func (t *turnPorts) Events() runner.Events { return t.p.d.Events }

func (t *turnPorts) Clock() ports.Clock { return t.p.d.Clock }

func (t *turnPorts) Progress() runner.ProgressSink {
	sink, shutdown := t.p.d.Sink, t.p.d.Runtime.shutdown
	return func(frame map[string]any) {
		payload, err := serdejson.MarshalSortedString(frame)
		if err != nil {
			return
		}
		_, _ = sink.Emit(shutdown, ports.EventEnvelope{Kind: "turn_progress", PayloadJSON: payload})
	}
}
