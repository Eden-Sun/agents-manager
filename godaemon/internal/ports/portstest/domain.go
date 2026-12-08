package portstest

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type FakeApiBotPort struct {
	mu            sync.Mutex
	log           *CallLog
	seq           int
	recoveryReady bool
	live          map[ports.ApiTurnKey]bool
	fresh         map[ports.BotID]ports.ApiFreshAvailability
	completion    ports.ApiRunCompletion
	err           error
}

func NewFakeApiBotPort(log *CallLog) *FakeApiBotPort {
	return &FakeApiBotPort{
		log:           log,
		recoveryReady: true,
		live:          make(map[ports.ApiTurnKey]bool),
		fresh:         make(map[ports.BotID]ports.ApiFreshAvailability),
		completion:    ports.ApiRunCompleted,
	}
}

func (a *FakeApiBotPort) PortMode() ports.Mode { return ports.ModeReplay }

func (a *FakeApiBotPort) NativeStart(ctx context.Context, botID ports.BotID, mode ports.ApiNativeStartMode) (ports.RunID, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "native_start", map[string]any{"bot_id": botID, "mode": string(mode)})
	if a.err != nil {
		return "", a.err
	}
	a.seq++
	return fmt.Sprintf("api-run-%d", a.seq), nil
}

func (a *FakeApiBotPort) NativePrompt(ctx context.Context, botID ports.BotID, text, clientRequestID string) (ports.PromptOut, error) {
	return a.NativePromptTTL(ctx, botID, text, clientRequestID, nil)
}

func (a *FakeApiBotPort) NativePromptTTL(ctx context.Context, botID ports.BotID, text, clientRequestID string, _ *int64) (ports.PromptOut, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.PromptOut{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "native_prompt", map[string]any{"bot_id": botID, "crid": clientRequestID, "text": text})
	if a.err != nil {
		return ports.PromptOut{}, a.err
	}
	a.seq++
	return ports.PromptOut{
		TurnID:    fmt.Sprintf("api-turn-%d", a.seq),
		MessageID: fmt.Sprintf("api-msg-%d", a.seq),
		Delivery:  "delivered",
	}, nil
}

func (a *FakeApiBotPort) FreshTarget(ctx context.Context, botID ports.BotID) (ports.ApiFreshAvailability, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.ApiFreshAvailability{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return ports.ApiFreshAvailability{}, a.err
	}
	return a.fresh[botID], nil
}

func (a *FakeApiBotPort) RecoveryReady() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.recoveryReady
}

func (a *FakeApiBotPort) ExplicitRetire(ctx context.Context, botID ports.BotID, target ports.ApiFreshTarget) (ports.ApiFreshResult, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "explicit_retire", map[string]any{"bot_id": botID, "session": target.SessionID})
	if a.err != nil {
		return "", a.err
	}
	return ports.ApiFreshCleared, nil
}

func (a *FakeApiBotPort) RunBeginStop(ctx context.Context, key ports.ApiRunKey, mode ports.ApiBeginStopMode) (ports.ApiBeginStopResult, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "run_begin_stop", map[string]any{"bot_id": key.BotID, "run_id": key.RunID, "kind": mode.Kind})
	if a.err != nil {
		return "", a.err
	}
	return ports.ApiBeginStopStarted, nil
}

func (a *FakeApiBotPort) TurnSpawnPending(ctx context.Context, key ports.ApiTurnKey) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "turn_spawn_pending", map[string]any{"turn_id": key.TurnID})
	return a.err
}

func (a *FakeApiBotPort) TurnSpawn(ctx context.Context, key ports.ApiTurnKey) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "turn_spawn", map[string]any{"turn_id": key.TurnID})
	if a.err != nil {
		return a.err
	}
	if a.live == nil {
		a.live = make(map[ports.ApiTurnKey]bool)
	}
	a.live[key] = true
	return nil
}

func (a *FakeApiBotPort) RunCancelAndJoin(ctx context.Context, key ports.ApiTurnKey) (ports.ApiRunCompletion, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "run_cancel_and_join", map[string]any{"turn_id": key.TurnID})
	if a.err != nil {
		return "", a.err
	}
	delete(a.live, key)
	return a.completion, nil
}

func (a *FakeApiBotPort) TurnInterrupt(ctx context.Context, key ports.ApiTurnKey) (ports.ApiRunCompletion, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "turn_interrupt", map[string]any{"turn_id": key.TurnID})
	if a.err != nil {
		return "", a.err
	}
	return a.completion, nil
}

