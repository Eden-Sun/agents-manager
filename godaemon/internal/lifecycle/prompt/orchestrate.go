package prompt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/localslash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	defaultCacheTTLSecs = 300
	turnByRequestSQL    = "SELECT * FROM turns WHERE conversation_id=? AND client_request_id=?"
	unknownTurnSQL      = "SELECT * FROM turns WHERE conversation_id=? AND delivery='unknown' AND status='in_flight' LIMIT 1"
	directTurnSQL       = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, prompt_text, auto_resend)\n         SELECT ?, ?, ?, 'web', 'in_flight', 'pending', ?, ?, ?, 0\n          WHERE EXISTS (\n              SELECT 1 FROM runs\n               WHERE id = ? AND bot_id = ? AND state = 'running'\n                 AND pane_id IS ? AND herdr_session IS ? AND native_session_id IS ?\n          ) AND "
	directMsgSQL        = "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, relay_unverified, relay_auth, sent_via, reply_quote_json, created_at) VALUES (?,?,?,'user',?,'web',?,?,?,?,?,?)"
	relayDispatchMsg    = "專家派工的依據已失效（開關已關、角色或所屬專案已變更）：沒有送出；請改送管理者"
	sendNowCommitMsg    = "送出鍵已經生效了，但回合的狀態還沒寫成；daemon 會自己補上，用同一個 client_request_id 重送會拿到這一則、不會再打一次。"
)

var (
	_ SendNowDeliver      = queue.SendNow{}
	_ ClaudeSteerDelivery = queue.SendNow{}
	_ InterruptSettle     = (*stop.Service)(nil)
)

func relayAllowedParamsSQL() string {
	return "(SELECT " + turnctl.RelayAllowedSQL("ra.f", "ra.t", "ra.a") + " FROM (SELECT ? AS f, ? AS t, ? AS a) ra)"
}

type Attachment struct {
	ID   string
	Name string
	Mime string
	Size int64
	Path string
}

type Attachments interface {
	Resolve(ctx context.Context, bot ports.BotID, ids []string) ([]Attachment, error)
	Bind(ctx context.Context, msgID string, files []Attachment) error
	DeliverText(text string, files []Attachment) string
}

type ReplyComposer interface {
	Compose(text string, replyJSON *string) string
}

type APIPromptErrorKind int

const (
	APIPromptUnconfirmed APIPromptErrorKind = iota + 1
	APIPromptRefused
	APIPromptModelChanged
)

type APIPromptError struct {
	Kind   APIPromptErrorKind
	Reason string
	From   string
	To     string
}

func (e *APIPromptError) Error() string { return e.Reason }

type APIBot interface {
	APINativePromptTTL(ctx context.Context, bot ports.BotID, text, clientRequestID string, ttlSecs int64, attachmentIDs []string, replyJSON *string) (ports.PromptOut, error)
}

type Ledger interface {
	IngestUserPrompt(ctx context.Context, relay RelaySrc, bot ports.BotID, msgID, turnID, text string)
}

type Shares interface {
	ResolveShareToken(ctx context.Context, token string) (*string, error)
	TouchShare(ctx context.Context, bot ports.BotID)
}

type Handoffs interface {
	RefuseHandedOff(ctx context.Context, bot ports.BotID) error
}

type IdleWake interface {
	IdleSleepWakeLocked(ctx context.Context, bot ports.BotID, why string) error
}

type InterruptSettle interface {
	SettleLocked(ctx context.Context, bot ports.BotID, evidence stop.Evidence) error
}

type AgyInsert interface {
	AlreadyInserted(ctx context.Context, bot db.Bot, clientRequestID, text string, replyJSON *string) (*ports.PromptOut, error)
}

type KeepWarm interface {
	NotePrompt(ctx context.Context, bot ports.BotID, clientRequestID string)
}

type BusySend interface {
	RefuseIfSlotTaken(ctx context.Context, conv string, class ports.QueueClass) error
	QueueAwaitingIdle(ctx context.Context, conv string, bot ports.BotID, text, deliver, clientRequestID string, relay RelaySrc, files []Attachment) (ports.PromptOut, error)
}

type Flushes interface {
	ScheduleFlushQueued(bot ports.BotID)
	ScheduleFlushRetry(bot ports.BotID, after time.Duration)
}

type SendNowConfig interface {
	CodexInstantInterrupt(ctx context.Context) bool
	AgySendNowSteer(ctx context.Context) bool
	CodexRunningVersion(run db.Run) *string
}

type AgyBusy interface {
	Restore(ctx context.Context, run db.Run) error
	WaitingOnBackground(run ports.RunID, turn ports.TurnID) bool
}

type ResumeGate interface {
	Check(ctx context.Context, bot db.Bot, run db.Run, conv string) (expected string, left time.Duration, waiting bool)
	Wired() error
}

type InterruptGrace interface {
	Hold(ctx context.Context, bot db.Bot, run db.Run, conv string) (time.Duration, bool)
	Wired() error
}

type ComposerDraft interface {
	Clear(ctx context.Context, c Client, run db.Run, bot db.Bot, expect string, interrupting bool) error
	WithDraft(ctx context.Context, c Client, run db.Run, bot db.Bot, err error) error
}

type Steering interface {
	Steer(ctx context.Context, guard ports.BotLockGuard, c Client, run db.Run, bot db.Bot, turn db.Turn, text, deliver, clientRequestID string, mode queue.Mode, files []Attachment, relay RelaySrc, replaces string) (ports.PromptOut, error)
}

type DeliveryExec interface {
	PlanDelivery(ctx context.Context, c Client, run db.Run, bot db.Bot, deliver string, sendNowActive bool) (delivery.Plan, *delivery.Delivered, error)
	ExecuteDelivery(ctx context.Context, c Client, run db.Run, bot db.Bot, deliver string, plan delivery.Plan) (delivery.Delivered, error)
}

type SendNowDeliver interface {
	Deliver(ctx context.Context, guard ports.BotLockGuard, c queue.RunClient, run db.Run, bot db.Bot, text string, plan queue.Plan, interrupted db.Turn, newTurn ports.TurnID) (queue.SendNowOutcome, error)
}

