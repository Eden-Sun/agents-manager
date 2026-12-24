package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core/pricing"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type AdapterIdentity = core.AdapterIdentity

type Limits struct {
	MaxCheckpointBytes              int
	MaxTurnMicrousd                 int64
	MaxRequestsPerHour              int64
	TotalCapUSD                     *float64
	TotalCapSince                   *string
	AutoLowerEffortTurnCostMicrousd *int64
}

func (l Limits) Validate() error {
	if l.MaxCheckpointBytes <= 0 || l.MaxCheckpointBytes > 8*1024*1024 {
		return invalidRequest()
	}
	if l.MaxTurnMicrousd <= 0 || l.MaxRequestsPerHour < 0 {
		return invalidRequest()
	}
	if l.AutoLowerEffortTurnCostMicrousd != nil && *l.AutoLowerEffortTurnCostMicrousd < 0 {
		return invalidRequest()
	}
	return nil
}

func (l Limits) String() string {
	return fmt.Sprintf("Limits { max_checkpoint_bytes: %d, max_turn_microusd: %d, max_requests_per_hour: %d }", l.MaxCheckpointBytes, l.MaxTurnMicrousd, l.MaxRequestsPerHour)
}

func (l Limits) GoString() string { return "runner." + l.String() }

func (l Limits) LogValue() slog.Value { return slog.StringValue(l.String()) }

func invalidRequest() *core.APIError { return &core.APIError{Code: core.CodeInvalidRequest} }

func invalidDetail(reason string) *core.APIError {
	return &core.APIError{Code: core.CodeInvalidResponseDetail, Detail: reason}
}

type Secret struct{ b []byte }

func NewSecret(value string) *Secret { return &Secret{b: []byte(value)} }

func (s *Secret) IsEmpty() bool {
	if s == nil {
		return true
	}
	for _, c := range s.b {
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '\v' && c != '\f' {
			return false
		}
	}
	return true
}

func (s *Secret) text() string { return string(s.b) }

func (s *Secret) Zero() {
	if s == nil {
		return
	}
	for i := range s.b {
		s.b[i] = 0
	}
	s.b = nil
}

func (s Secret) String() string { return "Secret(<redacted>)" }

func (s Secret) GoString() string { return "runner.Secret(<redacted>)" }

func (s Secret) LogValue() slog.Value { return slog.StringValue("Secret(<redacted>)") }

type KeySource interface {
	Snapshot(ctx context.Context) (*Secret, error)
}

type FixedKey string

func (k FixedKey) Snapshot(context.Context) (*Secret, error) { return NewSecret(string(k)), nil }

func (k FixedKey) String() string { return "FixedKey(<redacted>)" }

func (k FixedKey) GoString() string { return "runner.FixedKey(<redacted>)" }

func (k FixedKey) LogValue() slog.Value { return slog.StringValue("FixedKey(<redacted>)") }

type HTTPConfig struct {
	Endpoint         string
	Key              KeySource
	Timeout          time.Duration
	MaxResponseBytes int
}

func (h HTTPConfig) String() string {
	return fmt.Sprintf("HTTPConfig { endpoint: %s, key: <redacted>, timeout: %s, max_response_bytes: %d }", core.RustStrDebug(core.EndpointOrigin(h.Endpoint)), h.Timeout, h.MaxResponseBytes)
}

func (h HTTPConfig) GoString() string { return "runner." + h.String() }

func (h HTTPConfig) LogValue() slog.Value { return slog.StringValue(h.String()) }

type ProgressSink func(frame map[string]any)

type cursorState struct {
	revision          int64
	lastAPIPending    bool
	lastDurableState  core.State
	active            *activeAttempt
	settled           *settledResponse
	effectiveEffort   string
	effortAutoLowered bool
}

type settledResponse struct {
	response          core.Response
	estimatedMicrousd int64
	actualSpeed       *string
	durationMS        uint64
}

type activeAttempt struct {
	id              string
	envelope        core.QuotedRequest
	permitAvailable bool
	key             *Secret
}

type Adapter struct {
	store        *db.CoreStore
	clock        ports.Clock
	identity     AdapterIdentity
	system       any
	limits       Limits
	provider     core.Provider
	quote        core.QuoteProvider
	sessionTag   *string
	http         HTTPConfig
	tools        Tools
	mu           sync.Mutex
	cursor       cursorState
	refusalMu    sync.Mutex
	refusal      *string
	progressSink ProgressSink
	progressSeq  atomic.Uint64
}

func (a *Adapter) String() string {
	return "Adapter { identity: <ids>, provider: " + core.SafeLabel(a.provider.ID()) + " }"
}

func (a *Adapter) GoString() string { return "runner." + a.String() }

func (a *Adapter) LogValue() slog.Value { return slog.StringValue(a.String()) }

