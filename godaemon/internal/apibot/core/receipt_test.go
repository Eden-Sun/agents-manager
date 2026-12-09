package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const receiptSeed = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b','p','receipt','claude-api','fake','2026-01-01T00:00:00.000Z');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('r','b','running','2026-01-01T00:00:00.000Z');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c','b','2026-01-01T00:00:00.000Z');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z');
`

func receiptFixture(t *testing.T) (*db.CoreStore, AdapterIdentity) {
	t.Helper()
	cs, _ := testdb.ShadowStore(t, receiptSeed)
	cp, err := db.NewCheckpoint(map[string]any{
		"messages":           []any{},
		"responses":          []any{},
		"api_pending":        false,
		"tool_pending":       nil,
		"completed_tool_ids": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	fence := db.Fence{Session: "s", Bot: "b", Run: "r", Turn: "t", Generation: 1, Revision: 0}
	if err := db.APIBotCreate(context.Background(), cs, fence, cp); err != nil {
		t.Fatal(err)
	}
	return cs, AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}
}

func mustVisible(t *testing.T, text string) Payload {
	t.Helper()
	p, err := VisiblePayload(text)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustEnded(t *testing.T, o JoinOutcome) Payload {
	t.Helper()
	p, err := EndedPayload(o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func execRaw(t *testing.T, cs *db.CoreStore, query string) {
	t.Helper()
	err := cs.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query)
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func readOne(t *testing.T, cs *db.CoreStore, query string, dest ...any) {
	t.Helper()
	err := cs.Read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(context.Background(), query)
		if err != nil {
			return err
		}
		defer rs.Close()
		if !rs.Next() {
			return rs.Err()
		}
		return rs.Scan(dest...)
	})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func countRows(t *testing.T, cs *db.CoreStore, query string) int64 {
	t.Helper()
	var n int64
	readOne(t, cs, query, &n)
	return n
}

func TestReceiptVisibleOnlyRedactedIdempotentAndConflict(t *testing.T) {
	cs, id := receiptFixture(t)
	ctx := context.Background()
	p := mustVisible(t, "PRIVATE_VISIBLE_SENTINEL")
	debug := p.String()
	if strings.Contains(debug, "PRIVATE_VISIBLE_SENTINEL") || !strings.Contains(debug, "redacted") {
		t.Fatalf("debug leaks text: %s", debug)
	}
	if got, err := Save(ctx, cs, id, 0, p); err != nil || got != SavedInserted {
		t.Fatalf("first save = %v, %v", got, err)
	}
	if got, err := Save(ctx, cs, id, 0, p); err != nil || got != SavedExisting {
		t.Fatalf("retry = %v, %v", got, err)
	}
	if _, err := Save(ctx, cs, id, 0, mustVisible(t, "different")); err != ErrReceiptConflict {
		t.Fatalf("conflict err = %v", err)
	}
	var text string
	readOne(t, cs, "SELECT final_text FROM api_bot_join_receipts", &text)
	if text != "PRIVATE_VISIBLE_SENTINEL" {
		t.Fatalf("stored text = %q", text)
	}
	for _, secret := range []string{"SECRET_THINKING", "SECRET_TOOL"} {
		if strings.Contains(text, secret) || strings.Contains(debug, secret) {
			t.Fatalf("secret %s visible", secret)
		}
	}
	page, err := StartupPageOf(ctx, cs, nil, 1)
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("startup page = %d, %v", len(page.Rows), err)
	}
}

func TestReceiptBoundsAndTerminalPayloadContract(t *testing.T) {
	if _, err := VisiblePayload(strings.Repeat("é", MaxTextBytes/2+1)); err != ErrReceiptBounds {
		t.Fatalf("multibyte over bound = %v", err)
	}
	if _, err := VisiblePayload(strings.Repeat("x", MaxTextBytes)); err != nil {
		t.Fatalf("exact bound rejected: %v", err)
	}
	if _, err := EndedPayload(JoinCompleted); err != ErrReceiptInvalid {
		t.Fatalf("ended completed = %v", err)
	}
	cs, id := receiptFixture(t)
	ctx := context.Background()
	for _, limit := range []int{0, -1} {
		if _, err := StartupPageOf(ctx, cs, nil, limit); err != ErrReceiptBounds {
			t.Fatalf("limit %d = %v", limit, err)
		}
	}
	if _, err := StartupPageOf(ctx, cs, nil, MaxBatch+1); err != ErrReceiptBounds {
		t.Fatalf("limit too big = %v", err)
	}
	if got, err := Save(ctx, cs, id, 0, mustEnded(t, JoinCancelled)); err != nil || got != SavedInserted {
		t.Fatalf("cancel save = %v, %v", got, err)
	}
	if n := countRows(t, cs, "SELECT COUNT(*) FROM api_bot_join_receipts WHERE final_text IS NULL"); n != 1 {
		t.Fatalf("null text rows = %d", n)
	}
	if err := cs.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE api_bot_join_receipts SET final_text='invalid'")
		return err
	}); err == nil {
		t.Fatal("terminal row accepted final_text")
	}
}

func TestReceiptOwnerFencesRejectEachChangedDimension(t *testing.T) {
	for _, sql := range []string{
		"UPDATE api_bot_sessions SET generation=2",
		"UPDATE api_bot_sessions SET revision=1",
		"UPDATE api_bot_sessions SET retired_at='retired'",
		"UPDATE api_bot_sessions SET expires_at='2000'",
		"UPDATE api_bot_sessions SET owner_run_id=NULL",
		"UPDATE api_bot_sessions SET owner_turn_id=NULL",
		"UPDATE bots SET deleted_at='deleted'",
		"UPDATE bots SET kind='codex'",
		"UPDATE runs SET state='stopping'",
		"UPDATE turns SET status='completed'",
		"UPDATE turns SET delivery='pending'",
	} {
		cs, id := receiptFixture(t)
		execRaw(t, cs, sql)
		if got, err := Save(context.Background(), cs, id, 0, mustEnded(t, JoinFailed)); err != nil || got != SavedFenced {
			t.Errorf("%s: save = %v, %v", sql, got, err)
		}
	}
	cs, id := receiptFixture(t)
	for field := 0; field < 5; field++ {
		stale := id
		switch field {
		case 0:
			stale.SessionID = "other"
		case 1:
			stale.BotID = "other"
		case 2:
			stale.RunID = "other"
		case 3:
			stale.TurnID = "other"
		default:
			stale.Generation = 2
		}
		if got, err := Save(context.Background(), cs, stale, 0, mustEnded(t, JoinFailed)); err != nil || got != SavedFenced {
			t.Errorf("field %d: save = %v, %v", field, got, err)
		}
	}
}

func TestReceiptMarkCASAndRetentionPreserveLedgerAndOwner(t *testing.T) {
	cs, id := receiptFixture(t)
	ctx := context.Background()
	execRaw(t, cs, "INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at)VALUES('a','s','b','r','t',1,0,'hash','fast','unknown',123,'fixture','2026-01-01T00:00:00.000Z')")
	if _, err := Save(ctx, cs, id, 0, mustEnded(t, JoinFailed)); err != nil {
		t.Fatal(err)
	}
	page, err := StartupPageOf(ctx, cs, nil, MaxBatch)
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("page = %d, %v", len(page.Rows), err)
	}
	item := page.Rows[0].Item
	item.Revision = 1
	if err := cs.Write(ctx, func(q db.CoreConn) error {
		ok, err := MarkOn(ctx, q, item, DispositionApplied)
		if err != nil || ok {
			t.Errorf("stale revision mark = %v, %v", ok, err)
		}
		item.Revision = 0
		ok, err = MarkOn(ctx, q, item, DispositionFenced)
		if err != nil || !ok {
			t.Errorf("first mark = %v, %v", ok, err)
		}
		ok, err = MarkOn(ctx, q, item, DispositionApplied)
		if err != nil || ok {
			t.Errorf("second mark = %v, %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if page, err := StartupPageOf(ctx, cs, nil, 1); err != nil || len(page.Rows) != 0 {
		t.Fatalf("after fence page = %d, %v", len(page.Rows), err)
	}
	execRaw(t, cs, "DELETE FROM api_bot_sessions WHERE id='s'")
	if n := countRows(t, cs, "SELECT COUNT(*) FROM api_bot_join_receipts"); n != 0 {
		t.Fatalf("receipts after session delete = %d", n)
	}
	if n := countRows(t, cs, "SELECT reserved_microusd FROM api_bot_attempts WHERE id='a'"); n != 123 {
		t.Fatalf("reservation = %d", n)
	}
	if n := countRows(t, cs, "SELECT COUNT(*) FROM runs WHERE id='r'"); n != 1 {
		t.Fatalf("run rows = %d", n)
	}
}

func TestReceiptStopAfterSaveCannotOverwriteOrRevalidateOldReceipt(t *testing.T) {
	cs, id := receiptFixture(t)
	ctx := context.Background()
	p := mustVisible(t, "joined final")
	if got, err := Save(ctx, cs, id, 0, p); err != nil || got != SavedInserted {
		t.Fatalf("save = %v, %v", got, err)
	}
	execRaw(t, cs, "UPDATE runs SET state='stopping' WHERE id='r'")
	if got, err := Save(ctx, cs, id, 0, p); err != nil || got != SavedFenced {
		t.Fatalf("after stop = %v, %v", got, err)
	}
	var text string
	readOne(t, cs, "SELECT final_text FROM api_bot_join_receipts", &text)
	if text != "joined final" {
		t.Fatalf("text = %q", text)
	}
}

func TestReceiptExactLoadAndPendingMatchDoNotExposeOrConfuseOwner(t *testing.T) {
	cs, id := receiptFixture(t)
	ctx := context.Background()
	if _, err := Save(ctx, cs, id, 0, mustVisible(t, "PRIVATE_READ_SENTINEL")); err != nil {
		t.Fatal(err)
	}
	stored, err := Load(ctx, cs, id)
	if err != nil || stored == nil || stored.State != ReceiptPending {
		t.Fatalf("load = %+v, %v", stored, err)
	}
	if text, ok := stored.Item.Payload.Text(); !ok || text != "PRIVATE_READ_SENTINEL" {
		t.Fatalf("text = %q %v", text, ok)
	}
	if strings.Contains(stored.Item.Payload.String(), "PRIVATE_READ_SENTINEL") {
		t.Fatal("payload debug leaks text")
	}
	wrong := id
	wrong.RunID = "other"
	if got, err := Load(ctx, cs, wrong); err != nil || got != nil {
		t.Fatalf("wrong run load = %+v, %v", got, err)
	}
	if err := cs.Write(ctx, func(q db.CoreConn) error {
		if ok, err := MatchesOn(ctx, q, stored.Item, ReceiptPending); err != nil || !ok {
			t.Errorf("pending match = %v, %v", ok, err)
		}
		if ok, err := MatchesOn(ctx, q, stored.Item, ReceiptApplied); err != nil || ok {
			t.Errorf("applied match = %v, %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := VisiblePayload(strings.Repeat("x", MaxTextBytes+1)); err != ErrReceiptBounds {
		t.Fatalf("over bound = %v", err)
	}
}

func TestReceiptExpiryComparesCanonicalTimestamps(t *testing.T) {
	tz8 := time.FixedZone("+08:00", 8*3600)
	expiredLocal := time.Now().Add(-time.Hour).In(tz8).Format(time.RFC3339)
	for _, tc := range []struct {
		expires string
		want    Saved
	}{
		{"2000-01-01T00:00:00+08:00", SavedFenced},
		{"2999-01-01T00:00:00+08:00", SavedInserted},
		{expiredLocal, SavedFenced},
	} {
		cs, id := receiptFixture(t)
		execRaw(t, cs, "UPDATE api_bot_sessions SET expires_at='"+tc.expires+"'")
		got, err := Save(context.Background(), cs, id, 0, mustEnded(t, JoinFailed))
		if err != nil || got != tc.want {
			t.Errorf("expires %s: save = %v, %v; want %v", tc.expires, got, err, tc.want)
		}
	}
}