type Watchers interface {
	ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	ArmLateProof(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
}

type OrchestratorDeps struct {
	Store       *db.CoreStore
	Locks       ports.BotLock
	Runs        Runs
	Prompts     *Prompts
	Guards      *Guards
	Resume      ResumeAcceptor
	Maintenance ports.MaintenancePort
	Owed        OwedDelivery
	Interrupt   InterruptSettle
	API         APIBot
	Ledger      Ledger
	Shares      Shares
	Handoffs    Handoffs
	Wake        IdleWake
	Attach      Attachments
	Reply       ReplyComposer
	AgyInsert   AgyInsert
	KeepWarm    KeepWarm
	Busy        BusySend
	Flush       Flushes
	SendNowCfg  SendNowConfig
	AgyBusy     AgyBusy
	ResumeGate  ResumeGate
	Grace       InterruptGrace
	Draft       ComposerDraft
	Steer       Steering
	Delivery    DeliveryExec
	SendNow     SendNowDeliver
	Watch       Watchers
	Images      AgyImages
	Config      ports.ConfigReader
	Clock       ports.Clock
	OnPhone     func(bot string) bool
	BeginTyping func(bot ports.BotID, turn ports.TurnID) (end func())
}

type Orchestrator struct {
	d OrchestratorDeps

	beforeTurnCommit func(bot string)
	beforeTyping     func(bot string)
}

func NewOrchestrator(d OrchestratorDeps) (*Orchestrator, error) {
	if d.Store == nil || d.Locks == nil || d.Runs == nil || d.Prompts == nil || d.Guards == nil || d.Resume == nil || d.Maintenance == nil ||
		d.Owed == nil || d.Interrupt == nil || d.API == nil || d.Ledger == nil || d.Shares == nil || d.Handoffs == nil || d.Wake == nil ||
		d.Attach == nil || d.Reply == nil || d.AgyInsert == nil || d.KeepWarm == nil || d.Busy == nil || d.Flush == nil || d.SendNowCfg == nil ||
		d.AgyBusy == nil || d.ResumeGate == nil || d.Grace == nil || d.Draft == nil || d.Steer == nil || d.Delivery == nil || d.SendNow == nil ||
		d.Watch == nil || d.Images == nil {
		return nil, ErrMissingDeps
	}
	return &Orchestrator{d: d}, nil
}

type PromptRequest struct {
	BotID           string
	Text            string
	ClientRequestID string
	AttachmentIDs   []string
	Relay           RelaySrc
	QueueIfBusy     bool
	QueueAwaitsIdle bool
	YieldsToWaiting bool
	Admission       Admission
	SendNow         bool
	ClearDraft      *string
	ExpectedRun     *string
	Replaces        string
}

func lcBad(msg string) *ports.LcError { return &ports.LcError{Kind: ports.LcBad, Message: msg} }

func (o *Orchestrator) Prompt(ctx context.Context, bot, text, crid string) (ports.PromptOut, error) {
	return o.PromptWithAttachmentsAndRelay(ctx, bot, text, crid, nil, nil)
}

func (o *Orchestrator) PromptWith(ctx context.Context, bot, text, crid string, attachments []string) (ports.PromptOut, error) {
	return o.PromptWithAttachmentsAndRelay(ctx, bot, text, crid, attachments, nil)
}

func (o *Orchestrator) PromptRelayed(ctx context.Context, bot, text, crid string, attachments []string, from *string) (ports.PromptOut, error) {
	return o.PromptWithAttachmentsAndRelay(ctx, bot, text, crid, attachments, from)
}

func (o *Orchestrator) PromptWithAttachmentsAndRelay(ctx context.Context, bot, text, crid string, attachments []string, from *string) (ports.PromptOut, error) {
	return o.inner(ctx, PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, AttachmentIDs: attachments, Relay: TrustedRelay(from)}, nil)
}

func (o *Orchestrator) PromptFromAPI(ctx context.Context, bot, text, crid string, attachments []string, relay RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	return o.inner(ctx, PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, AttachmentIDs: attachments, Relay: relay, YieldsToWaiting: !relay.Daemon && !sendNow && clearDraft == nil, SendNow: sendNow, ClearDraft: clearDraft}, nil)
}

func (o *Orchestrator) PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	return o.inner(ctx, PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, AttachmentIDs: attachments, Relay: relay, QueueIfBusy: true, QueueAwaitsIdle: true, SendNow: sendNow, ClearDraft: clearDraft}, nil)
}

func (o *Orchestrator) PromptFromShareWithToken(ctx context.Context, bot, text, crid string, attachments []string, relay RelaySrc, queueIfBusy bool, token string) (ports.PromptOut, error) {
	return o.inner(ctx, PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, AttachmentIDs: attachments, Relay: relay, QueueIfBusy: queueIfBusy, QueueAwaitsIdle: queueIfBusy}, &token)
}

func (o *Orchestrator) PromptRelayedQueueable(ctx context.Context, bot, text, crid string, from *string, class ports.QueueClass) (ports.PromptOut, error) {
	return o.inner(ctx, PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, Relay: RelaySrc{From: from, QueueClass: class}, QueueIfBusy: true}, nil)
}

func (o *Orchestrator) PromptExpectRun(ctx context.Context, bot, text, crid, expectedRun string) (ports.PromptOut, error) {
	return o.inner(ctx, PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, Relay: DaemonSystemRelay(), ExpectedRun: &expectedRun}, nil)
}

func (o *Orchestrator) PromptControlPlane(ctx context.Context, bot, text, crid string, from *string) (ports.PromptOut, error) {
	relay := TrustedRelay(from)
	relay.Daemon = true
	return o.inner(ctx, PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, Relay: relay, Admission: AdmissionControlPlane}, nil)
}