func (a *FakeApiBotPort) RunStopProof(ctx context.Context, key ports.ApiRunKey) (ports.ApiRunStopProof, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.ApiRunStopProof{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.Record("api_bot", "run_stop_proof", map[string]any{"run_id": key.RunID})
	if a.err != nil {
		return ports.ApiRunStopProof{}, a.err
	}
	return ports.ApiRunStopProof{Confirmed: true, Outcome: a.completion}, nil
}

func (a *FakeApiBotPort) RunLive(ctx context.Context, key ports.ApiTurnKey) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return false, a.err
	}
	return a.live[key], nil
}

type FakeJudgeLLM struct {
	mu        sync.Mutex
	log       *CallLog
	responses []ports.JudgeResponse
	err       error
}

func NewFakeJudgeLLM(log *CallLog) *FakeJudgeLLM {
	return &FakeJudgeLLM{log: log}
}

func (j *FakeJudgeLLM) PortMode() ports.Mode { return ports.ModeReplay }

func (j *FakeJudgeLLM) Enqueue(resp ...ports.JudgeResponse) {
	j.mu.Lock()
	j.responses = append(j.responses, resp...)
	j.mu.Unlock()
}

func (j *FakeJudgeLLM) Evaluate(ctx context.Context, req ports.JudgeRequest) (ports.JudgeResponse, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.JudgeResponse{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.log.Record("judge_llm", "evaluate", map[string]any{"kind": req.Kind, "model": req.Model})
	if j.err != nil {
		return ports.JudgeResponse{}, j.err
	}
	if len(j.responses) > 0 {
		r := j.responses[0]
		j.responses = j.responses[1:]
		return r, nil
	}
	return ports.JudgeResponse{Text: `{"verdict":"ok"}`, Model: req.Model}, nil
}

type FakeMaintenancePort struct {
	mu         sync.Mutex
	held       *ports.WindowHeld
	unreadable *ports.WindowUnreadable
	err        error
}

func (m *FakeMaintenancePort) PortMode() ports.Mode { return ports.ModeReplay }

func (m *FakeMaintenancePort) SetHeld(h *ports.WindowHeld) {
	m.mu.Lock()
	m.held = h
	m.unreadable = nil
	m.mu.Unlock()
}

func (m *FakeMaintenancePort) SetUnreadable(u *ports.WindowUnreadable) {
	m.mu.Lock()
	m.unreadable = u
	m.held = nil
	m.mu.Unlock()
}

func (m *FakeMaintenancePort) WindowHeld(ctx context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, nil, m.err
	}
	var hc *ports.WindowHeld
	if m.held != nil {
		cp := *m.held
		hc = &cp
	}
	var uc *ports.WindowUnreadable
	if m.unreadable != nil {
		cp := *m.unreadable
		uc = &cp
	}
	return hc, uc, nil
}

type FakeTurnCloseServices struct {
	mu           sync.Mutex
	log          *CallLog
	fences       map[ports.BotID]ports.HostFence
	authFailures []ports.BotID
	oks          []ports.BotID
	cleared      []ports.BotID
	err          error
}

func NewFakeTurnCloseServices(log *CallLog) *FakeTurnCloseServices {
	return &FakeTurnCloseServices{log: log, fences: make(map[ports.BotID]ports.HostFence)}
}

func (s *FakeTurnCloseServices) PortMode() ports.Mode { return ports.ModeReplay }

func (s *FakeTurnCloseServices) TurnCloseFence(ctx context.Context, botID ports.BotID) (*ports.HostFence, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	f, ok := s.fences[botID]
	if !ok {
		return nil, nil
	}
	cp := f
	return &cp, nil
}

func (s *FakeTurnCloseServices) TurnCloseAuthFailure(ctx context.Context, botID ports.BotID, _ *ports.HostFence) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authFailures = append(s.authFailures, botID)
	s.log.Record("turn_close", "auth_failure", map[string]any{"bot_id": botID})
	return s.err
}

func (s *FakeTurnCloseServices) TurnCloseOK(ctx context.Context, botID ports.BotID, _ *ports.HostFence) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oks = append(s.oks, botID)
	s.log.Record("turn_close", "ok", map[string]any{"bot_id": botID})
	return s.err
}

