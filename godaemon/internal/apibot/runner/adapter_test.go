package runner

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func userState(text string, pending bool) core.State {
	sys := "sys"
	return core.State{System: &sys, Messages: []core.Message{{Role: "user", Content: text}}, APIPending: pending}
}

func ptr[T any](v T) *T { return &v }

func (f *adapterFixture) storedCheckpoint() (int64, string, map[string]any) {
	f.t.Helper()
	rows := f.query("SELECT revision, owner_turn_id, checkpoint_json FROM api_bot_sessions WHERE id='s'")
	if len(rows) != 1 {
		f.t.Fatalf("session rows %d", len(rows))
	}
	v, err := serdejson.DecodeAny(rows[0]["checkpoint_json"].(string))
	if err != nil {
		f.t.Fatal(err)
	}
	return rows[0]["revision"].(int64), rows[0]["owner_turn_id"].(string), v.(map[string]any)
}

func (f *adapterFixture) attemptRow() (state string, est any, reserved int64) {
	f.t.Helper()
	rows := f.query("SELECT state, estimated_microusd, reserved_microusd FROM api_bot_attempts WHERE turn_id='t'")
	if len(rows) != 1 {
		f.t.Fatalf("attempt rows %d", len(rows))
	}
	return rows[0]["state"].(string), rows[0]["estimated_microusd"], rows[0]["reserved_microusd"].(int64)
}

func (f *adapterFixture) handOver(next string) AdapterIdentity {
	f.t.Helper()
	f.exec("UPDATE turns SET status='completed' WHERE id='t'")
	f.exec("UPDATE turns SET status='in_flight' WHERE id=?", next)
	id := testIdentity()
	id.TurnID = next
	return id
}

func (f *adapterFixture) rebind(old AdapterIdentity, rev int64, next AdapterIdentity, prov *fakeProvider) (*Adapter, core.State, error) {
	return Rebind(context.Background(), f.store, newClock(), old, rev, next, prov, "sys", testLimits(), testHTTP(), nil)
}

func mustSave(t *testing.T, a *Adapter, s core.State) {
	t.Helper()
	if err := a.Save(context.Background(), &s); err != nil {
		t.Fatalf("save: %v", err)
	}
}

func TestSingleFreshReservationArmsOneShotPermit(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.prov.push(resp([]any{textBlock("ok")}, "end_turn"), nil)
	f.prov.push(resp([]any{textBlock("ok")}, "end_turn"), nil)
	s := userState("Permit message", true)
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err == nil {
		t.Fatal("complete without a reservation must fail")
	}
	if f.prov.sends.Load() != 0 {
		t.Fatal("no send before reservation")
	}
	mustSave(t, f.adapter, s)
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err != nil {
		t.Fatal(err)
	}
	if f.prov.sends.Load() != 1 {
		t.Fatal("one send expected")
	}
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err == nil {
		t.Fatal("permit is one-shot")
	}
	if f.prov.sends.Load() != 1 {
		t.Fatal("second send must not happen")
	}
	if f.prov.lastKey != "fixture-not-a-real-key" {
		t.Fatalf("key %q", f.prov.lastKey)
	}
}

func TestFullHashMismatchBlocksTheSend(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.prov.push(resp([]any{textBlock("Wire ok")}, "end_turn"), nil)
	s := userState("Wire content", true)
	mustSave(t, f.adapter, s)
	altered := []core.Message{{Role: "user", Content: "Altered content"}}
	if _, err := f.adapter.Complete(context.Background(), altered); err == nil {
		t.Fatal("altered transcript must be refused")
	}
	if f.prov.sends.Load() != 0 {
		t.Fatal("no send for altered transcript")
	}
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err != nil {
		t.Fatalf("exact transcript must still be sendable: %v", err)
	}
}

func TestFailClosedQuoteProviderProvesZeroSends(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.prov.quote.reserve = func(core.QuotedRequest) (core.ReservationQuote, error) {
		return core.ReservationQuote{}, &core.QuoteError{Kind: core.QuoteUnapproved}
	}
	s := userState("Hello", true)
	err := f.adapter.Save(context.Background(), &s)
	if err != FailInvalidQuote {
		t.Fatalf("got %v", err)
	}
	if r, _ := f.adapter.TakeRefusal(); r != "api_bot_quote_refused" {
		t.Fatalf("refusal %q", r)
	}
	if f.prov.sends.Load() != 0 {
		t.Fatal("zero sends")
	}
}