func (o *Orchestrator) QueueNudge(ctx context.Context, conv, bot, text, crid, from string) (string, error) {
	out, err := o.d.Prompts.QueueForNextTurn(ctx, conv, bot, text, text, crid, DaemonNoticeRelay(&from))
	return out.TurnID, err
}

func (o *Orchestrator) apiPrompt(ctx context.Context, req PromptRequest, shareToken *string) (ports.PromptOut, error) {
	r := req.Relay
	if r.From != nil || r.Unverified || r.QueueClass != ports.QueueClassUser || req.QueueIfBusy || req.QueueAwaitsIdle || req.Admission != AdmissionGated ||
		req.SendNow || req.ClearDraft != nil || shareToken != nil || req.ExpectedRun != nil {
		return ports.PromptOut{}, lcBad("api_native_prompt_unsupported")
	}
	if strings.TrimSpace(req.Text) == "" || strings.TrimSpace(req.ClientRequestID) == "" {
		return ports.PromptOut{}, lcBad("api_native_prompt_invalid")
	}
	ttl := int64(defaultCacheTTLSecs)
	if r.CacheTTL != nil {
		ttl = *r.CacheTTL
	}
	out, err := o.d.API.APINativePromptTTL(ctx, ports.BotID(req.BotID), req.Text, req.ClientRequestID, ttl, req.AttachmentIDs, r.ReplyJSON)
	if err != nil {
		var ae *APIPromptError
		if !errors.As(err, &ae) {
			return ports.PromptOut{}, lcUpstream("api_native_prompt_unconfirmed")
		}
		switch ae.Kind {
		case APIPromptRefused:
			return ports.PromptOut{}, lcConflict(ae.Reason, map[string]any{"reason": ae.Reason})
		case APIPromptModelChanged:
			return ports.PromptOut{}, lcConflict("api_model_changed", map[string]any{"reason": "api_model_changed", "checkpoint_model": ae.From, "current_model": ae.To})
		case APIPromptUnconfirmed:
		}
		return ports.PromptOut{}, lcUpstream("api_native_prompt_unconfirmed")
	}
	o.d.Ledger.IngestUserPrompt(ctx, r, ports.BotID(req.BotID), out.MessageID, out.TurnID, req.Text)
	return out, nil
}

func (o *Orchestrator) inner(ctx context.Context, req PromptRequest, shareToken *string) (ports.PromptOut, error) {
	if req.BotID == "" {
		return ports.PromptOut{}, lcNotFound("bot")
	}
	bot, err := readBot(ctx, o.d.Store, req.BotID)
	if err != nil {
		return ports.PromptOut{}, lcUpstream("bot_kind_unconfirmed")
	}
	if bot == nil {
		return ports.PromptOut{}, lcNotFound("bot")
	}
	if kinds.IsAPI(bot.Kind) {
		return o.apiPrompt(ctx, req, shareToken)
	}
	guard, err := o.d.Locks.LockBot(ctx, ports.BotID(req.BotID))
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	defer guard.Unlock()
	return o.innerLocked(ctx, guard, req, shareToken)
}

func (o *Orchestrator) PromptExpectRunLocked(ctx context.Context, guard ports.BotLockGuard, bot, text, crid, expectedRun string) (ports.PromptOut, error) {
	if guard == nil || bot == "" {
		return ports.PromptOut{}, lcNotFound("bot")
	}
	if err := ownLock(guard, bot); err != nil {
		return ports.PromptOut{}, err
	}
	req := PromptRequest{BotID: bot, Text: text, ClientRequestID: crid, Relay: DaemonSystemRelay(), ExpectedRun: &expectedRun}
	row, err := readBot(ctx, o.d.Store, bot)
	if err != nil {
		return ports.PromptOut{}, lcUpstream("bot_kind_unconfirmed")
	}
	if row == nil {
		return ports.PromptOut{}, lcNotFound("bot")
	}
	if kinds.IsAPI(row.Kind) {
		return o.apiPrompt(ctx, req, nil)
	}
	return o.innerLocked(ctx, guard, req, nil)
}

func (o *Orchestrator) gatesWired(req PromptRequest) error {
	if err := o.d.ResumeGate.Wired(); err != nil {
		return err
	}
	if heldByGrace(req) {
		return o.d.Grace.Wired()
	}
	return nil
}

func heldByGrace(req PromptRequest) bool {
	usersOwn := req.QueueAwaitsIdle && req.Relay.From == nil
	return req.QueueIfBusy && !usersOwn
}

func (o *Orchestrator) innerLocked(ctx context.Context, guard ports.BotLockGuard, req PromptRequest, shareToken *string) (ports.PromptOut, error) {
	detached, cancel, derr := detachAfterLock(ctx)
	if derr != nil {
		return ports.PromptOut{}, lcUp(derr)
	}
	defer cancel()
	ctx = detached
	if err := o.gatesWired(req); err != nil {
		return ports.PromptOut{}, err
	}
	if shareToken != nil {
		valid, err := o.d.Shares.ResolveShareToken(ctx, *shareToken)
		if err != nil {
			return ports.PromptOut{}, lcUp(err)
		}
		if valid == nil || *valid != req.BotID {
			return ports.PromptOut{}, lcNotFound("bot")
		}
		o.d.Shares.TouchShare(ctx, ports.BotID(req.BotID))
	}
	if err := o.d.Handoffs.RefuseHandedOff(ctx, ports.BotID(req.BotID)); err != nil {
		return ports.PromptOut{}, err
	}
	if err := o.d.Wake.IdleSleepWakeLocked(ctx, ports.BotID(req.BotID), "有新的訊息要送進來"); err != nil {
		slog.Warn("could not wake a sleeping bot for a prompt", "bot", req.BotID, "error", err)
	}
	if err := o.d.Interrupt.SettleLocked(ctx, ports.BotID(req.BotID), stop.EvidenceNothing); err != nil {
		slog.Warn("上一次打斷欠著的收尾還是寫不進去", "bot", req.BotID, "error", err)
	}
	if err := o.d.Owed.SettleLocked(ctx, ports.BotID(req.BotID)); err != nil {
		slog.Warn("欠著的送達結果還是寫不進去", "bot", req.BotID, "error", err)
	}
	if o.d.BeginTyping != nil {
		defer o.d.BeginTyping(ports.BotID(req.BotID), "")()
	}
	done, ready, err := o.gate(ctx, guard, req)
	if err != nil || ready == nil {
		return done, err
	}
	return o.commitAndDeliver(ctx, guard, req, *ready)
}