func (s *FakeTurnCloseServices) TurnCloseClearLimit(ctx context.Context, botID ports.BotID) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleared = append(s.cleared, botID)
	s.log.Record("turn_close", "clear_limit", map[string]any{"bot_id": botID})
	return s.err
}

type FakeTurnControl struct {
	mu  sync.Mutex
	log *CallLog
	seq int
	err error
}

func NewFakeTurnControl(log *CallLog) *FakeTurnControl {
	return &FakeTurnControl{log: log}
}

func (c *FakeTurnControl) PortMode() ports.Mode { return ports.ModeReplay }

func (c *FakeTurnControl) StartBot(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
	if err := ctxErr(ctx); err != nil {
		return "", ports.NewTurnErrorCause(ports.TurnUnavailable, bot, err.Error(), ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("turn_control", "start_bot", map[string]any{"bot_id": bot})
	if c.err != nil {
		return "", c.err
	}
	c.seq++
	return fmt.Sprintf("run-%d", c.seq), nil
}

func (c *FakeTurnControl) StopBot(ctx context.Context, bot ports.BotID, reason *string) error {
	if err := ctxErr(ctx); err != nil {
		return ports.NewTurnErrorCause(ports.TurnUnavailable, bot, err.Error(), ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("turn_control", "stop_bot", map[string]any{"bot_id": bot, "reason": reason})
	return c.err
}

func (c *FakeTurnControl) SendPrompt(ctx context.Context, req ports.PromptRequest) (ports.TurnID, error) {
	if err := ctxErr(ctx); err != nil {
		return "", ports.NewTurnErrorCause(ports.TurnUnavailable, req.BotID, err.Error(), ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("turn_control", "send_prompt", map[string]any{"bot_id": req.BotID, "text": req.Text})
	if c.err != nil {
		return "", c.err
	}
	c.seq++
	return fmt.Sprintf("turn-%d", c.seq), nil
}

func (c *FakeTurnControl) CompactBot(ctx context.Context, bot ports.BotID, expectedRunID *ports.RunID) error {
	if err := ctxErr(ctx); err != nil {
		return ports.NewTurnErrorCause(ports.TurnUnavailable, bot, err.Error(), ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("turn_control", "compact_bot", map[string]any{"bot_id": bot, "expected_run_id": expectedRunID})
	return c.err
}

func (c *FakeTurnControl) Interrupt(ctx context.Context, bot ports.BotID, reason string) error {
	if err := ctxErr(ctx); err != nil {
		return ports.NewTurnErrorCause(ports.TurnUnavailable, bot, err.Error(), ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("turn_control", "interrupt", map[string]any{"bot_id": bot, "reason": reason})
	return c.err
}

func (c *FakeTurnControl) QueueNotice(ctx context.Context, notice ports.NoticeRequest) error {
	if err := ctxErr(ctx); err != nil {
		return ports.NewTurnErrorCause(ports.TurnUnavailable, notice.BotID, err.Error(), ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("turn_control", "queue_notice", map[string]any{"bot_id": notice.BotID, "text": notice.Text})
	return c.err
}

type FakeSupervisorTurnOps struct {
	mu          sync.Mutex
	log         *CallLog
	seq         int
	idleStopped bool
	revoked     bool
	withdrawal  *string
	blockingHit *ports.LimitHit
	err         error
}

func NewFakeSupervisorTurnOps(log *CallLog) *FakeSupervisorTurnOps {
	return &FakeSupervisorTurnOps{log: log, idleStopped: true, revoked: true}
}

func (s *FakeSupervisorTurnOps) PortMode() ports.Mode { return ports.ModeReplay }

func (s *FakeSupervisorTurnOps) SetErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *FakeSupervisorTurnOps) StartBot(ctx context.Context, botID ports.BotID) (ports.RunID, error) {
	return s.StartBotLockedWith(ctx, botID, ports.StartOpts{})
}

func (s *FakeSupervisorTurnOps) StartBotLockedWith(ctx context.Context, botID ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "start_bot_locked_with", map[string]any{"bot_id": botID, "resume_native": opts.ResumeNative})
	if s.err != nil {
		return "", s.err
	}
	s.seq++
	return fmt.Sprintf("sup-run-%d", s.seq), nil
}

func (s *FakeSupervisorTurnOps) StopBot(ctx context.Context, botID ports.BotID) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "stop_bot", map[string]any{"bot_id": botID})
	if s.err != nil {
		return false, s.err
	}
	return true, nil
}

func (s *FakeSupervisorTurnOps) StopBotLockedIfIdle(ctx context.Context, botID ports.BotID) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "stop_bot_locked_if_idle", map[string]any{"bot_id": botID})
	if s.err != nil {
		return false, s.err
	}
	return s.idleStopped, nil
}

func (s *FakeSupervisorTurnOps) PromptControlPlane(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string) (ports.PromptOut, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.PromptOut{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "prompt_control_plane", map[string]any{"bot_id": botID, "crid": clientRequestID, "relay_from": relayFrom})
	if s.err != nil {
		return ports.PromptOut{}, s.err
	}
	s.seq++
	return ports.PromptOut{TurnID: fmt.Sprintf("t-%d", s.seq), MessageID: fmt.Sprintf("m-%d", s.seq), Delivery: "delivered"}, nil
}

func (s *FakeSupervisorTurnOps) PromptRelayed(ctx context.Context, botID ports.BotID, text, clientRequestID string, attachmentIDs []string, relayFrom *string) (ports.PromptOut, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.PromptOut{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "prompt_relayed", map[string]any{"bot_id": botID, "crid": clientRequestID, "attachments": len(attachmentIDs), "relay_from": relayFrom})
	if s.err != nil {
		return ports.PromptOut{}, s.err
	}
	s.seq++
	return ports.PromptOut{TurnID: fmt.Sprintf("t-%d", s.seq), MessageID: fmt.Sprintf("m-%d", s.seq), Delivery: "delivered"}, nil
}

func (s *FakeSupervisorTurnOps) PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.PromptOut{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "prompt_relayed_queueable", map[string]any{"bot_id": botID, "crid": clientRequestID, "queue_class": string(queueClass), "relay_from": relayFrom})
	if s.err != nil {
		return ports.PromptOut{}, s.err
	}
	s.seq++
	return ports.PromptOut{TurnID: fmt.Sprintf("t-%d", s.seq), MessageID: fmt.Sprintf("m-%d", s.seq), Delivery: "queued"}, nil
}

func (s *FakeSupervisorTurnOps) InsertMessage(ctx context.Context, conversationID string, turnID *ports.TurnID, role, content, source string, incomplete bool, snapshot *string) (ports.MessageRecord, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.MessageRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "insert_message", map[string]any{"conversation_id": conversationID, "role": role})
	if s.err != nil {
		return ports.MessageRecord{}, s.err
	}
	s.seq++
	return ports.MessageRecord{
		ID:             fmt.Sprintf("msg-%d", s.seq),
		ConversationID: conversationID,
		TurnID:         turnID,
		Role:           role,
		Content:        content,
		Source:         source,
		Incomplete:     incomplete,
		Snapshot:       snapshot,
	}, nil
}

func (s *FakeSupervisorTurnOps) RevokeQueuedTurn(ctx context.Context, turnID ports.TurnID, why string) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "revoke_queued_turn", map[string]any{"turn_id": turnID, "why": why})
	if s.err != nil {
		return false, s.err
	}
	return s.revoked, nil
}

func (s *FakeSupervisorTurnOps) AnnounceRevoked(ctx context.Context, turnID ports.TurnID, revoked ports.Revoked) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "announce_revoked", map[string]any{"turn_id": turnID, "bot_id": revoked.BotID})
	return s.err
}

