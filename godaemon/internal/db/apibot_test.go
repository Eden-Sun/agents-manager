package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const apiEpoch = "1970-01-01T00:00:00.000Z"

func apiStore(t *testing.T) *CoreStore {
	t.Helper()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	seedAPIFixture(t, cs)
	return cs
}

func seedAPIFixture(t *testing.T, cs *CoreStore) {
	t.Helper()
	ctx := context.Background()
	err := cs.Write(ctx, func(q CoreConn) error {
		if _, err := execN(ctx, q, "INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p',?)", Now()); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			bot := NewBot(id, "p", id, "claude-api", "fixture", Now())
			if err := Insert(ctx, q, &bot); err != nil {
				return err
			}
			run := NewRun("r"+id, id, "running", Now())
			if err := Insert(ctx, q, &run); err != nil {
				return err
			}
			conv := NewConversation("c"+id, id, Now())
			if err := Insert(ctx, q, &conv); err != nil {
				return err
			}
			for i, status := range []string{"in_flight", "queued"} {
				turn := NewTurn(fmt.Sprintf("t%s%d", id, i+1), "c"+id, "web", status, Now())
				turn.RunID = strPtr("r" + id)
				if err := Insert(ctx, q, &turn); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func apiFence() Fence {
	return Fence{Session: "s", Bot: "a", Run: "ra", Turn: "ta1", Generation: 1, Revision: 0}
}

func apiFenceB() Fence {
	return Fence{Session: "sb", Bot: "b", Run: "rb", Turn: "tb1", Generation: 1, Revision: 0}
}

func apiCheckpoint(t *testing.T, pending bool) Checkpoint {
	t.Helper()
	cp, err := NewCheckpoint(map[string]any{
		"messages":           []any{map[string]any{"role": "user", "content": "PRIVATE-CHECKPOINT-ONLY"}},
		"responses":          []any{map[string]any{"content": []any{map[string]any{"type": "thinking", "thinking": "", "signature": "opaque-original"}}}},
		"api_pending":        pending,
		"tool_pending":       nil,
		"completed_tool_ids": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return cp
}

func apiAttemptData() Attempt {
	return Attempt{
		ID: "attempt-a", Ordinal: 0,
		RequestHash:      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Speed:            "fast",
		ReservedMicrousd: 100,
		PricingVersion:   "fixture-rates-v1",
	}
}

func apiAttemptOf(id string, reserved int64) Attempt {
	return Attempt{
		ID: id, Ordinal: 0,
		RequestHash:      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Speed:            "standard",
		ReservedMicrousd: reserved,
		PricingVersion:   "openai:gpt-6-luna:2026-11-18",
	}
}

func apiExec(t *testing.T, cs *CoreStore, query string, args ...any) error {
	t.Helper()
	return cs.Write(context.Background(), func(q CoreConn) error {
		_, err := execN(context.Background(), q, query, args...)
		return err
	})
}

func apiRead(t *testing.T, cs *CoreStore, query string, args []any, dest ...any) {
	t.Helper()
	err := cs.Read(func(q CoreConn) error {
		ok, err := scanOne(context.Background(), q, query, args, dest...)
		if err != nil {
			return err
		}
		if !ok {
			return errNoRow
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func apiCount(t *testing.T, cs *CoreStore, query string, args ...any) int64 {
	t.Helper()
	var n int64
	err := cs.Read(func(q CoreConn) error {
		var err error
		n, err = scanInt(context.Background(), q, query, args...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func mustFail(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected an error", what)
	}
}

func TestAPIBotFullCheckpointRoundTripsButDebugAndAccountingNeverIncludeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	c := apiCheckpoint(t, false)
	if err := APIBotCreate(ctx, cs, f, c); err != nil {
		t.Fatal(err)
	}
	loaded, err := APIBotLoad(ctx, cs, f)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Value(), c.Value()) {
		t.Fatalf("round trip changed the checkpoint")
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", c, c, c), "PRIVATE") {
		t.Fatal("debug formatting leaked the checkpoint")
	}
	rev, err := APIBotSave(ctx, cs, f, c)
	if err != nil {
		t.Fatal(err)
	}
	f.Revision = rev
	reloaded, err := APIBotLoad(ctx, cs, f)
	if err != nil {
		t.Fatal(err)
	}
	sig := reloaded.Value()["responses"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["signature"]
	if sig != "opaque-original" {
		t.Fatalf("signature = %v", sig)
	}
	if _, err := NewCheckpoint(map[string]any{"key_file": "should-not-persist"}); err == nil {
		t.Fatal("unknown field must be refused")
	}
	base := map[string]any{"messages": []any{}, "responses": []any{}, "api_pending": false, "tool_pending": nil, "completed_tool_ids": []any{}}
	with := func(extra map[string]any) error {
		v := map[string]any{}
		for k, val := range base {
			v[k] = val
		}
		for k, val := range extra {
			v[k] = val
		}
		_, err := NewCheckpoint(v)
		return err
	}
	if err := with(map[string]any{}); err != nil {
		t.Fatalf("untagged checkpoint: %v", err)
	}
	if err := with(map[string]any{"v": 2, "provider": "anthropic"}); err != nil {
		t.Fatalf("tagged checkpoint: %v", err)
	}
	bads := []map[string]any{
		{"v": 2}, {"provider": "anthropic"}, {"v": 1, "provider": "anthropic"}, {"v": 3, "provider": "anthropic"},
		{"v": 2, "provider": ""}, {"v": 2, "provider": "Open AI"}, {"v": "2", "provider": "anthropic"}, {"v": 2, "provider": 7},
	}
	for _, bad := range bads {
		if err := with(bad); err == nil {
			t.Fatalf("%v must be refused", bad)
		}
	}
	apiCountZero(t, cs, "SELECT COUNT(*) FROM api_bot_attempts")
}

func apiCountZero(t *testing.T, cs *CoreStore, query string) {
	t.Helper()
	if n := apiCount(t, cs, query); n != 0 {
		t.Fatalf("%s = %d, want 0", query, n)
	}
}

func TestAPIBotOldGenerationRevisionAndOtherBotRunTurnRejectWithoutWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	wrongs := []Fence{
		{Session: f.Session, Bot: "b", Run: f.Run, Turn: f.Turn, Generation: 1},
		{Session: f.Session, Bot: f.Bot, Run: "rb", Turn: f.Turn, Generation: 1},
		{Session: f.Session, Bot: f.Bot, Run: f.Run, Turn: "tb1", Generation: 1},
		{Session: f.Session, Bot: f.Bot, Run: f.Run, Turn: f.Turn, Generation: 2},
		{Session: f.Session, Bot: f.Bot, Run: f.Run, Turn: f.Turn, Generation: 1, Revision: 7},
	}
	for _, wrong := range wrongs {
		_, err := APIBotSave(ctx, cs, wrong, apiCheckpoint(t, false))
		mustFail(t, err, "save with wrong fence")
		_, err = APIBotReserve(ctx, cs, wrong, apiAttemptData(), apiCheckpoint(t, true), 1000, 10)
		mustFail(t, err, "reserve with wrong fence")
	}
	apiCountZero(t, cs, "SELECT COUNT(*) FROM api_bot_attempts")
	loaded, err := APIBotLoad(ctx, cs, f)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Value(), apiCheckpoint(t, false).Value()) {
		t.Fatal("checkpoint changed by rejected writes")
	}
}

func TestAPIBotDuplicateAttemptIsNotPermissionToSendAndReceiptCountsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	a := apiAttemptData()
	r, err := APIBotReserve(ctx, cs, f, a, apiCheckpoint(t, true), 1000, 10)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Reservation{Fresh: true, Revision: 1}) {
		t.Fatalf("first reservation = %+v", r)
	}
	r, err = APIBotReserve(ctx, cs, f, a, apiCheckpoint(t, true), 1000, 10)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Reservation{Revision: 1, State: "reserved"}) {
		t.Fatalf("duplicate reservation = %+v", r)
	}
	wrong := a
	wrong.RequestHash = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	_, err = APIBotReserve(ctx, cs, f, wrong, apiCheckpoint(t, true), 1000, 10)
	mustFail(t, err, "conflicting attempt id")

	f.Revision = 1
	usage := map[string]any{"input_tokens": 5, "output_tokens": 7, "speed": "fast", "vendor_extension": map[string]any{"count": 3}}
	est := int64(42)
	speed := "fast"
	receipt := Receipt{State: "recorded", ActualSpeed: &speed, Usage: usage, EstimatedMicrousd: &est}
	rev, err := APIBotRecord(ctx, cs, f, a.ID, receipt, apiCheckpoint(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if rev != 2 {
		t.Fatalf("record revision = %d", rev)
	}
	rev, err = APIBotRecord(ctx, cs, f, a.ID, receipt, apiCheckpoint(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if rev != 2 {
		t.Fatalf("replayed record revision = %d", rev)
	}
	apiCountOne(t, cs, "SELECT COUNT(*) FROM api_bot_attempts")
	var cost *int64
	var stored string
	apiRead(t, cs, "SELECT estimated_microusd,usage_json FROM api_bot_attempts", nil, &cost, &stored)
	if cost == nil || *cost != 42 {
		t.Fatalf("cost = %v", cost)
	}
	back, err := decodeJSON(stored)
	if err != nil {
		t.Fatal(err)
	}
	want, _, err := normalizeJSON(usage)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, want) {
		t.Fatalf("stored usage = %v", back)
	}
	if strings.Contains(stored, "PRIVATE") {
		t.Fatal("usage leaked checkpoint text")
	}
}

func apiCountOne(t *testing.T, cs *CoreStore, query string) {
	t.Helper()
	if n := apiCount(t, cs, query); n != 1 {
		t.Fatalf("%s = %d, want 1", query, n)
	}
}

func TestAPIBotHourlyLimitBlocksOnlyWhenPositive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	a := apiAttemptData()
	if _, err := APIBotReserve(ctx, cs, f, a, apiCheckpoint(t, true), 1000, 1); err != nil {
		t.Fatal(err)
	}
	f1 := f
	f1.Revision = 1
	est := int64(1)
	revision, err := APIBotRecord(ctx, cs, f1, a.ID, Receipt{State: "recorded", EstimatedMicrousd: &est}, apiCheckpoint(t, false))
	if err != nil {
		t.Fatal(err)
	}
	f2 := f1
	f2.Revision = revision
	next := a
	next.ID = "next"
	next.Ordinal = 1
	_, err = APIBotReserve(ctx, cs, f2, next, apiCheckpoint(t, true), 1000, 1)
	var refused ReserveRefused
	if !errors.As(err, &refused) || refused != ReserveRefusedHourlyLimit {
		t.Fatalf("expected hourly limit, got %v", err)
	}
	apiCountOne(t, cs, "SELECT COUNT(*) FROM api_bot_attempts")
	if _, err := APIBotReserve(ctx, cs, f2, next, apiCheckpoint(t, true), 1000, 0); err != nil {
		t.Fatalf("0 means unlimited: %v", err)
	}
	if n := apiCount(t, cs, "SELECT COUNT(*) FROM api_bot_attempts"); n != 2 {
		t.Fatalf("attempts = %d, want 2", n)
	}
}

func TestAPIBotBudgetRateAndUnknownReservationsRemainConservative(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	a := apiAttemptData()
	_, err := APIBotReserve(ctx, cs, f, a, apiCheckpoint(t, true), 99, 10)
	var refused ReserveRefused
	if !errors.As(err, &refused) || refused != ReserveRefusedTurnBudget {
		t.Fatalf("expected turn budget, got %v", err)
	}
	apiCountZero(t, cs, "SELECT COUNT(*) FROM api_bot_attempts")
	if _, err := APIBotReserve(ctx, cs, f, a, apiCheckpoint(t, true), 100, 1); err != nil {
		t.Fatal(err)
	}
	f.Revision = 1
	unknown := Receipt{State: "unknown"}
	if _, err := APIBotRecord(ctx, cs, f, a.ID, unknown, apiCheckpoint(t, false)); err == nil {
		t.Fatal("unknown with settled marker must be refused")
	}
	revision, err := APIBotRecord(ctx, cs, f, a.ID, unknown, apiCheckpoint(t, true))
	if err != nil {
		t.Fatal(err)
	}
	f.Revision = revision
	next := a
	next.ID = "next"
	next.Ordinal = 1
	if _, err := APIBotReserve(ctx, cs, f, next, apiCheckpoint(t, true), 1000, 10); err == nil {
		t.Fatal("pending checkpoint must not send again")
	}
	if _, err := APIBotRebind(ctx, cs, f, "ra", "ta2", 1); err == nil {
		t.Fatal("rebind to a turn that is not in flight must fail")
	}
	var est *int64
	var reserved int64
	apiRead(t, cs, "SELECT estimated_microusd,reserved_microusd FROM api_bot_attempts", nil, &est, &reserved)
	if est != nil || reserved != 100 {
		t.Fatalf("row = (%v, %d), want (nil, 100)", est, reserved)
	}
}

func TestAPIBotOnlyRetiredRunsAreRecoveredAndPendingToolNeverHandsOver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := APIBotReserve(ctx, cs, f, apiAttemptData(), apiCheckpoint(t, true), 1000, 10); err != nil {
		t.Fatal(err)
	}
	if n, err := APIBotRecoverUnknown(ctx, cs, "ra"); err != nil || n != 0 {
		t.Fatalf("live run recovered %d (%v)", n, err)
	}
	apiExec(t, cs, "UPDATE runs SET state='stopped' WHERE id='ra'")
	if n, err := APIBotRecoverUnknown(ctx, cs, "ra"); err != nil || n != 1 {
		t.Fatalf("stopped run recovered %d (%v)", n, err)
	}
	if n, err := APIBotRecoverUnknown(ctx, cs, "ra"); err != nil || n != 0 {
		t.Fatalf("second recovery touched %d (%v)", n, err)
	}
	var state string
	apiRead(t, cs, "SELECT state FROM api_bot_attempts", nil, &state)
	if state != "unknown" {
		t.Fatalf("state = %s", state)
	}
}

func TestAPIBotJoinedTurnCloseoutChangesAllExactLiveReservationsOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := APIBotReserve(ctx, cs, f, apiAttemptData(), apiCheckpoint(t, true), 1000, 10); err != nil {
		t.Fatal(err)
	}
	at := "2026-10-26T12:00:00.000Z"
	const hash1 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	apiExec(t, cs, "INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('reserved-b','s','a','ra','ta1',1,1,?,'standard','reserved',250,'fixture-v1',?)", hash1, Now())
	apiExec(t, cs, "INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,actual_speed,state,usage_json,reserved_microusd,estimated_microusd,pricing_version,created_at,finished_at) VALUES('recorded','s','a','ra','ta1',1,2,?,'fast','standard','recorded','{\"input_tokens\":7,\"output_tokens\":2}',300,43,'fixture-v1',?,'2026-10-25T12:00:00.000Z')", hash1, Now())
	apiExec(t, cs, "INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,actual_speed,state,usage_json,reserved_microusd,estimated_microusd,pricing_version,created_at,finished_at) VALUES('failed','s','a','ra','ta1',1,3,?,'standard','standard','failed','{\"input_tokens\":3}',320,18,'fixture-v1',?,'2026-10-24T12:00:00.000Z')", hash1, Now())
	apiExec(t, cs, "INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,actual_speed,state,usage_json,reserved_microusd,estimated_microusd,pricing_version,created_at,finished_at) VALUES('unknown','s','a','ra','ta1',1,4,?,'fast','fast','unknown','{\"input_tokens\":4}',340,NULL,'fixture-v1',?,'2026-10-23T12:00:00.000Z')", hash1, Now())
	apiExec(t, cs, "INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('detached',NULL,NULL,NULL,NULL,1,3,?,'fast','reserved',90,'fixture-v1',?)", hash1, Now())

	type recorded struct {
		State, Usage, Finished string
		Reserved               int64
		Estimated              int64
		Pricing                string
	}
	snapshot := func() recorded {
		var r recorded
		var usage, finished *string
		var est *int64
		apiRead(t, cs, "SELECT state,usage_json,finished_at,reserved_microusd,estimated_microusd,pricing_version FROM api_bot_attempts WHERE id='recorded'", nil, &r.State, &usage, &finished, &r.Reserved, &est, &r.Pricing)
		r.Usage = *usage
		r.Finished = *finished
		r.Estimated = *est
		return r
	}
	before := snapshot()

	for _, exact := range [][3]string{{"b", "ra", "ta1"}, {"a", "rb", "ta1"}, {"a", "ra", "ta2"}} {
		err := cs.Write(ctx, func(q CoreConn) error {
			n, err := CloseReservedUnknownOn(ctx, q, exact[0], exact[1], exact[2], at)
			if err != nil {
				return err
			}
			if n != 0 {
				return fmt.Errorf("closed %d for %v", n, exact)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	err := cs.Write(ctx, func(q CoreConn) error {
		n, err := CloseReservedUnknownOn(ctx, q, "a", "ra", "ta1", at)
		if err != nil {
			return err
		}
		if n != 2 {
			return fmt.Errorf("closed %d, want 2", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"attempt-a", "reserved-b"} {
		var state string
		var est *int64
		var reserved int64
		var finished *string
		apiRead(t, cs, "SELECT state,estimated_microusd,reserved_microusd,finished_at FROM api_bot_attempts WHERE id=?", []any{id}, &state, &est, &reserved, &finished)
		wantReserved := int64(250)
		if id == "attempt-a" {
			wantReserved = 100
		}
		if state != "unknown" || est != nil || reserved != wantReserved || finished == nil || *finished != at {
			t.Fatalf("%s = (%s, %v, %d, %v)", id, state, est, reserved, finished)
		}
	}
	if after := snapshot(); after != before {
		t.Fatalf("recorded row changed: %+v -> %+v", before, after)
	}
	var detachedState string
	var detachedBot, detachedRun, detachedTurn *string
	var detachedReserved int64
	var detachedEst *int64
	var detachedFinished *string
	apiRead(t, cs, "SELECT bot_id,run_id,turn_id,state,reserved_microusd,estimated_microusd,finished_at FROM api_bot_attempts WHERE id='detached'", nil,
		&detachedBot, &detachedRun, &detachedTurn, &detachedState, &detachedReserved, &detachedEst, &detachedFinished)
	if detachedBot != nil || detachedRun != nil || detachedTurn != nil || detachedState != "reserved" || detachedReserved != 90 || detachedEst != nil || detachedFinished != nil {
		t.Fatal("detached attempt must not be closed")
	}
}

func TestAPIBotSuccessfulHandoverFencesOldTurnAndExplicitRetirementErasesContent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	apiExec(t, cs, "UPDATE turns SET status='completed',completed_at=? WHERE id='ta1'", Now())
	apiExec(t, cs, "UPDATE turns SET status='in_flight' WHERE id='ta2'")
	rev, err := APIBotRebind(ctx, cs, f, "ra", "ta2", 1)
	if err != nil {
		t.Fatal(err)
	}
	if rev != 1 {
		t.Fatalf("rebind revision = %d", rev)
	}
	if _, err := APIBotLoad(ctx, cs, f); err == nil {
		t.Fatal("old turn must be fenced after handover")
	}
	f.Turn = "ta2"
	f.Revision = 1
	if _, err := APIBotLoad(ctx, cs, f); err != nil {
		t.Fatalf("new turn must load: %v", err)
	}
	if err := APIBotRetire(ctx, cs, f); err != nil {
		t.Fatal(err)
	}
	if _, err := APIBotLoad(ctx, cs, f); err == nil {
		t.Fatal("retired session must not load")
	}
	var raw string
	apiRead(t, cs, "SELECT checkpoint_json FROM api_bot_sessions", nil, &raw)
	if raw != "{}" {
		t.Fatalf("checkpoint after retirement = %s", raw)
	}
}

func TestAPIBotExpiryAndSoftDeletePurgePrivateStateButRetainUnknownAccounting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, softDelete := range []bool{false, true} {
		cs := apiStore(t)
		f := apiFence()
		if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
			t.Fatal(err)
		}
		if _, err := APIBotReserve(ctx, cs, f, apiAttemptData(), apiCheckpoint(t, true), 1000, 10); err != nil {
			t.Fatal(err)
		}
		if softDelete {
			apiExec(t, cs, "UPDATE bots SET deleted_at=? WHERE id='a'", Now())
		} else {
			apiExec(t, cs, "UPDATE api_bot_sessions SET expires_at=?", IsoIn(-1))
		}
		f.Revision = 1
		if _, err := APIBotLoad(ctx, cs, f); err == nil {
			t.Fatal("expired or deleted session must not load")
		}
		n, err := APIBotPrune(ctx, cs)
		if err != nil || n != 1 {
			t.Fatalf("prune = %d (%v), want 1", n, err)
		}
		if n, err := APIBotPrune(ctx, cs); err != nil || n != 0 {
			t.Fatalf("second prune = %d (%v), want 0", n, err)
		}
		apiCountZero(t, cs, "SELECT COUNT(*) FROM api_bot_sessions")
		var sessionID *string
		var state string
		var est *int64
		var reserved int64
		apiRead(t, cs, "SELECT session_id,state,estimated_microusd,reserved_microusd FROM api_bot_attempts", nil, &sessionID, &state, &est, &reserved)
		if sessionID != nil || state != "unknown" || est != nil || reserved != 100 {
			t.Fatalf("attempt after purge = (%v, %s, %v, %d)", sessionID, state, est, reserved)
		}
	}
}

func TestAPIBotHardBotPurgeCascadesPrivateDataButPreservesBillingAndRejectsSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	a := apiAttemptData()
	if _, err := APIBotReserve(ctx, cs, f, a, apiCheckpoint(t, true), 1000, 10); err != nil {
		t.Fatal(err)
	}
	f.Revision = 1
	bad := map[string]any{"key_file": "private", "input_tokens": 1}
	if _, err := APIBotRecord(ctx, cs, f, a.ID, Receipt{State: "recorded", Usage: bad, EstimatedMicrousd: ptrInt64(0)}, apiCheckpoint(t, false)); err == nil {
		t.Fatal("usage with a credential field must be refused")
	}
	rev, err := APIBotRecord(ctx, cs, f, a.ID, Receipt{State: "recorded", Usage: map[string]any{"input_tokens": 1}, EstimatedMicrousd: ptrInt64(12)}, apiCheckpoint(t, false))
	if err != nil {
		t.Fatal(err)
	}
	_ = rev
	apiExec(t, cs, "DELETE FROM turns WHERE conversation_id='ca'")
	apiExec(t, cs, "DELETE FROM conversations WHERE id='ca'")
	apiExec(t, cs, "DELETE FROM runs WHERE id='ra'")
	apiExec(t, cs, "DELETE FROM bots WHERE id='a'")
	apiCountZero(t, cs, "SELECT COUNT(*) FROM api_bot_sessions")
	var botID, sessionID *string
	var est *int64
	apiRead(t, cs, "SELECT bot_id,session_id,estimated_microusd FROM api_bot_attempts", nil, &botID, &sessionID, &est)
	if botID != nil || sessionID != nil || est == nil || *est != 12 {
		t.Fatalf("billing row = (%v, %v, %v)", botID, sessionID, est)
	}
}

func ptrInt64(n int64) *int64 { return &n }

func TestSanitizeContentBlocksStripsAllTextInputsOutputs(t *testing.T) {
	t.Parallel()
	input := []any{
		map[string]any{"type": "text", "text": "Secret user prompt text that must never be saved", "extra": 123},
		map[string]any{"type": "tool_use", "id": "toolu_abc123", "name": "bash", "input": map[string]any{"command": "rm -rf /private/data"}},
		map[string]any{"type": "thinking", "thinking": "Sensitive reasoning process", "signature": "sig_xyz"},
	}
	got, err := encodeCanonical(SanitizeContentBlocks(input))
	if err != nil {
		t.Fatal(err)
	}
	if got != `[{"type":"text"},{"name":"bash","type":"tool_use"},{"type":"thinking"}]` {
		t.Fatalf("sanitized = %s", got)
	}
}

func TestRejectedResponsesRetentionAndPrune(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	usage := map[string]any{"input_tokens": 10, "output_tokens": 20, "speed": "standard"}
	blocks := []any{map[string]any{"type": "text", "text": "secret"}}
	for i := 1; i <= 205; i++ {
		if _, err := APIBotRecordRejectedResponse(ctx, cs, RejectedResponseRecord{
			BotID: "a", TurnID: fmt.Sprintf("turn_%d", i), AttemptID: fmt.Sprintf("att_%d", i),
			CreatedAt: "2026-11-15T00:00:00Z", Reason: "untrusted_usage", ResponseModel: "claude-3-5-sonnet",
			StopReason: "end_turn", Usage: usage, ContentBlocks: blocks,
		}); err != nil {
			t.Fatal(err)
		}
	}
	bot := "a"
	rows, err := APIBotListRejectedResponses(ctx, cs, &bot, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 200 {
		t.Fatalf("rows = %d, want 200", len(rows))
	}
	if rows[0].TurnID != "turn_6" || rows[len(rows)-1].TurnID != "turn_205" {
		t.Fatalf("kept %s..%s", rows[0].TurnID, rows[len(rows)-1].TurnID)
	}
	if strings.Contains(rows[0].ContentBlocksJSON, "secret") || rows[0].ContentBlocksJSON != `[{"type":"text"}]` {
		t.Fatalf("content_blocks_json = %s", rows[0].ContentBlocksJSON)
	}
	apiExec(t, cs, "UPDATE bots SET deleted_at=? WHERE id='a'", Now())
	if n, err := APIBotPrune(ctx, cs); err != nil || n != 0 {
		t.Fatalf("prune sessions = %d (%v), want 0", n, err)
	}
	after, err := APIBotListRejectedResponses(ctx, cs, &bot, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 0 {
		t.Fatalf("rejected rows after bot delete = %d", len(after))
	}
}

func apiProviderSpent(t *testing.T, cs *CoreStore, provider string) int64 {
	t.Helper()
	var n int64
	err := cs.Read(func(q CoreConn) error {
		var err error
		n, err = ProviderSpentMicrousd(context.Background(), q, provider, apiEpoch)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNewAttemptsCarryTheirProviderWhichIsImmutableAndValidated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := APIBotReserve(ctx, cs, f, apiAttemptOf("old-path", 100), apiCheckpoint(t, true), 1000, 0); err != nil {
		t.Fatal(err)
	}
	var provider string
	var tier *string
	apiRead(t, cs, "SELECT provider, service_tier FROM api_bot_attempts WHERE id='old-path'", nil, &provider, &tier)
	if provider != "anthropic" || tier != nil {
		t.Fatalf("old-path = (%s, %v)", provider, tier)
	}
	f1 := f
	f1.Revision = 1
	est := int64(1)
	rev, err := APIBotRecord(ctx, cs, f1, "old-path", Receipt{State: "recorded", EstimatedMicrousd: &est}, apiCheckpoint(t, false))
	if err != nil {
		t.Fatal(err)
	}
	f2 := f1
	f2.Revision = rev
	standard := "standard"
	openai := ProviderScope{Provider: ProviderOpenAI, ServiceTier: &standard}
	oa := apiAttemptOf("oa", 100)
	oa.Ordinal = 1
	if _, err := APIBotReserveScoped(ctx, cs, f2, oa, apiCheckpoint(t, true), 1000, 0, openai); err != nil {
		t.Fatal(err)
	}
	apiRead(t, cs, "SELECT provider, service_tier FROM api_bot_attempts WHERE id='oa'", nil, &provider, &tier)
	if provider != "openai" || tier == nil || *tier != "standard" {
		t.Fatalf("oa = (%s, %v)", provider, tier)
	}
	for _, sql := range []string{
		"UPDATE api_bot_attempts SET provider='openai' WHERE id='old-path'",
		"UPDATE api_bot_attempts SET provider='anthropic' WHERE id='oa'",
		"UPDATE api_bot_attempts SET provider='mystery' WHERE id='oa'",
	} {
		mustFail(t, apiExec(t, cs, sql), sql)
	}
	mystery := ProviderScope{Provider: "mystery"}
	_, err = APIBotReserveScoped(ctx, cs, f, apiAttemptOf("x", 5), apiCheckpoint(t, true), 1000, 0, mystery)
	mustFail(t, err, "unknown provider")
}

func TestTheTwoProvidersNeverUseEachOthersCapOrHourlyBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	fa := apiFence()
	if err := APIBotCreate(ctx, cs, fa, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := APIBotReserve(ctx, cs, fa, apiAttemptOf("claude-1", 900), apiCheckpoint(t, true), 100000, 1); err != nil {
		t.Fatal(err)
	}
	limit := &TotalCap{Since: apiEpoch, CapMicrousd: 1000}
	fb := apiFenceB()
	if err := APIBotCreate(ctx, cs, fb, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	openai := ProviderScope{Provider: ProviderOpenAI, TotalCap: limit}
	if _, err := APIBotReserveScoped(ctx, cs, fb, apiAttemptOf("openai-1", 600), apiCheckpoint(t, true), 100000, 1, openai); err != nil {
		t.Fatal(err)
	}
	if got := apiProviderSpent(t, cs, ProviderAnthropic); got != 900 {
		t.Fatalf("anthropic spent = %d", got)
	}
	if got := apiProviderSpent(t, cs, ProviderOpenAI); got != 600 {
		t.Fatalf("openai spent = %d", got)
	}
	fb1 := fb
	fb1.Revision = 1
	est := int64(600)
	rev, err := APIBotRecord(ctx, cs, fb1, "openai-1", Receipt{State: "recorded", EstimatedMicrousd: &est}, apiCheckpoint(t, false))
	if err != nil {
		t.Fatal(err)
	}
	next := apiAttemptOf("openai-2", 500)
	next.Ordinal = 1
	fb2 := fb1
	fb2.Revision = rev
	_, err = APIBotReserveScoped(ctx, cs, fb2, next, apiCheckpoint(t, true), 100000, 0, openai)
	var capErr *TotalCapRefused
	if !errors.As(err, &capErr) || *capErr != (TotalCapRefused{CapMicrousd: 1000, SpentMicrousd: 600}) {
		t.Fatalf("expected cap refusal, got %v", err)
	}
	apiCountTwo(t, cs)
	fa1 := fa
	fa1.Revision = 1
	estA := int64(900)
	revA, err := APIBotRecord(ctx, cs, fa1, "claude-1", Receipt{State: "recorded", EstimatedMicrousd: &estA}, apiCheckpoint(t, false))
	if err != nil {
		t.Fatal(err)
	}
	claude := ProviderScope{Provider: ProviderAnthropic, TotalCap: &TotalCap{Since: apiEpoch, CapMicrousd: 1000}}
	second := apiAttemptOf("claude-2", 100)
	second.Ordinal = 1
	fa2 := fa1
	fa2.Revision = revA
	if _, err := APIBotReserveScoped(ctx, cs, fa2, second, apiCheckpoint(t, true), 100000, 0, claude); err != nil {
		t.Fatalf("Claude 900+100 does not exceed its own 1000: %v", err)
	}
}

func apiCountTwo(t *testing.T, cs *CoreStore) {
	t.Helper()
	if n := apiCount(t, cs, "SELECT COUNT(*) FROM api_bot_attempts"); n != 2 {
		t.Fatalf("attempts = %d, want 2", n)
	}
}

func TestTwoConcurrentReservationsForTheSameProviderCannotBothTakeTheLastBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for round := 0; round < 8; round++ {
		cs := apiStore(t)
		fa, fb := apiFence(), apiFenceB()
		if err := APIBotCreate(ctx, cs, fa, apiCheckpoint(t, false)); err != nil {
			t.Fatal(err)
		}
		if err := APIBotCreate(ctx, cs, fb, apiCheckpoint(t, false)); err != nil {
			t.Fatal(err)
		}
		scope := ProviderScope{Provider: ProviderOpenAI, TotalCap: &TotalCap{Since: apiEpoch, CapMicrousd: 1000}}
		cpA, cpB := apiCheckpoint(t, true), apiCheckpoint(t, true)
		var wg sync.WaitGroup
		var errA, errB error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errA = APIBotReserveScoped(ctx, cs, fa, apiAttemptOf("race-a", 600), cpA, 100000, 0, scope)
		}()
		go func() {
			defer wg.Done()
			_, errB = APIBotReserveScoped(ctx, cs, fb, apiAttemptOf("race-b", 600), cpB, 100000, 0, scope)
		}()
		wg.Wait()
		oks := 0
		for _, e := range []error{errA, errB} {
			if e == nil {
				oks++
			}
		}
		if oks != 1 {
			t.Fatalf("round %d: %d reservations succeeded: %v / %v", round, oks, errA, errB)
		}
		loser := errA
		if errA == nil {
			loser = errB
		}
		var capErr *TotalCapRefused
		if !errors.As(loser, &capErr) {
			t.Fatalf("round %d: loser was not refused by the total cap: %v", round, loser)
		}
		if got := apiProviderSpent(t, cs, ProviderOpenAI); got != 600 {
			t.Fatalf("round %d: openai spent = %d", round, got)
		}
	}
}

func TestAnUnaffordableReservationIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	f := apiFence()
	if err := APIBotCreate(ctx, cs, f, apiCheckpoint(t, false)); err != nil {
		t.Fatal(err)
	}
	openai := ProviderScope{Provider: ProviderOpenAI}
	_, err := APIBotReserveScoped(ctx, cs, f, apiAttemptOf("big", 600), apiCheckpoint(t, true), 500, 0, openai)
	var turnErr ReserveRefused
	if !errors.As(err, &turnErr) || turnErr != ReserveRefusedTurnBudget {
		t.Fatalf("expected turn budget refusal, got %v", err)
	}
	capped := ProviderScope{Provider: ProviderOpenAI, TotalCap: &TotalCap{Since: apiEpoch, CapMicrousd: 100}}
	_, err = APIBotReserveScoped(ctx, cs, f, apiAttemptOf("big", 600), apiCheckpoint(t, true), 5000, 0, capped)
	var capErr *TotalCapRefused
	if !errors.As(err, &capErr) {
		t.Fatalf("expected total cap refusal, got %v", err)
	}
	apiCountZero(t, cs, "SELECT COUNT(*) FROM api_bot_attempts")
}

func TestUsageThatLooksLikeItCarriesAnAPIKeyIsNeverStored(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"sk-test-SENTINEL-XYZ", "prefix sk-proj-abcdefgh12345 suffix", "sk-ant-api03-abcdef", "key=sk-AAAAAAAA"} {
		if !looksLikeAPIKey(bad) {
			t.Fatalf("%q must look like a key", bad)
		}
		if _, err := usageJSON(map[string]any{"input_tokens": 1, "output_tokens": 1, "note": bad}); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
	for _, ok := range []string{"task-list", "sk-short", "risk-assessment-notes", "desk-top-1"} {
		if looksLikeAPIKey(ok) {
			t.Fatalf("%q must not look like a key", ok)
		}
	}
	if _, err := usageJSON(map[string]any{"input_tokens": 1, "output_tokens": 1}); err != nil {
		t.Fatal(err)
	}
}