type ready struct {
	bot           db.Bot
	conv          string
	files         []Attachment
	deliver       string
	run           db.Run
	client        Client
	plan          delivery.Plan
	interrupted   *db.Turn
	sendNow       *string
	sendNowActive bool
}

type preGate struct {
	bot     db.Bot
	conv    string
	files   []Attachment
	deliver string
}

func (o *Orchestrator) gate(ctx context.Context, guard ports.BotLockGuard, req PromptRequest) (ports.PromptOut, *ready, error) {
	pre, done, err := o.gatePre(ctx, req)
	if err != nil || done != nil {
		return deref(done), nil, err
	}
	run, done, err := o.gateRun(ctx, req, pre)
	if err != nil || done != nil {
		return deref(done), nil, err
	}
	send, done, err := o.gateSend(ctx, req, pre, run)
	if err != nil || done != nil {
		return deref(done), nil, err
	}
	return o.gateDeliver(ctx, guard, req, pre, run, send)
}

func deref(p *ports.PromptOut) ports.PromptOut {
	if p == nil {
		return ports.PromptOut{}
	}
	return *p
}

func doneOut(out ports.PromptOut, err error) (*ports.PromptOut, error) {
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (o *Orchestrator) gatePre(ctx context.Context, req PromptRequest) (preGate, *ports.PromptOut, error) {
	if strings.TrimSpace(req.ClientRequestID) == "" {
		return preGate{}, nil, lcBad("client_request_id must not be empty")
	}
	bot, err := readBot(ctx, o.d.Store, req.BotID)
	if err != nil {
		return preGate{}, nil, lcUp(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return preGate{}, nil, lcNotFound("bot")
	}
	var project *db.Project
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		var err error
		project, err = db.Fetch[db.Project](ctx, q, bot.ProjectID)
		return err
	}); err != nil {
		return preGate{}, nil, lcUp(err)
	}
	if project == nil || project.DeletedAt != nil {
		return preGate{}, nil, lcNotFound("project")
	}
	conv, err := db.EnsureConversationID(ctx, o.d.Store, req.BotID)
	if err != nil {
		return preGate{}, nil, lcUp(err)
	}
	files, err := o.d.Attach.Resolve(ctx, ports.BotID(req.BotID), req.AttachmentIDs)
	if err != nil {
		return preGate{}, nil, lcBad(err.Error())
	}
	deliver := panetext.ForPane(bot.Kind, o.d.Reply.Compose(o.d.Attach.DeliverText(req.Text, files), req.Relay.ReplyJSON))
	if panetext.NothingLeft(req.Text, deliver) {
		return preGate{}, nil, lcBad("the prompt is empty once invisible characters and terminal escapes are removed")
	}
	var existing *db.Turn
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		var err error
		existing, err = turnByRequest(ctx, q, conv, req.ClientRequestID)
		return err
	}); err != nil {
		return preGate{}, nil, lcUp(err)
	}
	if existing != nil {
		if err := o.d.Prompts.CheckSameText(ctx, *existing, req.Text, req.Relay.ReplyJSON); err != nil {
			return preGate{}, nil, err
		}
		out, err := o.d.Prompts.AnswerForTurn(ctx, *existing)
		done, err := doneOut(out, err)
		return preGate{}, done, err
	}
	inserted, err := o.d.AgyInsert.AlreadyInserted(ctx, *bot, req.ClientRequestID, req.Text, req.Relay.ReplyJSON)
	if err != nil {
		return preGate{}, nil, err
	}
	if inserted != nil {
		return preGate{}, inserted, nil
	}
	o.d.KeepWarm.NotePrompt(ctx, ports.BotID(req.BotID), req.ClientRequestID)
	if req.QueueAwaitsIdle {
		if err := o.d.Busy.RefuseIfSlotTaken(ctx, conv, req.Relay.QueueClass); err != nil {
			return preGate{}, nil, err
		}
	}
	if r := MaintenanceRefusal(ctx, o.d.Maintenance, req.Admission); r != nil {
		return preGate{}, nil, r
	}
	if r := o.metaStopRefusal(ctx, *bot); r != nil {
		return preGate{}, nil, r
	}
	return preGate{bot: *bot, conv: conv, files: files, deliver: deliver}, nil, nil
}

func turnByRequest(ctx context.Context, q db.CoreConn, conv, crid string) (*db.Turn, error) {
	ids, err := messageIDs(ctx, q, "SELECT id FROM turns WHERE conversation_id=? AND client_request_id=?", conv, crid)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return db.Fetch[db.Turn](ctx, q, ids[0])
}

func (o *Orchestrator) queueAwaiting(ctx context.Context, req PromptRequest, pre preGate) (ports.PromptOut, error) {
	out, err := o.d.Busy.QueueAwaitingIdle(ctx, pre.conv, ports.BotID(req.BotID), req.Text, pre.deliver, req.ClientRequestID, req.Relay, pre.files)
	if err == nil {
		if e := o.d.Images.Begin(ctx, ports.BotID(req.BotID), ports.TurnID(out.TurnID), pre.conv); e != nil {
			slog.Warn("agy images: turn snapshot not taken", "turn", out.TurnID, "error", e)
		}
	}
	return out, err
}