func (s *FakeSupervisorTurnOps) AssignmentWithdrawal(ctx context.Context, turnID ports.TurnID) (*string, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	if s.withdrawal == nil {
		return nil, nil
	}
	v := *s.withdrawal
	return &v, nil
}

func (s *FakeSupervisorTurnOps) ScheduleFlushRetry(ctx context.Context, botID ports.BotID, delay time.Duration) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("supervisor_turn_ops", "schedule_flush_retry", map[string]any{"bot_id": botID, "delay_ms": delay.Milliseconds()})
	return s.err
}

func (s *FakeSupervisorTurnOps) BlockingQuotaHit(ctx context.Context, botID ports.BotID, turnID ports.TurnID) (*ports.LimitHit, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return s.blockingHit.Clone(), nil
}

type FakeSupervisorQuotaOps struct {
	mu           sync.Mutex
	log          *CallLog
	limitHits    map[ports.BotID]ports.LimitHit
	nextResets   map[ports.BotID]string
	billing      map[ports.BotID]string
	models       map[ports.BotID]string
	clearedSince map[ports.BotID]bool
	held         map[ports.BotID]bool
	readings     map[ports.QuotaKey]ports.QuotaSnapshot
	seeded       bool
	err          error
}

func NewFakeSupervisorQuotaOps(log *CallLog) *FakeSupervisorQuotaOps {
	return &FakeSupervisorQuotaOps{
		log:          log,
		limitHits:    make(map[ports.BotID]ports.LimitHit),
		nextResets:   make(map[ports.BotID]string),
		billing:      make(map[ports.BotID]string),
		models:       make(map[ports.BotID]string),
		clearedSince: make(map[ports.BotID]bool),
		held:         make(map[ports.BotID]bool),
		readings:     make(map[ports.QuotaKey]ports.QuotaSnapshot),
	}
}