func TestDBFailureLeavesZeroSendsAndNoAttempt(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	s := userState("Hello DB fail", true)
	if err := f.adapter.Save(context.Background(), &s); err == nil {
		t.Fatal("save must fail")
	}
	if f.prov.sends.Load() != 0 || f.count("SELECT COUNT(*) FROM api_bot_attempts") != 0 {
		t.Fatal("no side effects")
	}
}

func TestUntrustedUsageRoutesThroughReservedCost(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.prov.quote.reserve = func(core.QuotedRequest) (core.ReservationQuote, error) {
		return core.ReservationQuote{ReservedMicrousd: 10_000, PricingVersion: "v1"}, nil
	}
	f.prov.quote.settle = func(core.QuotedRequest, core.Response) (core.UsageQuote, error) {
		return core.UsageQuote{}, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
	}
	f.prov.push(resp([]any{textBlock("Bad tokens")}, "end_turn"), nil)
	s := userState("Untrusted usage run", false)
	_, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 2)
	if err == nil {
		t.Fatal("expected failure")
	}
	state, est, reserved := f.attemptRow()
	if state != "recorded" || est != int64(10_000) || reserved != 10_000 {
		t.Fatalf("%s %v %d", state, est, reserved)
	}
}

func TestInvalidResponseContentAfterSuccessIsRecordedAndClearsPending(t *testing.T) {
	t.Parallel()
	cases := []struct {
		label   string
		content []any
		stop    string
	}{
		{"tool_use_without_tools", []any{textBlock("x")}, "tool_use"},
		{"unsupported_tool", []any{map[string]any{"type": "tool_use", "id": "t1", "name": "nope", "input": map[string]any{}}}, "tool_use"},
		{"duplicate_ids", []any{toolUse("t1"), toolUse("t1")}, "tool_use"},
		{"end_turn_with_tool", []any{toolUse("t1")}, "end_turn"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			f := newAdapterFixture(t)
			f.prov.push(resp(tc.content, tc.stop), nil)
			s := userState("go", false)
			_, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 3)
			var re *RunError
			if !asRunError(err, &re) || re.Kind != ErrModel {
				t.Fatalf("got %v", err)
			}
			if ae := asAPIError(re.Model); ae == nil || ae.Code != core.CodeInvalidResponseDetail {
				t.Fatalf("model error %v", re.Model)
			}
			if f.prov.sends.Load() != 1 {
				t.Fatal("one send")
			}
			rej := f.query("SELECT reason, stop_reason, content_blocks_json FROM api_bot_rejected_responses WHERE turn_id='t'")
			if len(rej) != 1 || !strings.HasPrefix(rej[0]["reason"].(string), "content: ") || rej[0]["stop_reason"] != tc.stop {
				t.Fatalf("rejected %v", rej)
			}
			if strings.Contains(rej[0]["content_blocks_json"].(string), "go") {
				t.Fatal("prompt text leaked into rejected content")
			}
			state, est, _ := f.attemptRow()
			if state != "recorded" || est != int64(500) {
				t.Fatalf("%s %v", state, est)
			}
			_, _, cp := f.storedCheckpoint()
			if cp["api_pending"] != false || len(cp["messages"].([]any)) != 1 || len(cp["responses"].([]any)) != 0 || cp["tool_pending"] != nil {
				t.Fatalf("checkpoint %v", cp)
			}
		})
	}
}

func asRunError(err error, target **RunError) bool {
	re, ok := err.(*RunError)
	if ok {
		*target = re
	}
	return ok
}

func TestUntrustedUsageResponseIsRecordedWithDetailedReason(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	detail := "cache_creation 細項總和 150 != 100"
	f.prov.usageBad = &detail
	f.prov.quote.settle = func(core.QuotedRequest, core.Response) (core.UsageQuote, error) {
		return core.UsageQuote{}, &core.QuoteError{Kind: core.QuoteUntrustedUsage}
	}
	r := resp([]any{textBlock("secret output text")}, "end_turn")
	r.Usage = map[string]any{"input_tokens": 10, "ephemeral_1h_input_tokens": 50}
	f.prov.push(r, nil)
	s := userState("secret input text", false)
	_, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 3)
	var re *RunError
	if !asRunError(err, &re) {
		t.Fatalf("got %v", err)
	}
	ae := asAPIError(re.Model)
	if ae == nil || !strings.Contains(ae.Detail, "cache_creation 細項總和") {
		t.Fatalf("detail %v", re.Model)
	}
	expl := core.FailureExplanation("api_invalid_response:" + ae.Detail)
	if !strings.Contains(expl, "API 回應的用量欄位無法驗證：cache_creation 細項總和") {
		t.Fatalf("explanation %q", expl)
	}
	rej := f.query("SELECT reason, stop_reason, usage_json, content_blocks_json FROM api_bot_rejected_responses WHERE turn_id='t'")
	if len(rej) != 1 || !strings.HasPrefix(rej[0]["reason"].(string), "untrusted_usage: cache_creation 細項總和") {
		t.Fatalf("rejected %v", rej)
	}
	if rej[0]["stop_reason"] != "end_turn" || !strings.Contains(rej[0]["usage_json"].(string), "ephemeral_1h_input_tokens") {
		t.Fatal("usage must be kept")
	}
	if rej[0]["content_blocks_json"] != `[{"type":"text"}]` || strings.Contains(rej[0]["content_blocks_json"].(string), "secret") {
		t.Fatalf("content blocks %v", rej[0]["content_blocks_json"])
	}
}