func (o *Orchestrator) gateRun(ctx context.Context, req PromptRequest, pre preGate) (db.Run, *ports.PromptOut, error) {
	run, err := readActiveRun(ctx, o.d.Store, req.BotID)
	if err != nil {
		return db.Run{}, nil, lcUp(err)
	}
	if o.onPhone(req.BotID) {
		if req.ExpectedRun == nil && (req.QueueAwaitsIdle || req.QueueIfBusy) {
			done, err := doneOut(o.queueAwaiting(ctx, req, pre))
			return db.Run{}, done, err
		}
		return db.Run{}, nil, phoneRefusal()
	}
	if run == nil {
		return db.Run{}, nil, lcConflict("bot has no active run", map[string]any{})
	}
	if run.State != "running" {
		return db.Run{}, nil, lcConflict("run is not running", map[string]any{"run_id": run.ID, "state": run.State})
	}
	if r := metaSwitchRefusal(pre.bot, *run); r != nil {
		return db.Run{}, nil, r
	}
	if r := o.metaLaunchedRefusal(ctx, pre.bot, *run); r != nil {
		return db.Run{}, nil, r
	}
	if kinds.Harness(pre.bot.Kind) == "claude" && run.AgentStatus == "blocked" {
		accepted, err := o.d.Resume.AcceptIfShown(ctx, *run)
		if err != nil {
			return db.Run{}, nil, paneGuardRetry(*run, ColdResumePending)
		}
		if accepted {
			again, err := readActiveRun(ctx, o.d.Store, req.BotID)
			if err != nil {
				return db.Run{}, nil, lcUp(err)
			}
			if again == nil {
				return db.Run{}, nil, paneGuardRetry(*run, "run_changed")
			}
			run = again
		}
	}
	if want := req.ExpectedRun; want != nil {
		var queued *db.Turn
		if err := o.d.Store.Read(func(q db.CoreConn) error {
			var err error
			queued, err = db.QueuedTurnForBot(ctx, q, req.BotID)
			return err
		}); err != nil {
			return db.Run{}, nil, lcUp(err)
		}
		if run.ID != *want || run.AgentStatus != "idle" || queued != nil {
			return db.Run{}, nil, lcConflict("superseded_run", map[string]any{"expected_run_id": *want, "run_id": run.ID, "agent_status": run.AgentStatus})
		}
	}
	if req.QueueAwaitsIdle {
		inFlight, err := readInFlight(ctx, o.d.Store, run.ID)
		if err != nil {
			return db.Run{}, nil, lcUp(err)
		}
		behind, err := o.userTurnsAhead(ctx, pre.conv)
		if err != nil {
			return db.Run{}, nil, lcUp(err)
		}
		if inFlight != nil || run.AgentStatus != "idle" || behind {
			out, err := o.queueAwaiting(ctx, req, pre)
			if err == nil && (behind || pre.bot.Kind == "agy") {
				o.d.Flush.ScheduleFlushQueued(ports.BotID(req.BotID))
			}
			done, err := doneOut(out, err)
			return db.Run{}, done, err
		}
	}
	if run.AgentStatus == "blocked" {
		return db.Run{}, nil, lcConflict("agent is blocked; answer the prompt first", map[string]any{"run_id": run.ID})
	}
	if req.QueueIfBusy && !req.QueueAwaitsIdle {
		behind, err := o.userTurnsAhead(ctx, pre.conv)
		if err != nil {
			return db.Run{}, nil, lcUp(err)
		}
		if behind {
			out, err := o.d.Prompts.QueueForNextTurn(ctx, pre.conv, req.BotID, req.Text, pre.deliver, req.ClientRequestID, req.Relay)
			if err == nil {
				o.d.Flush.ScheduleFlushQueued(ports.BotID(req.BotID))
			}
			done, err := doneOut(out, err)
			return db.Run{}, done, err
		}
	}
	if req.YieldsToWaiting {
		done, err := o.yieldToWaiting(ctx, req, pre, run.ID)
		return *run, done, err
	}
	return *run, nil, nil
}

func (o *Orchestrator) yieldToWaiting(ctx context.Context, req PromptRequest, pre preGate, run string) (*ports.PromptOut, error) {
	inFlight, err := readInFlight(ctx, o.d.Store, run)
	if err != nil {
		return nil, lcUp(err)
	}
	if inFlight != nil {
		return nil, nil
	}
	if behind, err := o.userTurnsAhead(ctx, pre.conv); err != nil {
		return nil, lcUp(err)
	} else if !behind {
		return nil, nil
	}
	out, err := o.queueAwaiting(ctx, req, pre)
	if err == nil {
		o.d.Flush.ScheduleFlushQueued(ports.BotID(req.BotID))
	}
	return doneOut(out, err)
}

func (o *Orchestrator) userTurnsAhead(ctx context.Context, conv string) (bool, error) {
	var ahead turnctl.UserQueue
	err := o.d.Store.Read(func(q db.CoreConn) (err error) {
		ahead, err = turnctl.ReadUserQueue(ctx, q, conv)
		return err
	})
	return ahead.Queued > 0, err
}

func (o *Orchestrator) onPhone(bot string) bool { return o.d.OnPhone != nil && o.d.OnPhone(bot) }

func phoneRefusal() *ports.LcError {
	return lcConflict("phone_mode", map[string]any{"message": "這顆 bot 在電話模式，結束後才會收新的訊息", "sent": false})
}

type sendGate struct {
	interrupted   *db.Turn
	sendNow       *string
	sendNowActive bool
	mode          queue.Mode
}