func (q *FakeSupervisorQuotaOps) PortMode() ports.Mode { return ports.ModeReplay }

func (q *FakeSupervisorQuotaOps) TryLimitHitForBot(ctx context.Context, botID ports.BotID) (*ports.LimitHit, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	h, ok := q.limitHits[botID]
	if !ok {
		return nil, nil
	}
	return h.Clone(), nil
}

func (q *FakeSupervisorQuotaOps) NextResetForBot(ctx context.Context, botID ports.BotID) (*string, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	r, ok := q.nextResets[botID]
	if !ok {
		return nil, nil
	}
	return &r, nil
}

func (q *FakeSupervisorQuotaOps) BillingIdentity(ctx context.Context, botID ports.BotID) (*string, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	b, ok := q.billing[botID]
	if !ok {
		return nil, nil
	}
	return &b, nil
}

func (q *FakeSupervisorQuotaOps) QuotaBaseForHost(ctx context.Context, _ ports.HostID, kind string, identity *string) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return "", q.err
	}
	if identity != nil && *identity != "" {
		return kind + ":" + *identity, nil
	}
	return kind, nil
}

func (q *FakeSupervisorQuotaOps) SeedLimitHit(ctx context.Context, host ports.HostID, base, until, message string, bucket *string) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.log.Record("supervisor_quota_ops", "seed_limit_hit", map[string]any{"host": host, "base": base, "until": until, "message": message, "bucket": bucket})
	return q.seeded, q.err
}

func (q *FakeSupervisorQuotaOps) RunningModel(ctx context.Context, botID ports.BotID) (*string, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	m, ok := q.models[botID]
	if !ok {
		return nil, nil
	}
	return &m, nil
}

func (q *FakeSupervisorQuotaOps) LimitClearedSince(ctx context.Context, botID ports.BotID, _ time.Time) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.clearedSince[botID], q.err
}

func (q *FakeSupervisorQuotaOps) QuotaSnapshot(ctx context.Context) (map[ports.QuotaKey]ports.QuotaSnapshot, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	out := make(map[ports.QuotaKey]ports.QuotaSnapshot, len(q.readings))
	for k, v := range q.readings {
		out[k] = v.Clone()
	}
	return out, nil
}

func (q *FakeSupervisorQuotaOps) QuotaReading(ctx context.Context, key ports.QuotaKey) (*ports.QuotaSnapshot, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	v, ok := q.readings[key]
	if !ok {
		return nil, nil
	}
	cp := v.Clone()
	return &cp, nil
}

func (q *FakeSupervisorQuotaOps) QuotaRecentlyHeld(botID ports.BotID) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.held[botID]
}

type FakeJudgeOps struct {
	mu  sync.Mutex
	log *CallLog
	err error
}

func NewFakeJudgeOps(log *CallLog) *FakeJudgeOps { return &FakeJudgeOps{log: log} }

func (j *FakeJudgeOps) PortMode() ports.Mode { return ports.ModeReplay }

func (j *FakeJudgeOps) ShadowSettled(ctx context.Context, assignmentID string, botID ports.BotID, _ *ports.TurnID, turnStatus string, _ *string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.log.Record("judge_ops", "shadow_settled", map[string]any{"assignment_id": assignmentID, "bot_id": botID, "status": turnStatus})
	return j.err
}

func (j *FakeJudgeOps) StuckSweep(ctx context.Context) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.log.Record("judge_ops", "stuck_sweep", nil)
	return j.err
}

func (j *FakeJudgeOps) ScheduleAssignment(ctx context.Context, assignmentID string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.log.Record("judge_ops", "schedule_assignment", map[string]any{"assignment_id": assignmentID})
	return j.err
}