func TestDefinitiveRejectionSettlesPendingMarkerButServerErrorStaysUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  uint16
		state   string
		est     any
		pending bool
	}{{400, "failed", int64(0), false}, {500, "unknown", nil, true}} {
		f := newAdapterFixture(t)
		f.prov.push(core.Response{}, &core.APIError{Code: core.CodeHTTP, Status: tc.status})
		s := userState("rejected run", false)
		if _, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 2); err == nil {
			t.Fatalf("status %d", tc.status)
		}
		state, est, reserved := f.attemptRow()
		if state != tc.state || est != tc.est || reserved != 1000 {
			t.Fatalf("status %d: %s %v %d", tc.status, state, est, reserved)
		}
		if _, _, cp := f.storedCheckpoint(); cp["api_pending"] != tc.pending {
			t.Fatalf("status %d pending %v", tc.status, cp["api_pending"])
		}
	}
}

func TestMidStreamErrorEventLeavesTheAttemptUnknownAndPending(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"overloaded_error", "rate_limit_error", "invalid_request_error"} {
		f := newAdapterFixture(t)
		k := kind
		f.prov.push(core.Response{}, &core.APIError{Code: core.CodeStreamAborted, Kind: &k})
		s := userState("stream then abort", false)
		_, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 2)
		var re *RunError
		if !asRunError(err, &re) || asAPIError(re.Model).Code != core.CodeStreamAborted {
			t.Fatalf("%s: %v", kind, err)
		}
		state, est, _ := f.attemptRow()
		if state != "unknown" || est != nil {
			t.Fatalf("%s: %s %v", kind, state, est)
		}
		if _, _, cp := f.storedCheckpoint(); cp["api_pending"] != true {
			t.Fatalf("%s: pending", kind)
		}
	}
}

func TestDefinitiveRejectionCovers4xx429529ButNotTimeoutsOr5xx(t *testing.T) {
	t.Parallel()
	p := newFakeProvider()
	http := func(status uint16) error { return &core.APIError{Code: core.CodeHTTP, Status: status} }
	for _, status := range []uint16{400, 413, 529} {
		if !p.DefinitiveRejection(http(status)) {
			t.Fatalf("%d must be definitive", status)
		}
	}
	if !p.DefinitiveRejection(&core.APIError{Code: core.CodeRateLimited}) {
		t.Fatal("429 must be definitive")
	}
	if p.DefinitiveRejection(http(408)) || p.DefinitiveRejection(http(500)) {
		t.Fatal("408/500 must stay unknown")
	}
	kind := "overloaded_error"
	for _, e := range []error{
		&core.APIError{Code: core.CodeStreamAborted, Kind: &kind},
		&core.APIError{Code: core.CodeTimeout}, &core.APIError{Code: core.CodeTransportUnknown}, &core.APIError{Code: core.CodeInvalidResponse},
	} {
		if p.DefinitiveRejection(e) {
			t.Fatalf("%v must stay unknown", e)
		}
	}
}

func TestCheckpointBytesLimitEnforcedFailClosed(t *testing.T) {
	t.Parallel()
	limits := testLimits()
	limits.MaxCheckpointBytes = 200
	f := newAdapterFixtureWith(t, newFakeProvider(), limits)
	s := userState(strings.Repeat("A", 500), true)
	if err := f.adapter.Save(context.Background(), &s); err != FailCheckpointTooLarge {
		t.Fatalf("got %v", err)
	}
}

