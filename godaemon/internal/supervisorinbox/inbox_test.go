package supervisorinbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const inboxSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','h1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','b2','claude','h2','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('b3','p1','b3','claude','h3','t','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r1','b1','running','idle','w1:p1','t');
`

func seededStore(t *testing.T) *db.CoreStore {
	t.Helper()
	store, _ := testdb.ShadowStore(t, inboxSeed)
	return store
}

func insertAssignment(t *testing.T, store *db.CoreStore, id, crid, status, turnID, createdAt string, expectsReview int) {
	t.Helper()
	err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(),
			"INSERT INTO supervisor_assignments (id, supervisor_id, target_bot_id, client_request_id, turn_id, text, status, expects_review, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)",
			id, SupervisorID, "b1", crid, nullStr(turnID), "text", status, expectsReview, createdAt, createdAt)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func strp(s string) *string { return &s }

func scanRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dests ...any) error {
	return scanFirst(ctx, q, stmt, args, dests...)
}

func TestShortHashStability(t *testing.T) {
	h1 := baseline.ShortHash([]byte("hello world"))
	if h1 != baseline.ShortHash([]byte("hello world")) {
		t.Fatal("ShortHash is not stable")
	}
	if len(h1) != 12 {
		t.Fatalf("len = %d", len(h1))
	}
	if h1 == baseline.ShortHash([]byte("hello world!")) {
		t.Fatal("different input gave the same hash")
	}
	if h1 != "779a65e7023c" {
		t.Fatalf("FNV-1a golden differs from Rust short_hash: %s", h1)
	}
}

func TestSQLList(t *testing.T) {
	if got := SQLList([]string{"a", "b", "c"}); got != "'a','b','c'" {
		t.Fatalf("got %q", got)
	}
	if got := SQLList(nil); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestOpsAlertPayloadMatchesHandWrittenShapes(t *testing.T) {
	cases := []struct {
		name   string
		built  map[string]any
		expect map[string]any
	}{
		{
			"share_storage_full",
			OpsAlertPayload("share_storage_full", "b1", map[string]any{}, "d", "a"),
			map[string]any{"source": "daemon", "reason": "share_storage_full", "subject": "b1", "detail": "d", "action": "a"},
		},
		{
			"agents_gone_burst",
			OpsAlertPayload("agents_gone_burst", "h", map[string]any{"host": "h", "count": 2, "bots": []string{"x"}, "bot_names": []string{"n"}, "window_secs": 60, "first_gone_at": "f", "last_gone_at": "l"}, "d", "a"),
			map[string]any{"source": "daemon", "reason": "agents_gone_burst", "subject": "h", "host": "h", "count": 2, "bots": []string{"x"}, "bot_names": []string{"n"}, "window_secs": 60, "first_gone_at": "f", "last_gone_at": "l", "detail": "d", "action": "a"},
		},
		{
			"herdr_unexpected_restart",
			OpsAlertPayload("herdr_unexpected_restart", "local herdr", map[string]any{"recovery_id": "r", "resumed_count": 1, "failed_count": 0, "children_lost_count": 0, "limited": false, "skipped": 0}, "d", "a"),
			map[string]any{"source": "daemon", "reason": "herdr_unexpected_restart", "subject": "local herdr", "recovery_id": "r", "resumed_count": 1, "failed_count": 0, "children_lost_count": 0, "limited": false, "skipped": 0, "detail": "d", "action": "a"},
		},
		{
			"extra_key_overwritten",
			OpsAlertPayload("r", "s", map[string]any{"x": 1, "reason": "old"}, "d", "a"),
			map[string]any{"source": "daemon", "reason": "r", "subject": "s", "x": 1, "detail": "d", "action": "a"},
		},
	}
	for _, c := range cases {
		got, err := serdejson.MarshalSortedString(c.built)
		if err != nil {
			t.Fatal(err)
		}
		want, err := serdejson.MarshalSortedString(c.expect)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s:\n got %s\nwant %s", c.name, got, want)
		}
	}
}

func TestStatesMatchRustSource(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "crates", "am-base", "src", "supervisor_inbox.rs"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, `pub const SUPERVISOR_ID: &str = "`+SupervisorID+`";`) {
		t.Fatal("SUPERVISOR_ID drifted from Rust")
	}
	for name, list := range map[string][]string{"EXECUTING_STATES": ExecutingStates, "OPEN_STATES": OpenStates, "STALLED_STATES": StalledStates} {
		quoted := make([]string, len(list))
		for i, s := range list {
			quoted[i] = `"` + s + `"`
		}
		if want := "[" + strings.Join(quoted, ", ") + "]"; !strings.Contains(src, want) {
			t.Fatalf("%s drifted from Rust: want %s in supervisor_inbox.rs", name, want)
		}
	}
}

func TestAssignmentHelpers(t *testing.T) {
	a := Assignment{ID: "a1", ClientRequestID: "c1", Status: "queued", ExpectsReview: 1, OwnershipJSON: strp(`["x.go","y.go"]`)}
	if a.IsNotice() || !a.IsOpen() || !a.IsExecuting() {
		t.Fatalf("flags wrong: %+v", a)
	}
	if got := a.DispatchCRID(); got != "c1" {
		t.Fatalf("crid = %q", got)
	}
	a.QuotaRetries = 2
	if got := a.DispatchCRID(); got != "c1#r2" {
		t.Fatalf("retry crid = %q", got)
	}
	if got := a.Ownership(); len(got) != 2 || got[0] != "x.go" || got[1] != "y.go" {
		t.Fatalf("ownership = %v", got)
	}
	bad := Assignment{OwnershipJSON: strp(`not json`)}
	if got := bad.Ownership(); got == nil || len(got) != 0 {
		t.Fatalf("malformed ownership = %#v", got)
	}
	if got := (Assignment{}).Ownership(); got == nil || len(got) != 0 {
		t.Fatalf("missing ownership = %#v", got)
	}
	blocked := Assignment{Status: "blocked", ExpectsReview: 1}
	if !blocked.IsOpen() || blocked.IsExecuting() {
		t.Fatal("blocked should be open but not executing")
	}
	notice := Assignment{Status: "completed", ExpectsReview: 0, ReviewRole: strp("patrol")}
	j := notice.ToJSON()
	if j["kind"] != "notice" || j["expects_review"] != false || j["open"] != false || j["review_role"] != "patrol" {
		t.Fatalf("json = %v", j)
	}
	if j["turn_id"] != nil || j["evidence_complete"] != nil {
		t.Fatalf("nil options must stay null: %v", j)
	}
	def := Assignment{Status: "queued", ExpectsReview: 1}
	if got := def.ToJSON()["review_role"]; got != "responder" {
		t.Fatalf("default review_role = %v", got)
	}
}

func TestUnsettledAssignmentsAndLookups(t *testing.T) {
	store := seededStore(t)
	insertAssignment(t, store, "a-old-done", "c0", "completed", "", "2026-01-01T00:00:00.000Z", 1)
	insertAssignment(t, store, "a-queued", "c1", "queued", "turn-1", "2026-01-02T00:00:00.000Z", 1)
	insertAssignment(t, store, "a-quota", "c2", "quota_blocked", "", "2026-01-03T00:00:00.000Z", 1)
	insertAssignment(t, store, "a-notice", "c3", "awaiting_review", "turn-3", "2026-01-04T00:00:00.000Z", 0)
	insertAssignment(t, store, "a-same-ts", "c4", "blocked", "", "2026-01-03T00:00:00.000Z", 1)

	err := store.Read(func(q db.CoreConn) error {
		list, err := UnsettledAssignments(context.Background(), q)
		if err != nil {
			return err
		}
		var ids []string
		for _, a := range list {
			ids = append(ids, a.ID)
		}
		if strings.Join(ids, ",") != "a-queued,a-quota,a-same-ts,a-notice" {
			t.Fatalf("unsettled order = %v", ids)
		}
		a, err := AssignmentByCRID(context.Background(), q, "c3")
		if err != nil || a == nil || !a.IsNotice() || a.Status != "awaiting_review" {
			t.Fatalf("by crid = %+v err=%v", a, err)
		}
		byTurn, err := AssignmentByTurn(context.Background(), q, "turn-1")
		if err != nil || byTurn == nil || byTurn.ID != "a-queued" {
			t.Fatalf("by turn = %+v err=%v", byTurn, err)
		}
		byID, err := AssignmentByID(context.Background(), q, "missing")
		if err != nil || byID != nil {
			t.Fatalf("missing = %+v err=%v", byID, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBotsLiveAndClaimOwnership(t *testing.T) {
	store := seededStore(t)
	ctx := context.Background()
	err := store.Read(func(q db.CoreConn) error {
		for _, c := range []struct {
			ids  []string
			want bool
		}{{nil, true}, {[]string{}, true}, {[]string{"b1", "b2"}, true}, {[]string{"b1", "b3"}, false}, {[]string{"missing"}, false}} {
			got, err := BotsLive(ctx, q, c.ids)
			if err != nil || got != c.want {
				t.Fatalf("%v: got %v err=%v", c.ids, got, err)
			}
		}
		empty, err := ClaimOwnership(ctx, q, nil)
		if err != nil || empty != "[]" {
			t.Fatalf("empty claim = %q err=%v", empty, err)
		}
		own, err := ClaimOwnership(ctx, q, []string{"b1"})
		if err != nil || !strings.Contains(own, `"id":"b1"`) || !strings.Contains(own, `"run":"r1"`) {
			t.Fatalf("claim = %q err=%v", own, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPushInboxDedupesByEventKey(t *testing.T) {
	store := seededStore(t)
	ctx := context.Background()
	id, inserted, err := PushInbox(ctx, store, "turn:t1:completed", "turn_done", strp("a1"), strp("b1"), nil, map[string]any{"ok": true})
	if err != nil || !inserted || id == "" {
		t.Fatalf("first: id=%q inserted=%v err=%v", id, inserted, err)
	}
	id2, inserted2, err := PushInbox(ctx, store, "turn:t1:completed", "turn_done", nil, nil, nil, map[string]any{"ok": false})
	if err != nil || inserted2 || id2 != "" {
		t.Fatalf("duplicate: id=%q inserted=%v err=%v", id2, inserted2, err)
	}
	err = store.Read(func(q db.CoreConn) error {
		var payload, state string
		var assignmentID *string
		if err := scanRow(ctx, q, "SELECT payload_json, state, assignment_id FROM supervisor_inbox WHERE event_key='turn:t1:completed'", nil, &payload, &state, &assignmentID); err != nil {
			return err
		}
		if payload != `{"ok":true}` || state != "pending" || assignmentID == nil || *assignmentID != "a1" {
			t.Fatalf("row payload=%s state=%s assignment=%v", payload, state, assignmentID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPushInboxIfLiveWritesOnlyWhileOwnershipAndBotsMatch(t *testing.T) {
	store := seededStore(t)
	ctx := context.Background()
	var own string
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		own, err = ClaimOwnership(ctx, q, []string{"b1", "b2"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	payload := OpsAlertPayload("r", "s", nil, "d", "a")
	if _, inserted, err := PushInboxIfLive(ctx, store, "k-stale", "ops_alert", nil, nil, nil, payload, []string{"b1", "b2"}, "[]"); err != nil || inserted {
		t.Fatalf("stale ownership wrote: inserted=%v err=%v", inserted, err)
	}
	if _, inserted, err := PushInboxIfLive(ctx, store, "k-dead", "ops_alert", nil, nil, nil, payload, []string{"b1", "b3"}, own); err != nil || inserted {
		t.Fatalf("deleted bot wrote: inserted=%v err=%v", inserted, err)
	}
	if _, inserted, err := PushInboxIfLive(ctx, store, "k-ok", "ops_alert", nil, nil, nil, payload, []string{"b1", "b2"}, own); err != nil || !inserted {
		t.Fatalf("live write refused: inserted=%v err=%v", inserted, err)
	}
	if _, inserted, err := PushInboxIfLive(ctx, store, "k-ok", "ops_alert", nil, nil, nil, payload, []string{"b1", "b2"}, own); err != nil || inserted {
		t.Fatalf("same key wrote twice: inserted=%v err=%v", inserted, err)
	}
}

func TestPushInboxTxSharesCallerTransaction(t *testing.T) {
	store := seededStore(t)
	ctx := context.Background()
	err := store.Write(ctx, func(q db.CoreConn) error {
		if _, _, err := PushInboxTx(ctx, q, "tx:1", "ops_alert", nil, nil, nil, map[string]any{}); err != nil {
			return err
		}
		return errRollback
	})
	if err != errRollback {
		t.Fatalf("write err = %v", err)
	}
	err = store.Read(func(q db.CoreConn) error {
		var n int
		if err := scanRow(ctx, q, "SELECT COUNT(*) FROM supervisor_inbox WHERE event_key='tx:1'", nil, &n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("rolled-back tx left %d rows", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var errRollback = errString("rollback")

type errString string

func (e errString) Error() string { return string(e) }

func TestObserverFiresOnlyOnNewRows(t *testing.T) {
	inboxObserver.Store(nil)
	t.Cleanup(func() { inboxObserver.Store(nil) })
	var seen []string
	SetInboxObserver(func(eventKey, kind string, _ map[string]any) {
		seen = append(seen, eventKey+"|"+kind)
	})
	SetInboxObserver(func(string, string, map[string]any) { seen = append(seen, "second-setter-ignored") })
	store := seededStore(t)
	ctx := context.Background()
	if _, _, err := PushInbox(ctx, store, "obs:1", "turn_done", nil, nil, nil, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PushInbox(ctx, store, "obs:1", "turn_done", nil, nil, nil, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(q db.CoreConn) error {
		_, _, err := PushInboxTx(ctx, q, "obs:tx", "turn_done", nil, nil, nil, map[string]any{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "obs:1|turn_done" {
		t.Fatalf("observer saw %v", seen)
	}
}

func TestAddNoteWritesSortedBody(t *testing.T) {
	store := seededStore(t)
	ctx := context.Background()
	id, err := AddNote(ctx, store, "force_release", map[string]any{"z": 1, "a": "x"})
	if err != nil || id == "" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	err = store.Read(func(q db.CoreConn) error {
		var kind, body, sup string
		if err := scanRow(ctx, q, "SELECT kind, body, supervisor_id FROM supervisor_notes WHERE id=?", []any{id}, &kind, &body, &sup); err != nil {
			return err
		}
		if kind != "force_release" || body != `{"a":"x","z":1}` || sup != SupervisorID {
			t.Fatalf("note kind=%s body=%s sup=%s", kind, body, sup)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