type FakeHostProbes struct {
	mu            sync.Mutex
	log           *CallLog
	loginProblems map[ports.RunID]bool
	dumps         map[ports.HostID]string
	identities    map[string]ports.IdentityInfo
	shareBots     map[ports.BotID]bool
	behind        ports.DeployBehindInfo
	triageJSON    json.RawMessage
	dueJSON       json.RawMessage
	err           error
}

func NewFakeHostProbes(log *CallLog) *FakeHostProbes {
	return &FakeHostProbes{
		log:           log,
		loginProblems: make(map[ports.RunID]bool),
		dumps:         make(map[ports.HostID]string),
		identities:    make(map[string]ports.IdentityInfo),
		shareBots:     make(map[ports.BotID]bool),
		dueJSON:       json.RawMessage(`[]`),
	}
}

func (p *FakeHostProbes) PortMode() ports.Mode { return ports.ModeReplay }

func (p *FakeHostProbes) PaneShowsLoginProblem(ctx context.Context, runID ports.RunID) (*bool, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	v, ok := p.loginProblems[runID]
	if !ok {
		return nil, nil
	}
	return &v, nil
}

func (p *FakeHostProbes) ProcessDump(ctx context.Context, host ports.HostID) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dumps[host], p.err
}

func (p *FakeHostProbes) IdentityForHost(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	id, ok := p.identities[host+"/"+name]
	if !ok {
		return nil, nil
	}
	cp := id
	return &cp, nil
}

func (p *FakeHostProbes) DeployBehind(ctx context.Context) (ports.DeployBehindInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.DeployBehindInfo{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.behind, p.err
}

func (p *FakeHostProbes) ReleaseTriageHealthProbe(ctx context.Context) (json.RawMessage, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, false, p.err
	}
	if len(p.triageJSON) == 0 {
		return nil, false, nil
	}
	return append(json.RawMessage(nil), p.triageJSON...), true, nil
}

func (p *FakeHostProbes) DueActionsSnapshot(ctx context.Context) (json.RawMessage, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return append(json.RawMessage(nil), p.dueJSON...), p.err
}

func (p *FakeHostProbes) PrimaryKeepWarmTick(ctx context.Context) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log.Record("host_probes", "primary_keep_warm_tick", nil)
	return p.err
}

func (p *FakeHostProbes) IsShareBot(ctx context.Context, botID ports.BotID) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shareBots[botID], p.err
}

type FakeLocalAccountView struct {
	mu        sync.Mutex
	jobs      map[ports.RunID]uint32
	durations map[ports.RunID]ports.BackgroundJobsDuration
	escalated map[string]bool
}

func NewFakeLocalAccountView() *FakeLocalAccountView {
	return &FakeLocalAccountView{
		jobs:      make(map[ports.RunID]uint32),
		durations: make(map[ports.RunID]ports.BackgroundJobsDuration),
		escalated: make(map[string]bool),
	}
}

func (v *FakeLocalAccountView) PortMode() ports.Mode { return ports.ModeReplay }

func (v *FakeLocalAccountView) BackgroundJobsKnown(runID ports.RunID) (uint32, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	n, ok := v.jobs[runID]
	return n, ok
}

func (v *FakeLocalAccountView) BackgroundJobsDuration(runID ports.RunID) (ports.BackgroundJobsDuration, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	d, ok := v.durations[runID]
	return d, ok
}

func (v *FakeLocalAccountView) DeployUserEscalated(approvalID string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.escalated[approvalID]
}

type FakeIncidentState struct {
	mu        sync.Mutex
	failures  atomic.Uint32
	spoolFold map[string]ports.SpoolFoldStuck
	shimStale map[string]string
}

func NewFakeIncidentState() *FakeIncidentState {
	return &FakeIncidentState{
		spoolFold: make(map[string]ports.SpoolFoldStuck),
		shimStale: make(map[string]string),
	}
}

func (s *FakeIncidentState) PortMode() ports.Mode         { return ports.ModeReplay }
func (s *FakeIncidentState) ClassifyFailureCount() uint32 { return s.failures.Load() }
func (s *FakeIncidentState) IncClassifyFailure() uint32   { return s.failures.Add(1) }
func (s *FakeIncidentState) ResetClassifyFailure()        { s.failures.Store(0) }

func (s *FakeIncidentState) SpoolFoldStuckSnapshot() map[string]ports.SpoolFoldStuck {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]ports.SpoolFoldStuck, len(s.spoolFold))
	for k, v := range s.spoolFold {
		out[k] = v
	}
	return out
}

