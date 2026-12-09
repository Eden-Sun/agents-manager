package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type SaveDiag struct {
	BotID         string
	TurnID        string
	Generation    int64
	Revision      *int64
	PendingBefore *bool
	PendingAfter  *bool
	Bytes         *uint64
	Limit         *uint64
}

func (d SaveDiag) LogLine(f JournalFailure) string {
	return fmt.Sprintf("reason=%s bot_id=%s turn_id=%s generation=%d revision=%s pending_before=%s pending_after=%s bytes=%s limit=%s",
		f.Code(), d.BotID, d.TurnID, d.Generation, optNum(d.Revision), optBool(d.PendingBefore), optBool(d.PendingAfter), optNum(d.Bytes), optNum(d.Limit))
}

func optNum[T int64 | uint64](p *T) string {
	if p == nil {
		return "None"
	}
	return "Some(" + strconv.FormatInt(int64(*p), 10) + ")"
}

func optBool(p *bool) string {
	if p == nil {
		return "None"
	}
	return "Some(" + strconv.FormatBool(*p) + ")"
}

func (d SaveDiag) String() string { return "SaveDiag(" + d.BotID + ")" }

func (d SaveDiag) GoString() string { return "runner." + d.String() }

func (d SaveDiag) LogValue() slog.Value { return slog.StringValue(d.String()) }

func dbFailure(err error) JournalFailure {
	var fence *db.StaleFence
	switch {
	case errors.As(err, &fence):
		return FailFenceMismatch
	case errors.Is(err, db.ErrStaleRevision):
		return FailStaleRevision
	default:
		return FailDBWriteFailed
	}
}

func (a *Adapter) Save(ctx context.Context, state *core.State) error {
	failure, diag := a.SaveObserved(ctx, state)
	if failure == "" {
		return nil
	}
	slog.Warn("API bot checkpoint not saved", "log", diag.LogLine(failure))
	return failure
}

func (a *Adapter) SaveObserved(ctx context.Context, state *core.State) (JournalFailure, SaveDiag) {
	diag := SaveDiag{BotID: a.identity.BotID, TurnID: a.identity.TurnID, Generation: a.identity.Generation}
	return a.saveCheckpoint(ctx, state, &diag), diag
}

func (a *Adapter) scalar(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	err := a.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&n)
		}
		return rows.Err()
	})
	return n, err
}