func (a *Adapter) WithProgressSink(sink ProgressSink) *Adapter {
	a.progressSink = sink
	return a
}

func (a *Adapter) Codec() core.Codec { return a.provider.Codec() }

func (a *Adapter) TakeRefusal() (string, bool) {
	a.refusalMu.Lock()
	defer a.refusalMu.Unlock()
	if a.refusal == nil {
		return "", false
	}
	r := *a.refusal
	a.refusal = nil
	return r, true
}

func (a *Adapter) refuse(reason string) {
	a.refusalMu.Lock()
	a.refusal = &reason
	a.refusalMu.Unlock()
}

func (a *Adapter) progressFrame(p core.StreamProgress) map[string]any {
	est := a.provider.RunningCostMicrousd(p)
	var estValue any
	if est != nil {
		estValue = *est
	}
	return map[string]any{
		"bot_id":            a.identity.BotID,
		"run_id":            a.identity.RunID,
		"turn_id":           a.identity.TurnID,
		"text":              p.TextTail,
		"activity":          "",
		"alert":             "",
		"revision":          a.progressSeq.Add(1),
		"est_cost_microusd": estValue,
	}
}

func (a *Adapter) checkpointValue(state *core.State) (map[string]any, error) {
	if state.Provider != nil && (a.sessionTag == nil || *state.Provider != *a.sessionTag) {
		return nil, errors.New("provider tag mismatch")
	}
	val, err := EncodeState(state)
	if err != nil {
		return nil, err
	}
	if a.sessionTag != nil {
		val["v"] = json.Number(strconv.Itoa(db.CheckpointVersion))
		val["provider"] = *a.sessionTag
	} else {
		delete(val, "v")
		delete(val, "provider")
	}
	return val, nil
}

func systemString(system any) string {
	if s, ok := system.(string); ok {
		return s
	}
	out, err := serdejson.MarshalString(system)
	if err != nil {
		return ""
	}
	return out
}

func fenceOf(id AdapterIdentity, revision int64) db.Fence {
	return db.Fence{Session: id.SessionID, Bot: id.BotID, Run: id.RunID, Turn: id.TurnID, Generation: id.Generation, Revision: revision}
}

func New(ctx context.Context, store *db.CoreStore, clock ports.Clock, identity AdapterIdentity, provider core.Provider, system any, limits Limits, httpCfg HTTPConfig, tools Tools) (*Adapter, error) {
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	if httpCfg.Key == nil {
		return nil, invalidRequest()
	}
	if identity.Generation != 1 || identity.SessionID == "" || identity.BotID == "" || identity.RunID == "" || identity.TurnID == "" {
		return nil, invalidRequest()
	}
	if store == nil || clock == nil || provider == nil {
		return nil, invalidRequest()
	}
	sys := systemString(system)
	version := uint64(db.CheckpointVersion)
	id := provider.ID()
	initial := core.State{System: &sys, V: &version, Provider: &id, CompletedToolIDs: map[string]struct{}{}}
	val, err := EncodeState(&initial)
	if err != nil {
		return nil, invalidRequest()
	}
	cp, err := db.NewCheckpoint(val)
	if err != nil {
		return nil, invalidRequest()
	}
	if err := db.APIBotCreate(ctx, store, fenceOf(identity, 0), cp); err != nil {
		return nil, invalidRequest()
	}
	return &Adapter{
		store: store, clock: clock, identity: identity, system: system, limits: limits,
		provider: provider, quote: provider.QuoteProvider(), sessionTag: &id, http: httpCfg, tools: tools,
		cursor: cursorState{lastDurableState: initial, effectiveEffort: provider.Effort()},
	}, nil
}

const previousCheckpointSQL = "SELECT checkpoint_json FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND revision=? AND retired_at IS NULL AND COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', expires_at), expires_at)>? AND length(CAST(checkpoint_json AS BLOB))<=?"