func (s *FakeIncidentState) RemoteShimStaleSnapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.shimStale))
	for k, v := range s.shimStale {
		out[k] = v
	}
	return out
}

type FakeBotLamp struct {
	mu    sync.Mutex
	lamps map[ports.BotID]string
	err   error
}

func NewFakeBotLamp() *FakeBotLamp { return &FakeBotLamp{lamps: make(map[ports.BotID]string)} }

func (l *FakeBotLamp) PortMode() ports.Mode { return ports.ModeReplay }

func (l *FakeBotLamp) BotLamp(ctx context.Context, botID ports.BotID, _ *ports.RunID) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return "", l.err
	}
	if v, ok := l.lamps[botID]; ok {
		return v, nil
	}
	return "off", nil
}

type FakeControllerRuntime struct {
	mu  sync.Mutex
	log *CallLog
	err error
}

func NewFakeControllerRuntime(log *CallLog) *FakeControllerRuntime {
	return &FakeControllerRuntime{log: log}
}

func (c *FakeControllerRuntime) PortMode() ports.Mode { return ports.ModeReplay }

func (c *FakeControllerRuntime) SpawnSupervisorController(ctx context.Context, generation int64) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("controller_runtime", "spawn_supervisor_controller", map[string]any{"generation": generation})
	return c.err
}

type FakeCandidateSwitch struct {
	mu       sync.Mutex
	log      *CallLog
	switched bool
	err      error
}

func NewFakeCandidateSwitch(log *CallLog) *FakeCandidateSwitch {
	return &FakeCandidateSwitch{log: log, switched: true}
}

func (c *FakeCandidateSwitch) PortMode() ports.Mode { return ports.ModeReplay }

func (c *FakeCandidateSwitch) SwitchSupervisorCandidate(ctx context.Context, next, reason string, resetAt *string) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Record("candidate_switch", "switch", map[string]any{"next": next, "reason": reason, "reset_at": resetAt})
	if c.err != nil {
		return false, c.err
	}
	return c.switched, nil
}

type FakeDaemonConnection struct {
	connected atomic.Bool
}

func NewFakeDaemonConnection(connected bool) *FakeDaemonConnection {
	d := &FakeDaemonConnection{}
	d.connected.Store(connected)
	return d
}

func (d *FakeDaemonConnection) PortMode() ports.Mode  { return ports.ModeReplay }
func (d *FakeDaemonConnection) DaemonConnected() bool { return d.connected.Load() }

type FakeConfigProjection struct {
	mu  sync.Mutex
	log *CallLog
	cfg map[string]any
	err error
}

func NewFakeConfigProjection(log *CallLog) *FakeConfigProjection {
	return &FakeConfigProjection{log: log, cfg: make(map[string]any)}
}

func (p *FakeConfigProjection) PortMode() ports.Mode { return ports.ModeReplay }

func (p *FakeConfigProjection) UpdateAndProject(ctx context.Context, fn func(cfg map[string]any) error) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log.Record("config_projection", "update_and_project", nil)
	if p.err != nil {
		return p.err
	}
	if p.cfg == nil {
		p.cfg = make(map[string]any)
	}
	return fn(p.cfg)
}

type FakeHost struct {
	Log               *CallLog
	DB                *FakeDBContext
	Clock             *FakeClock
	BotLock           *FakeBotLock
	EventSink         *FakeEventSink
	TurnEvents        *FakeTurnEvents
	HostRuntime       *FakeHostRuntime
	Herdr             *FakeHerdrPort
	RunPaneReader     *FakeRunPaneReader
	HostExec          *FakeHostExecPort
	Transcripts       *FakeTranscriptAccess
	PaneProbe         *FakePaneProbe
	ProcEnv           *FakeProcEnv
	KindProbe         *FakeKindProbe
	Capture           *FakeCaptureParser
	Quota             *FakeQuotaAccess
	SystemMessages    *FakeSystemMessageWriter
	BgTasks           *FakeBgTasks
	RuntimeMeta       *FakeRuntimeMeta
	ApiBot            *FakeApiBotPort
	JudgeLLM          *FakeJudgeLLM
	Maintenance       *FakeMaintenancePort
	TurnClose         *FakeTurnCloseServices
	TurnControl       *FakeTurnControl
	SupervisorTurnOps *FakeSupervisorTurnOps
	SupervisorQuota   *FakeSupervisorQuotaOps
	JudgeOps          *FakeJudgeOps
	HostProbes        *FakeHostProbes
	LocalAccountView  *FakeLocalAccountView
	IncidentState     *FakeIncidentState
	BotLamp           *FakeBotLamp
	ControllerRuntime *FakeControllerRuntime
	CandidateSwitch   *FakeCandidateSwitch
	DaemonConnection  *FakeDaemonConnection
	ConfigProjection  *FakeConfigProjection
}