func (a *Adapter) saveCheckpoint(ctx context.Context, state *core.State, diag *SaveDiag) JournalFailure {
	if state.Provider != nil && !ptrEqual(state.Provider, a.sessionTag) {
		return FailCheckpointProviderMismatch
	}
	val, err := a.checkpointValue(state)
	if err != nil {
		return FailCheckpointSerialize
	}
	cp, err := db.NewCheckpoint(val)
	if err != nil {
		return FailCheckpointSerialize
	}
	encoded, err := serdejson.MarshalSorted(val)
	if err != nil {
		return FailCheckpointSerialize
	}
	size, limit := uint64(len(encoded)), uint64(a.limits.MaxCheckpointBytes)
	diag.Bytes, diag.Limit = &size, &limit
	if len(encoded) > a.limits.MaxCheckpointBytes {
		return FailCheckpointTooLarge
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	fence := fenceOf(a.identity, a.cursor.revision)
	before, after := a.cursor.lastAPIPending, state.APIPending
	rev := a.cursor.revision
	diag.Revision, diag.PendingBefore, diag.PendingAfter = &rev, &before, &after

	switch {
	case before && after:
		durable, err := a.checkpointValue(&a.cursor.lastDurableState)
		if err != nil {
			return FailCheckpointSerialize
		}
		if !sameJSON(val, durable) {
			return FailPendingStateChanged
		}
		return ""
	case !before && after:
		return a.reserve(ctx, state, cp, fence)
	case before && !after:
		return a.settle(ctx, state, cp, fence)
	default:
		next, err := db.APIBotSave(ctx, a.store, fence, cp)
		if err != nil {
			return dbFailure(err)
		}
		a.cursor.revision = next
		a.cursor.lastAPIPending = after
		a.cursor.lastDurableState = CloneState(state)
		return ""
	}
}

func (a *Adapter) lowerEffortIfOverThreshold(ctx context.Context) {
	threshold := a.limits.AutoLowerEffortTurnCostMicrousd
	if threshold == nil || *threshold <= 0 {
		return
	}
	spent, err := a.scalar(ctx,
		"SELECT COALESCE(SUM(COALESCE(estimated_microusd, reserved_microusd)), 0) FROM api_bot_attempts WHERE turn_id=? AND state IN ('recorded', 'reserved')",
		a.identity.TurnID)
	if err != nil {
		spent = 0
	}
	configured := a.provider.Effort()
	if spent >= *threshold {
		lowered := a.provider.LowerEffort(configured)
		if lowered != configured && a.cursor.effectiveEffort != lowered {
			slog.Info("auto lowered effort due to turn cost threshold", "bot_id", a.identity.BotID, "turn_id", a.identity.TurnID,
				"from", configured, "to", lowered, "spent_microusd", spent, "threshold_microusd", *threshold)
		}
		a.cursor.effortAutoLowered = lowered != configured
		a.cursor.effectiveEffort = lowered
		return
	}
	a.cursor.effectiveEffort = configured
	a.cursor.effortAutoLowered = false
}

func (a *Adapter) reserve(ctx context.Context, state *core.State, cp db.Checkpoint, fence db.Fence) JournalFailure {
	a.lowerEffortIfOverThreshold(ctx)
	var previous *core.Response
	if n := len(state.Responses); n > 0 {
		previous = &state.Responses[n-1]
	}
	envelope, err := a.provider.Encode(a.cursor.effectiveEffort, a.system, state.Messages, previous)
	if err != nil {
		return FailEncodeFailed
	}
	key, err := a.http.Key.Snapshot(ctx)
	if err != nil || key.IsEmpty() {
		slog.Info("API key snapshot unavailable", "reason", "api_key_unavailable")
		a.refuse("api_bot_key_unavailable")
		return FailRefused
	}
	quote, err := a.quote.Reserve(envelope)
	if err != nil {
		key.Zero()
		a.refuse("api_bot_quote_refused")
		return FailInvalidQuote
	}
	if quote.ReservedMicrousd <= 0 || quote.PricingVersion == "" {
		key.Zero()
		return FailInvalidQuote
	}
	providerID := a.provider.ID()
	claude := providerID == db.ProviderAnthropic
	var cap *db.TotalCap
	if a.limits.TotalCapUSD != nil && a.limits.TotalCapSince != nil && *a.limits.TotalCapUSD >= 0 && *a.limits.TotalCapSince != "" {
		cap = &db.TotalCap{Since: *a.limits.TotalCapSince, CapMicrousd: int64(math.Round(*a.limits.TotalCapUSD * 1_000_000))}
	}
	if claude && cap != nil {
		spent, err := a.scalar(ctx,
			`SELECT COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(estimated_microusd, 0)
	                                  WHEN state='reserved' THEN reserved_microusd
	                                  WHEN state='unknown' THEN COALESCE(estimated_microusd, reserved_microusd)
	                                  ELSE 0 END), 0)
	           FROM api_bot_attempts WHERE provider = ? AND created_at >= ? AND state IN ('recorded', 'reserved', 'unknown')`,
			providerID, cap.Since)
		if err != nil {
			spent = math.MaxInt64
		}
		if saturatingAdd(spent, max(quote.ReservedMicrousd, 0)) > cap.CapMicrousd {
			key.Zero()
			a.refuse("api_total_cap_reached:cap=" + FormatUSDPretty(*a.limits.TotalCapUSD) + ":spent=" + FormatUSDPretty(float64(spent)/1_000_000))
			return FailRefused
		}
	}
	attemptID := db.NewULID()
	attempt := db.Attempt{ID: attemptID, Ordinal: int64(len(state.Responses)), RequestHash: envelope.Hash(), Speed: envelope.Speed(),
		ReservedMicrousd: quote.ReservedMicrousd, PricingVersion: quote.PricingVersion}
	scope := db.AnthropicScope
	if !claude {
		tier := envelope.Speed()
		scope = db.ProviderScope{Provider: providerID, ServiceTier: &tier, TotalCap: cap}
	}
	res, err := db.APIBotReserveScoped(ctx, a.store, fence, attempt, cp, a.limits.MaxTurnMicrousd, a.limits.MaxRequestsPerHour, scope)
	if err != nil {
		key.Zero()
		var capRefused *db.TotalCapRefused
		var refused db.ReserveRefused
		switch {
		case errors.As(err, &capRefused):
			a.refuse("api_total_cap_reached:cap=" + FormatUSDPretty(float64(capRefused.CapMicrousd)/1_000_000) + ":spent=" + FormatUSDPretty(float64(capRefused.SpentMicrousd)/1_000_000))
			return FailRefused
		case errors.As(err, &refused):
			if refused == db.ReserveRefusedTurnBudget {
				a.refuse("api_bot_turn_cost_cap_exceeded")
			} else {
				a.refuse("api_bot_hourly_limit_reached")
			}
			return FailRefused
		}
		return dbFailure(err)
	}
	if !res.Fresh {
		key.Zero()
		return FailAttemptExists
	}
	a.cursor.revision = res.Revision
	a.cursor.lastAPIPending = true
	a.cursor.lastDurableState = CloneState(state)
	a.cursor.active = &activeAttempt{id: attemptID, envelope: envelope, permitAvailable: true, key: key}
	return ""
}

func (a *Adapter) settle(ctx context.Context, state *core.State, cp db.Checkpoint, fence db.Fence) JournalFailure {
	active, settled := a.cursor.active, a.cursor.settled
	if active == nil || settled == nil {
		return FailResponseTransitionMismatch
	}
	durable := &a.cursor.lastDurableState
	n := len(durable.Responses)
	if len(state.Responses) != n+1 {
		return FailResponseTransitionMismatch
	}
	if !sameJSON(durable.Responses, state.Responses[:n]) {
		return FailResponseTransitionMismatch
	}
	if !sameJSON(state.Responses[n], settled.response) {
		return FailResponseTransitionMismatch
	}
	expected := CloneState(durable)
	accepted, err := a.provider.Codec().Accept(&expected, CloneResponse(settled.response))
	if err != nil {
		return FailResponseTransitionMismatch
	}
	if !sameJSON(state.Messages, expected.Messages) {
		return FailResponseTransitionMismatch
	}
	var expectedPending *string
	if len(accepted.Calls) > 0 {
		id := accepted.Calls[0].ID
		expectedPending = &id
	}
	if !ptrEqual(state.ToolPending, expectedPending) {
		return FailResponseTransitionMismatch
	}
	if !sameIDSet(state.CompletedToolIDs, durable.CompletedToolIDs) {
		return FailResponseTransitionMismatch
	}
	usage := map[string]any{}
	if m, ok := settled.response.Usage.(map[string]any); ok {
		for k, v := range m {
			usage[k] = v
		}
	}
	usage["duration_ms"] = settled.durationMS
	usage["stop_reason"] = settled.response.StopReason
	receipt := db.Receipt{State: "recorded", ActualSpeed: settled.actualSpeed, Usage: usage, EstimatedMicrousd: &settled.estimatedMicrousd}
	next, err := db.APIBotRecord(ctx, a.store, fence, active.id, receipt, cp)
	if err != nil {
		return dbFailure(err)
	}
	a.cursor.active = nil
	a.cursor.settled = nil
	a.cursor.revision = next
	a.cursor.lastAPIPending = false
	a.cursor.lastDurableState = CloneState(state)
	return ""
}

func sameIDSet(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if _, ok := b[id]; !ok {
			return false
		}
	}
	return true
}