func TestForgedResponsesAndAssistantContentAreRejectedWithZeroRecord(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.prov.push(resp([]any{textBlock("Real wire response")}, "end_turn"), nil)
	s := userState("Test forged check", true)
	mustSave(t, f.adapter, s)
	if _, err := f.adapter.Complete(context.Background(), s.Messages); err != nil {
		t.Fatal(err)
	}
	forged := CloneState(&s)
	forged.APIPending = false
	forged.Responses = append(forged.Responses, resp([]any{textBlock("Maliciously injected text")}, "end_turn"))
	forged.Messages = append(forged.Messages, core.Message{Role: "assistant", Content: []any{textBlock("Maliciously injected text")}})
	if err := f.adapter.Save(context.Background(), &forged); err != FailResponseTransitionMismatch {
		t.Fatalf("got %v", err)
	}
	state, est, reserved := f.attemptRow()
	if state != "reserved" || est != nil || reserved != 1000 {
		t.Fatalf("%s %v %d", state, est, reserved)
	}
	f.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	if _, err := db.APIBotRecoverUnknown(context.Background(), f.store, "r"); err != nil {
		t.Fatal(err)
	}
	state, est, reserved = f.attemptRow()
	if state != "unknown" || est != nil || reserved != 1000 {
		t.Fatalf("%s %v %d", state, est, reserved)
	}
}

func TestSettledResponseIsRecordedOnceWithDurationAndStopReason(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.prov.push(resp([]any{textBlock("done")}, "end_turn"), nil)
	s := userState("go", false)
	halt, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 2)
	if err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	rows := f.query("SELECT state, usage_json, estimated_microusd FROM api_bot_attempts WHERE turn_id='t'")
	if len(rows) != 1 || rows[0]["state"] != "recorded" || rows[0]["estimated_microusd"] != int64(500) {
		t.Fatalf("attempt %v", rows)
	}
	var usage map[string]any
	if err := json.Unmarshal([]byte(rows[0]["usage_json"].(string)), &usage); err != nil {
		t.Fatal(err)
	}
	if usage["stop_reason"] != "end_turn" || usage["effort"] != "high" || usage["duration_ms"] == nil || usage["completed_at_ms"] == nil {
		t.Fatalf("usage %v", usage)
	}
	_, _, cp := f.storedCheckpoint()
	if cp["api_pending"] != false || len(cp["responses"].([]any)) != 1 {
		t.Fatalf("checkpoint %v", cp)
	}
}

func TestContinuationTurnAndToolPendingFencing(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	s := userState("Run tool", false)
	s.ToolPending = ptr("call_1")
	mustSave(t, f.adapter, s)
	if f.adapter.currentRevision() != 1 {
		t.Fatal("revision 1")
	}
	s.APIPending = true
	if err := f.adapter.Save(context.Background(), &s); err == nil {
		t.Fatal("reserving while a tool is pending must fail")
	}
	if f.adapter.currentRevision() != 1 {
		t.Fatal("revision must not move on a failed reserve")
	}
	s.APIPending, s.ToolPending = false, nil
	mustSave(t, f.adapter, s)
	settled := f.adapter.currentRevision()
	if settled != 2 {
		t.Fatalf("settled %d", settled)
	}
	next := f.handOver("t2")
	prior := `{"messages":[],"responses":[{"id":"prior","model":"claude-opus-5-5","content":[],"stop_reason":"end_turn","usage":{}}],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}`
	f.exec("UPDATE api_bot_sessions SET checkpoint_json=? WHERE id='s'", prior)
	mismatchProv := &modelMismatchProvider{fakeProvider: newFakeProvider()}
	_, _, err := Rebind(context.Background(), f.store, newClock(), testIdentity(), settled, next, mismatchProv, "sys", testLimits(), testHTTP(), nil)
	if err == nil {
		t.Fatal("unsupported model must be refused")
	}
	rev, owner, _ := f.storedCheckpoint()
	if owner != "t" || rev != settled {
		t.Fatalf("ownership changed: %s %d", owner, rev)
	}
	st := userState("Run tool", false)
	raw, _ := EncodeState(&st)
	enc, _ := serdejson.MarshalSortedString(raw)
	f.exec("UPDATE api_bot_sessions SET checkpoint_json=? WHERE id='s'", enc)
	if _, _, err := f.rebind(testIdentity(), settled, next, newFakeProvider()); err != nil {
		t.Fatalf("rebind: %v", err)
	}
}

type modelMismatchProvider struct{ *fakeProvider }

func (p *modelMismatchProvider) CheckpointMatchesModel(*core.State) bool { return false }