func NewFakeHost(conn *sql.DB, dataDir string, initialMS ports.UnixMillis) *FakeHost {
	log := NewCallLog()
	return &FakeHost{
		Log:               log,
		DB:                NewFakeDBContext(conn),
		Clock:             NewFakeClock(initialMS),
		BotLock:           NewFakeBotLock(),
		EventSink:         NewFakeEventSink(log),
		TurnEvents:        NewFakeTurnEvents(log),
		HostRuntime:       NewFakeHostRuntime(log),
		Herdr:             NewFakeHerdrPort(log),
		RunPaneReader:     NewFakeRunPaneReader(),
		HostExec:          NewFakeHostExecPort(log),
		Transcripts:       NewFakeTranscriptAccess(),
		PaneProbe:         NewFakePaneProbe(),
		ProcEnv:           NewFakeProcEnv(),
		KindProbe:         NewFakeKindProbe(),
		Capture:           &FakeCaptureParser{},
		Quota:             NewFakeQuotaAccess(log),
		SystemMessages:    NewFakeSystemMessageWriter(log),
		BgTasks:           &FakeBgTasks{},
		RuntimeMeta:       NewFakeRuntimeMeta(dataDir),
		ApiBot:            NewFakeApiBotPort(log),
		JudgeLLM:          NewFakeJudgeLLM(log),
		Maintenance:       &FakeMaintenancePort{},
		TurnClose:         NewFakeTurnCloseServices(log),
		TurnControl:       NewFakeTurnControl(log),
		SupervisorTurnOps: NewFakeSupervisorTurnOps(log),
		SupervisorQuota:   NewFakeSupervisorQuotaOps(log),
		JudgeOps:          NewFakeJudgeOps(log),
		HostProbes:        NewFakeHostProbes(log),
		LocalAccountView:  NewFakeLocalAccountView(),
		IncidentState:     NewFakeIncidentState(),
		BotLamp:           NewFakeBotLamp(),
		ControllerRuntime: NewFakeControllerRuntime(log),
		CandidateSwitch:   NewFakeCandidateSwitch(log),
		DaemonConnection:  NewFakeDaemonConnection(true),
		ConfigProjection:  NewFakeConfigProjection(log),
	}
}

func (h *FakeHost) RuntimeSet() *ports.RuntimeSet {
	return &ports.RuntimeSet{
		Mode:               ports.ModeReplay,
		DBContext:          h.DB,
		Clock:              h.Clock,
		BotLock:            h.BotLock,
		EventSink:          h.EventSink,
		TurnEvents:         h.TurnEvents,
		HostRuntime:        h.HostRuntime,
		HerdrPort:          h.Herdr,
		RunPaneReader:      h.RunPaneReader,
		StyledPaneReader:   h.RunPaneReader,
		HostExec:           h.HostExec,
		Transcripts:        h.Transcripts,
		PaneProbe:          h.PaneProbe,
		ProcEnv:            h.ProcEnv,
		KindProbe:          h.KindProbe,
		CaptureParser:      h.Capture,
		QuotaAccess:        h.Quota,
		SystemMessages:     h.SystemMessages,
		BgTasks:            h.BgTasks,
		RuntimeMeta:        h.RuntimeMeta,
		ApiBot:             h.ApiBot,
		JudgeLLM:           h.JudgeLLM,
		Maintenance:        h.Maintenance,
		TurnClose:          h.TurnClose,
		TurnControl:        h.TurnControl,
		SupervisorTurnOps:  h.SupervisorTurnOps,
		SupervisorQuotaOps: h.SupervisorQuota,
		JudgeOps:           h.JudgeOps,
		HostProbes:         h.HostProbes,
		LocalAccountView:   h.LocalAccountView,
		IncidentState:      h.IncidentState,
		BotLamp:            h.BotLamp,
		ControllerRuntime:  h.ControllerRuntime,
		CandidateSwitch:    h.CandidateSwitch,
		DaemonConnection:   h.DaemonConnection,
		ConfigProjection:   h.ConfigProjection,
	}
}