func Rebind(ctx context.Context, store *db.CoreStore, clock ports.Clock, old AdapterIdentity, oldRevision int64, next AdapterIdentity, provider core.Provider, system any, limits Limits, httpCfg HTTPConfig, tools Tools) (*Adapter, core.State, error) {
	if err := limits.Validate(); err != nil {
		return nil, core.State{}, err
	}
	if httpCfg.Key == nil {
		return nil, core.State{}, invalidRequest()
	}
	if store == nil || clock == nil || provider == nil {
		return nil, core.State{}, invalidRequest()
	}
	if next.SessionID != old.SessionID || next.BotID != old.BotID || next.Generation < old.Generation ||
		(next.RunID != old.RunID && next.Generation <= old.Generation) || oldRevision < 0 ||
		next.RunID == "" || next.TurnID == "" {
		return nil, core.State{}, invalidRequest()
	}
	var previousRaw string
	var found bool
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, previousCheckpointSQL, old.SessionID, old.BotID, old.RunID, old.TurnID, old.Generation, oldRevision, db.Now(), db.MaxCheckpointBytes)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(db.StrictDests(&previousRaw)...)
		}
		return rows.Err()
	})
	if err != nil || !found {
		return nil, core.State{}, invalidRequest()
	}
	value, err := serdejson.DecodeAny(previousRaw)
	obj, isObj := value.(map[string]any)
	if err != nil || !isObj {
		return nil, core.State{}, invalidRequest()
	}
	previous, err := DecodeState(obj)
	if err != nil {
		return nil, core.State{}, invalidRequest()
	}
	if previous.ProviderID() != provider.ID() {
		return nil, core.State{}, invalidRequest()
	}
	sessionTag := clonePtr(previous.Provider)
	if !provider.CheckpointMatchesModel(&previous) {
		return nil, core.State{}, invalidRequest()
	}
	newRev, err := db.APIBotRebind(ctx, store, fenceOf(old, oldRevision), next.RunID, next.TurnID, next.Generation)
	if err != nil {
		return nil, core.State{}, invalidRequest()
	}
	loaded, err := db.APIBotLoad(ctx, store, fenceOf(next, newRev))
	if err != nil {
		return nil, core.State{}, invalidRequest()
	}
	state, err := DecodeState(loaded.Value())
	if err != nil {
		return nil, core.State{}, invalidRequest()
	}
	if !ptrEqual(state.Provider, sessionTag) {
		return nil, core.State{}, invalidRequest()
	}
	provider.Codec().PruneAfterCompaction(&state)
	effectiveSystem := system
	if state.System != nil {
		effectiveSystem = *state.System
	} else {
		s := systemString(system)
		state.System = &s
	}
	adapter := &Adapter{
		store: store, clock: clock, identity: next, system: effectiveSystem, limits: limits,
		provider: provider, quote: provider.QuoteProvider(), sessionTag: sessionTag, http: httpCfg, tools: tools,
		cursor: cursorState{revision: newRev, lastDurableState: CloneState(&state), effectiveEffort: provider.Effort()},
	}
	return adapter, state, nil
}

func ptrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (a *Adapter) currentRevision() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cursor.revision
}

func asAPIError(err error) *core.APIError {
	var ae *core.APIError
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}

func (a *Adapter) Complete(ctx context.Context, messages []core.Message) (core.Response, error) {
	a.mu.Lock()
	effort := a.cursor.effectiveEffort
	autoLowered := a.cursor.effortAutoLowered
	active := a.cursor.active
	if active == nil || !active.permitAvailable {
		a.mu.Unlock()
		return core.Response{}, invalidRequest()
	}
	reconstructed, err := a.provider.Encode(effort, a.system, messages, nil)
	if err != nil || reconstructed.Hash() != active.envelope.Hash() || active.key == nil {
		a.mu.Unlock()
		return core.Response{}, invalidRequest()
	}
	key := active.key
	active.key = nil
	active.permitAvailable = false
	envelope, attemptID := active.envelope, active.id
	a.mu.Unlock()

	transport := core.Transport{Endpoint: a.http.Endpoint, Key: key.text(), Timeout: a.http.Timeout, MaxResponseBytes: a.http.MaxResponseBytes}
	var progress func(core.StreamProgress)
	if a.progressSink != nil {
		sink := a.progressSink
		progress = func(p core.StreamProgress) { sink(a.progressFrame(p)) }
	}
	start := time.Now()
	resp, sendErr := a.provider.Send(ctx, transport, envelope, progress)
	durationMS := uint64(time.Since(start).Milliseconds())
	key.Zero()

	persist, stop := persistContext(ctx)
	defer stop()
	a.mu.Lock()
	defer a.mu.Unlock()
	if sendErr == nil {
		return a.settleSuccess(persist, resp, envelope, attemptID, effort, autoLowered, durationMS)
	}
	rejected := a.provider.DefinitiveRejection(sendErr)
	next := CloneState(&a.cursor.lastDurableState)
	next.APIPending = !rejected
	if val, err := a.checkpointValue(&next); err == nil {
		if cp, err := db.NewCheckpoint(val); err == nil {
			receipt := db.Receipt{State: "unknown"}
			if rejected {
				zero := int64(0)
				receipt = db.Receipt{State: "failed", EstimatedMicrousd: &zero}
			}
			if rev, err := db.APIBotRecord(persist, a.store, fenceOf(a.identity, a.cursor.revision), attemptID, receipt, cp); err == nil {
				a.cursor.revision = rev
				a.cursor.lastAPIPending = !rejected
				a.cursor.lastDurableState = next
			}
		}
	}
	return core.Response{}, sendErr
}

func validSpeed(s *string) bool {
	return s == nil || *s == "fast" || *s == "standard"
}