func (o *Orchestrator) gateSend(ctx context.Context, req PromptRequest, pre preGate, run db.Run) (sendGate, *ports.PromptOut, error) {
	bot := pre.bot
	inFlight, err := readInFlight(ctx, o.d.Store, run.ID)
	if err != nil {
		return sendGate{}, nil, lcUp(err)
	}
	if inFlight == nil && stopIdlePending(ctx, o.d.Store, o.d.Runs, bot.Kind, run) {
		if req.QueueAwaitsIdle || req.QueueIfBusy {
			done, err := o.queueAndRetry(ctx, req, pre, stopIdleRetryAfter)
			return sendGate{}, done, err
		}
		return sendGate{}, nil, lcConflict(ports.ReasonStopUnconfirmed, map[string]any{"run_id": run.ID, "retry_after_s": int64(stopIdleRetryAfter / time.Second), "message": "the previous stop was not confirmed and no idle evidence has been seen since; wait for the bot to become idle, then resend"})
	}
	refused, mode := queue.Allowed, queue.NoMode
	if req.SendNow {
		if mode, refused, err = o.sendNowGate(ctx, bot, run, inFlight); err != nil {
			return sendGate{}, nil, err
		}
	}
	ok := req.SendNow && refused == queue.Allowed
	var interrupted *db.Turn
	if inFlight != nil {
		if !ok {
			if req.QueueIfBusy {
				done, err := doneOut(o.d.Prompts.QueueForNextTurn(ctx, pre.conv, req.BotID, req.Text, pre.deliver, req.ClientRequestID, req.Relay))
				return sendGate{}, done, err
			}
			detail := map[string]any{"turn_id": inFlight.ID}
			if req.SendNow && refused != queue.Allowed {
				detail["send_now_refused"] = refused.Code()
				detail["send_now_message"] = refused.Message()
			}
			return sendGate{}, nil, lcConflict("a turn is already in flight", detail)
		}
		interrupted = inFlight
	}
	active := ok && interrupted != nil
	var label *string
	if req.SendNow {
		var l string
		switch {
		case refused != queue.Allowed:
			l = refused.Code()
		case interrupted != nil:
			l = "interrupted"
		default:
			l = "idle"
		}
		label = &l
	}
	if expected, left, waiting := o.d.ResumeGate.Check(ctx, bot, run, pre.conv); waiting {
		if req.QueueAwaitsIdle || req.QueueIfBusy {
			done, err := o.queueAndRetry(ctx, req, pre, left)
			return sendGate{}, done, err
		}
		return sendGate{}, nil, lcConflict("resume_unverified", map[string]any{"run_id": run.ID, "session_id": expected, "retry_after_s": max(int64(left/time.Second), 1)})
	}
	if heldByGrace(req) {
		if wait, held := o.d.Grace.Hold(ctx, bot, run, pre.conv); held {
			done, err := o.queueAndRetry(ctx, req, pre, wait)
			return sendGate{}, done, err
		}
	}
	return sendGate{interrupted: interrupted, sendNow: label, sendNowActive: active, mode: mode}, nil, nil
}

func (o *Orchestrator) sendNowGate(ctx context.Context, bot db.Bot, run db.Run, inFlight *db.Turn) (queue.Mode, queue.Refusal, error) {
	codexOn := bot.Kind == "codex" && o.d.SendNowCfg.CodexInstantInterrupt(ctx)
	agyOn := bot.Kind == "agy" && o.d.SendNowCfg.AgySendNowSteer(ctx)
	mode, refused := queue.GateForRun(bot.Kind, run, o.d.SendNowCfg.CodexRunningVersion(run), codexOn, agyOn)
	if inFlight != nil && mode == queue.AgySteer {
		if err := o.d.AgyBusy.Restore(ctx, run); err != nil {
			return queue.NoMode, queue.Allowed, lcUp(err)
		}
		if o.d.AgyBusy.WaitingOnBackground(ports.RunID(run.ID), ports.TurnID(inFlight.ID)) {
			return queue.NoMode, queue.AgyWaitingOnBackground, nil
		}
	}
	return mode, refused, nil
}

func (o *Orchestrator) queueAndRetry(ctx context.Context, req PromptRequest, pre preGate, after time.Duration) (*ports.PromptOut, error) {
	var out ports.PromptOut
	var err error
	if req.QueueAwaitsIdle {
		out, err = o.queueAwaiting(ctx, req, pre)
	} else {
		out, err = o.d.Prompts.QueueForNextTurn(ctx, pre.conv, req.BotID, req.Text, pre.deliver, req.ClientRequestID, req.Relay)
	}
	if err != nil {
		return nil, err
	}
	o.d.Flush.ScheduleFlushRetry(ports.BotID(req.BotID), after)
	return &out, nil
}

func (o *Orchestrator) gateDeliver(ctx context.Context, guard ports.BotLockGuard, req PromptRequest, pre preGate, run db.Run, send sendGate) (ports.PromptOut, *ready, error) {
	if err := o.d.Guards.PaneReadyForPrompt(ctx, pre.bot, run, pre.conv); err != nil {
		return ports.PromptOut{}, nil, err
	}
	var unknown *db.Turn
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		ids, err := messageIDs(ctx, q, "SELECT id FROM turns WHERE conversation_id=? AND delivery='unknown' AND status='in_flight' LIMIT 1", pre.conv)
		if err != nil || len(ids) == 0 {
			return err
		}
		unknown, err = db.Fetch[db.Turn](ctx, q, ids[0])
		return err
	}); err != nil {
		return ports.PromptOut{}, nil, lcUp(err)
	}
	if unknown != nil {
		return ports.PromptOut{}, nil, lcConflict("a previous turn has unknown delivery; abandon it first", map[string]any{"turn_id": unknown.ID})
	}
	c, err := o.d.Runs.ClientForRun(ctx, run)
	if err != nil {
		return ports.PromptOut{}, nil, err
	}
	if req.ClearDraft != nil {
		if err := o.d.Draft.Clear(ctx, c, run, pre.bot, *req.ClearDraft, send.interrupted != nil); err != nil {
			return ports.PromptOut{}, nil, err
		}
	}
	if send.interrupted != nil && (send.mode == queue.CodexSteer || send.mode == queue.ClaudeSteer || send.mode == queue.AgySteer) {
		out, err := o.d.Steer.Steer(ctx, guard, c, run, pre.bot, *send.interrupted, req.Text, pre.deliver, req.ClientRequestID, send.mode, pre.files, req.Relay, req.Replaces)
		return out, nil, err
	}
	plan, not, err := o.d.Delivery.PlanDelivery(ctx, c, run, pre.bot, pre.deliver, send.sendNowActive)
	if err != nil {
		return ports.PromptOut{}, nil, lcUp(err)
	}
	if not != nil {
		return ports.PromptOut{}, nil, o.d.Draft.WithDraft(ctx, c, run, pre.bot, NotAttemptedError(run.ID, not.Reason, not.Retry))
	}
	if send.sendNowActive {
		plan = plan.SubmittingWith(delivery.SubmitSendNow)
	}
	return ports.PromptOut{}, &ready{bot: pre.bot, conv: pre.conv, files: pre.files, deliver: pre.deliver, run: run, client: c, plan: plan,
		interrupted: send.interrupted, sendNow: send.sendNow, sendNowActive: send.sendNowActive}, nil
}