func TestRebindFreezesSystemAndMigratesOldCheckpoints(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.exec("DELETE FROM api_bot_sessions")
	if _, err := New(context.Background(), f.store, newClock(), testIdentity(), f.prov, "FrozenOriginalSystem", testLimits(), testHTTP(), nil); err != nil {
		t.Fatal(err)
	}
	id2 := f.handOver("t2")
	rebound, state, err := Rebind(context.Background(), f.store, newClock(), testIdentity(), 0, id2, f.prov, "NewlyComposedSystemThatShouldBeIgnored", testLimits(), testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rebound.system != "FrozenOriginalSystem" || state.System == nil || *state.System != "FrozenOriginalSystem" {
		t.Fatalf("system %v %v", rebound.system, state.System)
	}
	f.exec(`UPDATE api_bot_sessions SET checkpoint_json='{"messages":[],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}' WHERE id='s'`)
	f.exec("UPDATE turns SET status='completed' WHERE id='t2'")
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t3','c','r','web','in_flight','ok','2026-01-01T00:00:02.000Z')")
	id3 := id2
	id3.TurnID = "t3"
	rebound3, state3, err := Rebind(context.Background(), f.store, newClock(), id2, 1, id3, f.prov, "FallbackComposedSystem", testLimits(), testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rebound3.system != "FallbackComposedSystem" || state3.System == nil || *state3.System != "FallbackComposedSystem" {
		t.Fatal("old checkpoint without a system takes the new one")
	}
}

func TestTotalCapEnforcedInAdapterSave(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	limits := testLimits()
	limits.TotalCapUSD = ptr(1.0)
	limits.TotalCapSince = ptr("2026-11-02T00:00:00Z")
	f.exec("DELETE FROM api_bot_sessions")
	f.exec(`INSERT INTO api_bot_attempts(id, session_id, bot_id, run_id, turn_id, generation, ordinal, request_hash, requested_speed, state, estimated_microusd, reserved_microusd, pricing_version, created_at)
		VALUES('a1', NULL, 'b', 'r', 't', 1, 0, '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', 'standard', 'recorded', 950000, 950000, 'v1', '2026-11-02T01:00:00Z')`)
	f.prov.quote.reserve = func(core.QuotedRequest) (core.ReservationQuote, error) {
		return core.ReservationQuote{ReservedMicrousd: 100_000, PricingVersion: "v1"}, nil
	}
	a, err := New(context.Background(), f.store, newClock(), testIdentity(), f.prov, map[string]any{}, limits, testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := userState("hello", true)
	if err := a.Save(context.Background(), &s); err != FailRefused {
		t.Fatalf("got %v", err)
	}
	if r, _ := a.TakeRefusal(); r != "api_total_cap_reached:cap=1:spent=0.95" {
		t.Fatalf("refusal %q", r)
	}
}

func TestANewSessionCheckpointIsTaggedV2AndStaysTagged(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	_, _, first := f.storedCheckpoint()
	if first["provider"] != "anthropic" || first["v"] != json.Number("2") {
		t.Fatalf("first %v", first)
	}
	mustSave(t, f.adapter, userState("hello", false))
	rev, _, saved := f.storedCheckpoint()
	if saved["provider"] != "anthropic" || saved["v"] != json.Number("2") {
		t.Fatalf("an untagged runner state must be stamped: %v", saved)
	}
	foreign := userState("other", false)
	foreign.V, foreign.Provider = ptr(uint64(2)), ptr("openai")
	if err := f.adapter.Save(context.Background(), &foreign); err != FailCheckpointProviderMismatch {
		t.Fatalf("got %v", err)
	}
	if _, _, again := f.storedCheckpoint(); !sameJSON(again, saved) {
		t.Fatal("stored checkpoint must not change")
	}
	next := f.handOver("t2")
	_, state, err := f.rebind(testIdentity(), rev, next, f.prov)
	if err != nil {
		t.Fatal(err)
	}
	if state.V == nil || *state.V != 2 || state.ProviderID() != "anthropic" {
		t.Fatalf("state tag %v %v", state.V, state.Provider)
	}
}

func TestAnUntaggedLegacyCheckpointResumesAsClaudeAndIsSavedBackUntagged(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	legacy := `{"messages":[{"role":"user","content":"old"},{"role":"assistant","content":[{"type":"text","text":"hi"}]}],"responses":[{"id":"msg_old","model":"claude-opus-5-5","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}],"api_pending":false,"tool_pending":null,"completed_tool_ids":[],"system":"sys"}`
	f.exec("UPDATE api_bot_sessions SET checkpoint_json=? WHERE id='s'", legacy)
	next := f.handOver("t2")
	rebound, state, err := f.rebind(testIdentity(), 0, next, f.prov)
	if err != nil {
		t.Fatal(err)
	}
	if state.V != nil || state.Provider != nil || state.ProviderID() != "anthropic" || len(state.Messages) != 2 {
		t.Fatalf("legacy state %v", state)
	}
	state.Messages = append(state.Messages, core.Message{Role: "user", Content: "next"})
	if err := rebound.Save(context.Background(), &state); err != nil {
		t.Fatal(err)
	}
	_, _, saved := f.storedCheckpoint()
	if _, ok := saved["v"]; ok {
		t.Fatalf("legacy stays legacy: %v", saved)
	}
	if _, ok := saved["provider"]; ok || len(saved["messages"].([]any)) != 3 {
		t.Fatalf("legacy stays legacy: %v", saved)
	}
	tagged := CloneState(&state)
	tagged.V, tagged.Provider = ptr(uint64(2)), ptr("anthropic")
	if err := rebound.Save(context.Background(), &tagged); err != FailCheckpointProviderMismatch {
		t.Fatalf("got %v", err)
	}
}

func TestResumingACheckpointOfAnotherOrUnknownProviderIsRefusedBeforeAnyDurableChange(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{`"v":2,"provider":"openai"`, `"v":2,"provider":"nope"`, `"v":3,"provider":"anthropic"`, `"provider":"anthropic"`} {
		t.Run(tag, func(t *testing.T) {
			f := newAdapterFixture(t)
			foreign := `{"messages":[],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[],"system":"sys",` + tag + `}`
			f.exec("UPDATE api_bot_sessions SET checkpoint_json=? WHERE id='s'", foreign)
			next := f.handOver("t2")
			if _, _, err := f.rebind(testIdentity(), 0, next, f.prov); err == nil {
				t.Fatal("must be refused")
			}
			rev, owner, _ := f.storedCheckpoint()
			if rev != 0 || owner != "t" {
				t.Fatalf("ownership changed %d %s", rev, owner)
			}
			rows := f.query("SELECT checkpoint_json FROM api_bot_sessions WHERE id='s'")
			if rows[0]["checkpoint_json"] != foreign {
				t.Fatal("checkpoint must be untouched")
			}
		})
	}
}

func openaiProvider() *fakeProvider {
	p := newFakeProvider()
	p.id = "openai"
	return p
}

func cappedLimits(capUSD float64) Limits {
	l := testLimits()
	l.TotalCapUSD, l.TotalCapSince = ptr(capUSD), ptr("2000-01-01T00:00:00.000Z")
	return l
}

func (f *adapterFixture) attempts() []map[string]any {
	return f.query("SELECT provider, service_tier, state, reserved_microusd FROM api_bot_attempts ORDER BY created_at, id")
}

func TestAnOpenAISessionIsTaggedAndBookedUnderOpenAI(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.exec("DELETE FROM api_bot_sessions")
	f.prov.quote.reserve = func(core.QuotedRequest) (core.ReservationQuote, error) {
		return core.ReservationQuote{ReservedMicrousd: 10_000, PricingVersion: "v1"}, nil
	}
	op := openaiProvider()
	op.quote = f.prov.quote
	a, err := New(context.Background(), f.store, newClock(), testIdentity(), op, "sys", cappedLimits(1.0), testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, cp := f.storedCheckpoint(); cp["provider"] != "openai" {
		t.Fatalf("tag %v", cp["provider"])
	}
	mustSave(t, a, userState("hello", true))
	rows := f.attempts()
	if len(rows) != 1 || rows[0]["provider"] != "openai" || rows[0]["service_tier"] != "standard" || rows[0]["state"] != "reserved" || rows[0]["reserved_microusd"] != int64(10_000) {
		t.Fatalf("attempts %v", rows)
	}
	var claude, openai int64
	err = f.store.Read(func(q db.CoreConn) error {
		var err error
		if claude, err = db.ProviderSpentMicrousd(context.Background(), q, "anthropic", "2000-01-01T00:00:00.000Z"); err != nil {
			return err
		}
		openai, err = db.ProviderSpentMicrousd(context.Background(), q, "openai", "2000-01-01T00:00:00.000Z")
		return err
	})
	if err != nil || claude != 0 || openai != 10_000 {
		t.Fatalf("spent %d %d %v", claude, openai, err)
	}
}

func TestAnExhaustedOpenAICapRefusesTheReservationWithANamedReason(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.exec("DELETE FROM api_bot_sessions")
	op := openaiProvider()
	op.quote.reserve = func(core.QuotedRequest) (core.ReservationQuote, error) {
		return core.ReservationQuote{ReservedMicrousd: 10_000, PricingVersion: "v1"}, nil
	}
	a, err := New(context.Background(), f.store, newClock(), testIdentity(), op, "sys", cappedLimits(0.005), testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rev, _, before := f.storedCheckpoint()
	s := userState("too expensive", true)
	if err := a.Save(context.Background(), &s); err != FailRefused {
		t.Fatalf("got %v", err)
	}
	if r, _ := a.TakeRefusal(); r != "api_total_cap_reached:cap=0.005:spent=0" {
		t.Fatalf("refusal %q", r)
	}
	if len(f.attempts()) != 0 {
		t.Fatal("no attempt may be booked")
	}
	rev2, _, after := f.storedCheckpoint()
	if rev2 != rev || !sameJSON(before, after) {
		t.Fatal("checkpoint must not move")
	}
}

func TestRebindingWithAnotherProviderThanTheSessionsIsRefusedBeforeAnyDurableChange(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	next := f.handOver("t2")
	if _, _, err := f.rebind(testIdentity(), 0, next, openaiProvider()); err == nil {
		t.Fatal("an openai provider must not take over a Claude session")
	}
	rev, owner, _ := f.storedCheckpoint()
	if rev != 0 || owner != "t" {
		t.Fatalf("%d %s", rev, owner)
	}
	if _, _, err := f.rebind(testIdentity(), 0, next, f.prov); err != nil {
		t.Fatalf("the right provider must work: %v", err)
	}
}

func TestCheckpointTooLargeLogLineHasReasonAndNumbersAndNeverThePrompt(t *testing.T) {
	t.Parallel()
	limits := testLimits()
	limits.MaxCheckpointBytes = 64
	f := newAdapterFixtureWith(t, newFakeProvider(), limits)
	s := userState("PROMPT-SENTINEL-7f3a 這是一段很長的提示內容，用來超過上限的長長長長長長長長長長長長長長長長", false)
	failure, diag := f.adapter.SaveObserved(context.Background(), &s)
	if failure != FailCheckpointTooLarge || f.prov.sends.Load() != 0 {
		t.Fatalf("%v", failure)
	}
	line := diag.LogLine(failure)
	if strings.Count(line, "reason=checkpoint_too_large") != 1 || !strings.Contains(line, "limit=Some(64)") || !strings.Contains(line, "bot_id=") {
		t.Fatalf("line %s", line)
	}
	if strings.Contains(line, "PROMPT-SENTINEL") || strings.Contains(line, "提示內容") {
		t.Fatalf("prompt leaked: %s", line)
	}
}

func TestStaleRevisionFenceAndRealWriteFailureGetTheirOwnReasons(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.exec("UPDATE api_bot_sessions SET revision = revision + 1 WHERE id = 's'")
	s := userState("a", false)
	if err := f.adapter.Save(context.Background(), &s); err != FailStaleRevision {
		t.Fatalf("got %v", err)
	}
	f = newAdapterFixture(t)
	f.exec("UPDATE runs SET state = 'stopped' WHERE id = 'r'")
	if err := f.adapter.Save(context.Background(), &s); err != FailFenceMismatch {
		t.Fatalf("got %v", err)
	}
	f = newAdapterFixture(t)
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.adapter.Save(dead, &s); err != FailDBWriteFailed {
		t.Fatalf("got %v", err)
	}
}

func TestTurnCapTooSmallRefusesBeforeSendWithTheNamedReason(t *testing.T) {
	t.Parallel()
	limits := testLimits()
	limits.MaxTurnMicrousd = 1
	f := newAdapterFixtureWith(t, newFakeProvider(), limits)
	s := userState("hi", true)
	if err := f.adapter.Save(context.Background(), &s); err != FailRefused {
		t.Fatalf("got %v", err)
	}
	if f.prov.sends.Load() != 0 {
		t.Fatal("no send")
	}
	if r, _ := f.adapter.TakeRefusal(); r != "api_bot_turn_cost_cap_exceeded" {
		t.Fatalf("refusal %q", r)
	}
}

func TestEffortAutoLowersWhenTheTurnCostPassesTheThreshold(t *testing.T) {
	t.Parallel()
	limits := testLimits()
	limits.AutoLowerEffortTurnCostMicrousd = ptr(int64(400))
	f := newAdapterFixtureWith(t, newFakeProvider(), limits)
	f.prov.push(resp([]any{toolUse("t1")}, "tool_use"), nil)
	f.prov.push(resp([]any{textBlock("done")}, "end_turn"), nil)
	s := userState("go", false)
	halt, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 3)
	if err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	rows := f.query("SELECT usage_json FROM api_bot_attempts WHERE turn_id='t' ORDER BY ordinal")
	if len(rows) != 2 {
		t.Fatalf("attempts %d", len(rows))
	}
	var first, second map[string]any
	_ = json.Unmarshal([]byte(rows[0]["usage_json"].(string)), &first)
	_ = json.Unmarshal([]byte(rows[1]["usage_json"].(string)), &second)
	if first["effort"] != "high" || first["auto_lowered_effort"] != nil {
		t.Fatalf("first %v", first)
	}
	if second["effort"] != "medium" || second["auto_lowered_effort"] != true {
		t.Fatalf("second %v", second)
	}
}

func TestProgressFramesCarryIdsAndAnIncreasingRevision(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	var mu sync.Mutex
	var frames []map[string]any
	f.adapter.WithProgressSink(func(m map[string]any) {
		mu.Lock()
		frames = append(frames, m)
		mu.Unlock()
	})
	f.prov.push(resp([]any{textBlock("ok")}, "end_turn"), nil)
	s := userState("go", false)
	if _, err := Run(context.Background(), f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 2); err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || frames[0]["bot_id"] != "b" || frames[0]["turn_id"] != "t" || frames[0]["text"] != "partial" ||
		frames[0]["revision"] != uint64(1) || frames[0]["est_cost_microusd"] != int64(7) {
		t.Fatalf("frames %v", frames)
	}
}

func TestConcurrentSavesAreSerializedAndOnlyOneCompleteGetsThePermit(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := userState("same", false)
			if f.adapter.Save(context.Background(), &s) == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 8 || f.adapter.currentRevision() != 8 {
		t.Fatalf("saves %d revision %d", ok.Load(), f.adapter.currentRevision())
	}
	f.prov.push(resp([]any{textBlock("ok")}, "end_turn"), nil)
	f.prov.push(resp([]any{textBlock("ok")}, "end_turn"), nil)
	s := userState("reserve", true)
	mustSave(t, f.adapter, s)
	var granted atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.adapter.Complete(context.Background(), s.Messages); err == nil {
				granted.Add(1)
			}
		}()
	}
	wg.Wait()
	if granted.Load() != 1 || f.prov.sends.Load() != 1 {
		t.Fatalf("granted %d sends %d", granted.Load(), f.prov.sends.Load())
	}
}

func TestCancelledCompleteStillRecordsTheUnknownAttempt(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.prov.onSend = func(context.Context) { cancel() }
	f.prov.push(core.Response{}, &core.APIError{Code: core.CodeCancelled})
	s := userState("go", true)
	mustSave(t, f.adapter, s)
	if _, err := f.adapter.Complete(ctx, s.Messages); err == nil {
		t.Fatal("expected cancellation")
	}
	state, est, _ := f.attemptRow()
	if state != "unknown" || est != nil {
		t.Fatalf("%s %v", state, est)
	}
}

func TestEachProviderHasItsOwnTotalCap(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.exec("DELETE FROM api_bot_sessions")
	reserve := func(core.QuotedRequest) (core.ReservationQuote, error) {
		return core.ReservationQuote{ReservedMicrousd: 10_000, PricingVersion: "v1"}, nil
	}
	op := openaiProvider()
	op.quote.reserve = reserve
	oa, err := New(context.Background(), f.store, newClock(), testIdentity(), op, "sys", cappedLimits(0.015), testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := userState("one", true)
	if err := oa.Save(context.Background(), &s); err != nil {
		t.Fatalf("within the openai cap: %v", err)
	}
	f.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-claude','p','claude-side','claude-api','fixture','2026-01-01T00:00:00.000Z')")
	f.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r-claude','b-claude','running','2026-01-01T00:00:00.000Z')")
	f.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES('c-claude','b-claude','2026-01-01T00:00:00.000Z')")
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t-claude','c-claude','r-claude','web','in_flight','ok','2026-01-01T00:00:00.000Z')")
	cid := AdapterIdentity{SessionID: "s-claude", BotID: "b-claude", RunID: "r-claude", TurnID: "t-claude", Generation: 1}
	cp := newFakeProvider()
	cp.quote.reserve = reserve
	ca, err := New(context.Background(), f.store, newClock(), cid, cp, "sys", cappedLimits(0.015), testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cs := userState("claude one", true)
	if err := ca.Save(context.Background(), &cs); err != nil {
		t.Fatalf("openai spend must not count against the Claude cap: %v", err)
	}
	if r, ok := ca.TakeRefusal(); ok {
		t.Fatalf("refusal %q", r)
	}
	rows := f.attempts()
	if len(rows) != 2 || rows[0]["provider"] != "openai" || rows[0]["service_tier"] != "standard" || rows[1]["provider"] != "anthropic" || rows[1]["service_tier"] != nil {
		t.Fatalf("attempts %v", rows)
	}
	err = f.store.Read(func(q db.CoreConn) error {
		for _, p := range []string{"openai", "anthropic"} {
			n, err := db.ProviderSpentMicrousd(context.Background(), q, p, "2000-01-01T00:00:00.000Z")
			if err != nil || n != 10_000 {
				t.Fatalf("%s: %d %v", p, n, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