func (a *Adapter) settleSuccess(ctx context.Context, resp core.Response, envelope core.QuotedRequest, attemptID, effort string, autoLowered bool, durationMS uint64) (core.Response, error) {
	contentProblem := a.provider.InvalidContentReason(resp, &a.cursor.lastDurableState)
	uq, quoteErr := a.quote.Settle(envelope, resp)
	validQuote := quoteErr == nil && uq.EstimatedMicrousd >= 0 && validSpeed(uq.ActualSpeed)
	if validQuote && contentProblem == nil {
		if usage, ok := resp.Usage.(map[string]any); ok {
			copied := make(map[string]any, len(usage)+3)
			for k, v := range usage {
				copied[k] = v
			}
			copied["effort"] = effort
			copied[pricing.CompletedAtKey] = json.Number(strconv.FormatInt(a.clock.NowUnixMS(), 10))
			if autoLowered {
				copied["auto_lowered_effort"] = true
			}
			resp.Usage = copied
		}
		a.cursor.settled = &settledResponse{response: CloneResponse(resp), estimatedMicrousd: uq.EstimatedMicrousd, actualSpeed: clonePtr(uq.ActualSpeed), durationMS: durationMS}
		return resp, nil
	}
	var reason string
	switch {
	case contentProblem != nil:
		reason = "content: " + *contentProblem
	default:
		if problem := a.provider.UsageProblem(envelope, resp); problem != nil {
			reason = "untrusted_usage: " + *problem
		} else {
			reason = "untrusted_usage: " + quoteFailureLabel(quoteErr)
		}
	}
	record := db.RejectedResponseRecord{
		BotID: a.identity.BotID, TurnID: a.identity.TurnID, AttemptID: attemptID, CreatedAt: db.Now(),
		Reason: reason, ResponseModel: resp.Model, StopReason: resp.StopReason, Usage: resp.Usage, ContentBlocks: resp.Content,
	}
	_, _ = db.APIBotRecordRejectedResponse(ctx, a.store, record)
	var receiptSpeed *string
	var receiptUsage any
	var estimated int64
	if validQuote {
		receiptSpeed, receiptUsage, estimated = uq.ActualSpeed, resp.Usage, uq.EstimatedMicrousd
	} else if q, err := a.quote.Reserve(envelope); err == nil && q.ReservedMicrousd > 0 {
		estimated = q.ReservedMicrousd
	}
	slog.Warn("api bot response rejected after HTTP success; attempt recorded",
		"reason", reason, "stop_reason", core.SafeLabel(resp.StopReason), "response_model", core.SafeLabel(resp.Model), "estimated_microusd", estimated)
	next := CloneState(&a.cursor.lastDurableState)
	next.APIPending = false
	val, err := a.checkpointValue(&next)
	if err != nil {
		return core.Response{}, invalidDetail(reason)
	}
	cp, err := db.NewCheckpoint(val)
	if err != nil {
		return core.Response{}, invalidDetail(reason)
	}
	receipt := db.Receipt{State: "recorded", ActualSpeed: receiptSpeed, Usage: receiptUsage, EstimatedMicrousd: &estimated}
	rev, err := db.APIBotRecord(ctx, a.store, fenceOf(a.identity, a.cursor.revision), attemptID, receipt, cp)
	if err != nil {
		return core.Response{}, invalidDetail(reason)
	}
	a.cursor.revision = rev
	a.cursor.lastAPIPending = false
	a.cursor.lastDurableState = next
	a.cursor.active = nil
	return core.Response{}, invalidDetail(reason)
}

func quoteFailureLabel(err error) string {
	var qe *core.QuoteError
	if errors.As(err, &qe) {
		switch qe.Kind {
		case core.QuoteUnapproved:
			return "Some(Unapproved)"
		case core.QuoteInvalidRequest:
			return "Some(InvalidRequest)"
		case core.QuoteUntrustedUsage:
			return "Some(UntrustedUsage)"
		}
	}
	if err == nil {
		return "None"
	}
	return "Some(Other)"
}

func (a *Adapter) Execute(ctx context.Context, call core.ToolCall) (string, bool) {
	if ctx.Err() != nil {
		return "cancelled", false
	}
	if a.tools == nil {
		return "tools unsupported in C1 inert adapter", false
	}
	return a.tools.Execute(ctx, call)
}

func MicroUSD(usd float64) int64 {
	m := math.Round(usd * 1_000_000)
	if math.IsNaN(m) || m >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(m)
}

func FormatUSDPretty(v float64) string {
	s := strconv.FormatFloat(v, 'f', 4, 64)
	for len(s) > 0 && s[len(s)-1] == '0' {
		s = s[:len(s)-1]
	}
	for len(s) > 0 && s[len(s)-1] == '.' {
		s = s[:len(s)-1]
	}
	if s == "" {
		return "0"
	}
	return s
}

func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