func (o *Orchestrator) admitTurn(ctx context.Context, req PromptRequest, r ready, turnID, msgID string) error {
	var runID *string
	if r.interrupted == nil {
		id := r.run.ID
		runID = &id
	}
	var sentVia *string
	if r.sendNowActive {
		v := "send_now"
		sentVia = &v
	}
	var refusal error
	err := o.d.Store.Write(ctx, func(q db.CoreConn) error {
		if req.Replaces != "" {
			if refusal = holdReplaced(ctx, q, req.Replaces); refusal != nil {
				return refusal
			}
		}
		res, err := q.ExecContext(ctx, directTurnSQL+relayAllowedParamsSQL(), turnID, r.conv, runID, req.ClientRequestID, db.Now(), r.deliver,
			r.run.ID, req.BotID, r.run.PaneID, r.run.HerdrSession, r.run.NativeSessionID, req.Relay.From, req.BotID, req.Relay.Auth)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var granted bool
			if err := queryRow(ctx, q, "SELECT "+relayAllowedParamsSQL(), []any{req.Relay.From, req.BotID, req.Relay.Auth}, &granted); err != nil {
				return err
			}
			if !granted {
				refusal = lcConflict("relay_dispatch_changed", map[string]any{"retryable": true, "sent": false, "message": relayDispatchMsg})
			} else {
				refusal = lcConflict("run_ended", map[string]any{"run_id": r.run.ID, "retryable": true, "sent": false})
			}
			return refusal
		}
		_, err = q.ExecContext(ctx, directMsgSQL, msgID, r.conv, turnID, req.Text, req.Relay.From, req.Relay.Unverified, req.Relay.Auth, sentVia, req.Relay.ReplyJSON, db.Now())
		return err
	})
	if refusal != nil {
		return refusal
	}
	if err != nil {
		return lcUp(err)
	}
	return nil
}

func (o *Orchestrator) uncommitted(runID, turnID, msgID, delivery string, cause error) *ports.LcError {
	r := runID
	return o.d.Owed.Uncommitted(&r, turnID, msgID, delivery, cause)
}

func (o *Orchestrator) commitAndDeliver(ctx context.Context, guard ports.BotLockGuard, req PromptRequest, r ready) (ports.PromptOut, error) {
	if o.beforeTurnCommit != nil {
		o.beforeTurnCommit(req.BotID)
	}
	bot := ports.BotID(req.BotID)
	turnID, msgID := db.NewULID(), db.NewULID()
	if err := o.admitTurn(ctx, req, r, turnID, msgID); err != nil {
		return ports.PromptOut{}, err
	}
	if err := o.d.Images.Begin(ctx, bot, ports.TurnID(turnID), r.conv); err != nil {
		slog.Warn("agy images: turn snapshot not taken", "turn", turnID, "error", err)
	}
	if err := o.d.Attach.Bind(ctx, msgID, r.files); err != nil {
		if req.Replaces != "" {
			slog.Warn("a queued message could not be sent now: its attachments did not bind", "turn", req.Replaces, "error", err)
			return o.withdraw(ctx, req, r.run.ID, turnID, msgID, delivery.NothingTyped, func() error {
				return NotAttemptedError(r.run.ID, "attachment_binding_failed", true)
			}, "attachments could not be bound and the turn could not be withdrawn")
		}
		o.d.Prompts.PublishPromptMessage(ctx, req.BotID, msgID)
		o.d.Ledger.IngestUserPrompt(ctx, req.Relay, bot, msgID, turnID, req.Text)
		closed, cerr := o.d.Owed.Closed(ctx, bot, ports.TurnID(turnID), "failed", "delivery failed: attachment binding failed: "+err.Error())
		switch {
		case cerr != nil:
			return ports.PromptOut{}, o.uncommitted(r.run.ID, turnID, msgID, "failed", cerr)
		case closed:
			return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: "failed", SendNow: r.sendNow}, nil
		}
		return o.d.Prompts.AnswerForTurnID(ctx, turnID)
	}
	o.d.Prompts.PublishPromptMessage(ctx, req.BotID, msgID)
	if err := o.d.Prompts.d.Turns.TurnChanged(ctx, ports.TurnID(turnID)); err != nil {
		slog.Warn("turn_changed after admission failed", "turn", turnID, "error", err)
	}
	if refusal := MaintenanceRefusal(ctx, o.d.Maintenance, req.Admission); refusal != nil {
		return o.withdraw(ctx, req, r.run.ID, turnID, msgID, delivery.NothingTyped, func() error { return refusal }, "a maintenance window opened and the turn could not be withdrawn")
	}
	o.d.Ledger.IngestUserPrompt(ctx, req.Relay, bot, msgID, turnID, req.Text)
	if o.beforeTyping != nil {
		o.beforeTyping(req.BotID)
	}
	var res delivery.Delivered
	var resErr error
	if r.interrupted == nil {
		res, resErr = o.d.Delivery.ExecuteDelivery(ctx, r.client, r.run, r.bot, r.deliver, r.plan)
	} else {
		out, err := o.d.SendNow.Deliver(ctx, guard, r.client, r.run, r.bot, r.deliver, r.plan, *r.interrupted, ports.TurnID(turnID))
		if err != nil {
			return ports.PromptOut{}, lcUp(err)
		}
		switch out.Kind {
		case queue.SendNowInterrupted:
			res, resErr = out.Delivered, out.DeliveryErr
		case queue.SendNowNotAttempted:
			res = out.Delivered
		case queue.SendNowNotSent:
			if req.Replaces != "" {
				res = delivery.Delivered{Kind: delivery.NotAttempted, Reason: out.Reason, Retry: true, InBox: true}
				break
			}
			return o.sendNowFellThrough(ctx, req.BotID, r.run.ID, turnID, msgID, out.Reason, false)
		case queue.SendNowUnknown:
			return o.sendNowFellThrough(ctx, req.BotID, r.run.ID, turnID, msgID, out.Reason, true)
		case queue.SendNowUncommitted:
			return ports.PromptOut{}, &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{
				"error": "send_now_state_uncommitted", "run_id": r.run.ID, "turn_id": turnID, "interrupted_turn_id": r.interrupted.ID,
				"sent": true, "retryable": true, "detail": fmt.Sprint(out.CommitFailed), "message": sendNowCommitMsg,
			}}
		}
	}
	rec := stop.DeliveryRecord{Stored: "unknown", AutoResend: true}
	outcome := "unknown"
	effect := delivery.EffectOf(res, resErr)
	switch {
	case resErr != nil && req.Replaces != "" && effect != delivery.MaybeSent:
		return o.withdraw(ctx, req, r.run.ID, turnID, msgID, effect, func() error {
			reason := "pane_send_refused"
			var he *herdr.HerdrError
			if errors.As(resErr, &he) && he.Code == "agent_blocked" {
				reason = he.Code
			}
			return NotAttemptedError(r.run.ID, reason, true)
		}, "prompt was refused and its turn could not be withdrawn")
	case resErr != nil:
		var he *herdr.HerdrError
		if errors.As(resErr, &he) && he.Code == "agent_blocked" {
			if _, err := o.d.Owed.Closed(ctx, bot, ports.TurnID(turnID), "failed", "delivery failed: "+resErr.Error()); err != nil {
				return ports.PromptOut{}, o.uncommitted(r.run.ID, turnID, msgID, "failed", err)
			}
			return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: "failed", SendNow: r.sendNow}, nil
		}
		if cmd, ok := localslash.Claude(r.bot.Kind, r.deliver); ok && r.interrupted == nil {
			return o.settleLocalSlash(ctx, req, r, turnID, msgID, cmd, res, resErr)
		}
		slog.Warn("agent.prompt delivery unknown", "error", resErr)
	case res.Kind == delivery.Submitted || res.Kind == delivery.Handed:
		rec, _ = res.Record()
		outcome = "unverified"
		if res.Kind == delivery.Submitted {
			outcome = "ok"
		}
	case res.Kind == delivery.Unverified:
		rec, _ = res.Record()
		outcome = "unverified"
	case res.Kind == delivery.NotAttempted:
		return o.withdraw(ctx, req, r.run.ID, turnID, msgID, effect, func() error {
			return o.d.Draft.WithDraft(ctx, r.client, r.run, r.bot, NotAttemptedError(r.run.ID, res.Reason, res.Retry))
		}, "prompt was not sent and its turn could not be withdrawn")
	default:
		slog.Warn("prompt delivery could not be proven", "bot", req.BotID, "reason", res.Reason)
	}
	if cmd, ok := localslash.Claude(r.bot.Kind, r.deliver); ok && r.interrupted == nil {
		return o.settleLocalSlash(ctx, req, r, turnID, msgID, cmd, res, resErr)
	}
	written := o.d.Owed.Delivered(ctx, bot, ports.TurnID(turnID), rec)
	if outcome == "ok" || outcome == "unverified" {
		o.d.Watch.ArmStall(ctx, ports.RunID(r.run.ID), bot, ports.TurnID(turnID))
		o.d.Watch.ArmProgress(ctx, ports.RunID(r.run.ID), bot, ports.TurnID(turnID))
	}
	if written != nil {
		return ports.PromptOut{}, o.uncommitted(r.run.ID, turnID, msgID, outcome, written)
	}
	if outcome == "unknown" {
		o.d.Watch.ArmLateProof(ctx, ports.RunID(r.run.ID), bot, ports.TurnID(turnID))
	}
	return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: outcome, SendNow: r.sendNow}, nil
}

func (o *Orchestrator) withdraw(ctx context.Context, req PromptRequest, runID, turnID, msgID string, effect delivery.Effect, refusal func() error, what string) (ports.PromptOut, error) {
	out, un := o.d.Prompts.retractUnsent(ctx, req.BotID, turnID, msgID, o.d.Prompts.replacing(ctx, req.BotID, req.Replaces, runID, effect))
	switch {
	case un != nil:
		return ports.PromptOut{}, o.d.Prompts.Answer(un, runID, turnID, msgID, what)
	case out == AlreadySettled:
		return o.d.Prompts.AnswerForTurnID(ctx, turnID)
	case req.Replaces != "" && effect != delivery.NothingTyped:
		return o.d.Prompts.AnswerForTurnID(ctx, req.Replaces)
	}
	return ports.PromptOut{}, refusal()
}

func (o *Orchestrator) sendNowFellThrough(ctx context.Context, botID, runID, turnID, msgID, why string, unknown bool) (ports.PromptOut, error) {
	note := fmt.Sprintf("插隊送出沒有送出（%s）：送出鍵沒有生效，正在跑的那一回合照常進行。這一句可能還留在終端的輸入框裡。", why)
	outcome, label := "failed", "not_sent"
	if unknown {
		note = fmt.Sprintf("插隊送出的結果不明（%s）：送出鍵送出去了但 herdr 沒有回，不知道有沒有生效。正在跑的那一回合先不收；若這一句其實送出去了，它的回覆會以外部回合出現。這一句也可能還留在終端的輸入框裡。", why)
		outcome, label = "unknown", "unknown"
	}
	closed, err := o.d.Owed.Closed(ctx, ports.BotID(botID), ports.TurnID(turnID), outcome, note)
	switch {
	case err != nil:
		return ports.PromptOut{}, o.uncommitted(runID, turnID, msgID, outcome, err)
	case closed:
		return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: outcome, SendNow: &label}, nil
	}
	return o.d.Prompts.AnswerForTurnID(ctx, turnID)
}
