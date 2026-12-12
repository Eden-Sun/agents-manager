package dueactions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func exec(t *testing.T, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func strp(s string) *string { return &s }

func seeded(t *testing.T) *db.CoreStore {
	t.Helper()
	s, _ := testdb.ShadowStore(t, "")
	return s
}

func assignment(t *testing.T, s *db.CoreStore, id, status string, next, resume *string, attempts int) {
	t.Helper()
	exec(t, s, `INSERT INTO supervisor_assignments
		(id, supervisor_id, target_bot_id, client_request_id, text, status, attempts, next_attempt_at, resume_at, error, created_at, updated_at)
		VALUES (?, 'agm', 'bot1', ?, 'x', ?, ?, ?, ?, 'boom', ?, ?)`,
		id, "crid-"+id, status, attempts, next, resume, db.Now(), db.Now())
}

func hookEvent(t *testing.T, s *db.CoreStore, id string, due *string, attempts int) {
	t.Helper()
	exec(t, s, `INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at, attempts, next_attempt_at)
		VALUES (?, 'bot1', 'claude', 'http', '{}', ?, ?, ?)`, id, db.Now(), attempts, due)
}

func seedBotAndConversation(t *testing.T, s *db.CoreStore) {
	t.Helper()
	exec(t, s, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/tmp','P1','local',?)", db.Now())
	exec(t, s, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot1','p1','q','claude','tok',?)", db.Now())
	exec(t, s, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv1','bot1',?)", db.Now())
}

func queuedTurn(t *testing.T, s *db.CoreStore, id, due string, retries int) {
	t.Helper()
	exec(t, s, `INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, next_flush_at, flush_retries, created_at)
		VALUES (?, 'conv1', 'web', 'queued', 'pending', 'x', ?, ?, ?)`, id, due, retries, db.Now())
}

func snapshot(t *testing.T, s *db.CoreStore) map[string]any {
	t.Helper()
	raw, err := Snapshot(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil || v == nil {
		t.Fatalf("snapshot = %s (%v)", raw, err)
	}
	return v
}

func ids(t *testing.T, s *db.CoreStore) []string {
	t.Helper()
	rows, err := Pending(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.EntityID)
	}
	return out
}

func TestEveryDurableDeadlineShowsUpInOnePlace(t *testing.T) {
	s := seeded(t)
	seedBotAndConversation(t, s)
	assignment(t, s, "a-retry", "delivered", strp("2026-09-18T10:00:00Z"), nil, 1)
	assignment(t, s, "a-quota", "quota_blocked", nil, strp("2026-09-18T09:00:00Z"), 0)
	queuedTurn(t, s, "t-queued", "2026-09-18T08:00:00Z", 4)

	rows, err := Pending(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, r := range rows {
		kinds = append(kinds, r.Kind)
	}
	for _, want := range []string{"queue_retry", "assignment_retry", "quota_resume"} {
		if !slices.Contains(kinds, want) {
			t.Fatalf("kinds = %v, want %s listed", kinds, want)
		}
	}
	if len(rows) == 0 || rows[0].EntityID != "t-queued" {
		t.Fatalf("the earliest deadline must come first: %v", kinds)
	}
}

func TestClosedWorkIsNotPendingAnyMore(t *testing.T) {
	s := seeded(t)
	assignment(t, s, "done", "completed", strp("2026-09-18T10:00:00Z"), nil, 2)
	if got := ids(t, s); slices.Contains(got, "done") {
		t.Fatalf("completed work listed as pending: %v", got)
	}
}

func TestTheSummarySeparatesWaitingFromFailing(t *testing.T) {
	s := seeded(t)
	assignment(t, s, "fine", "delivered", strp("2099-01-01T00:00:00Z"), nil, 0)
	assignment(t, s, "stuck", "delivered", strp("2000-01-01T00:00:00Z"), nil, FailingAttempts+2)

	v := snapshot(t, s)
	if v["pending"] != float64(2) {
		t.Fatalf("pending = %v, want 2", v["pending"])
	}
	if v["overdue"] != float64(1) {
		t.Fatalf("overdue = %v, want 1: only the year-2000 row is due", v["overdue"])
	}
	if v["failing"] != float64(1) {
		t.Fatalf("failing = %v, want 1: only the row that tried many times", v["failing"])
	}
	byKind := v["by_kind"].(map[string]any)
	if byKind["assignment_retry"].(map[string]any)["pending"] != float64(2) {
		t.Fatalf("by_kind = %v", byKind)
	}
	if soon := v["soonest"].(map[string]any); soon["entity_id"] != "stuck" {
		t.Fatalf("soonest = %v, want stuck", soon)
	}
	items := v["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["entity_id"] != "stuck" {
		t.Fatalf("items = %v, want only stuck", items)
	}
	if got := items[0].(map[string]any)["last_error"]; got != "boom" {
		t.Fatalf("last_error = %v, want boom so the reason is visible", got)
	}
	if v["items_truncated"] != false {
		t.Fatalf("items_truncated = %v, want false", v["items_truncated"])
	}
}

func TestAnIdleDaemonReportsNothingPending(t *testing.T) {
	v := snapshot(t, seeded(t))
	if v["pending"] != float64(0) || v["failing"] != float64(0) {
		t.Fatalf("pending = %v failing = %v, want 0 0", v["pending"], v["failing"])
	}
	if v["soonest"] != nil {
		t.Fatalf("soonest = %v, want null", v["soonest"])
	}
	if items, ok := v["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("items = %v, want an empty array", v["items"])
	}
	if v["items_truncated"] != false {
		t.Fatalf("items_truncated = %v, want false", v["items_truncated"])
	}
}

func TestTheNumbersAreExactWellPastTheListingCap(t *testing.T) {
	s := seeded(t)
	n := PerKind + 17
	for i := range n {
		hookEvent(t, s, fmt.Sprintf("h%04d", i), strp("2000-01-01T00:00:00Z"), FailingAttempts)
	}
	v := snapshot(t, s)
	for _, k := range []string{"pending", "overdue", "failing"} {
		if v[k] != float64(n) {
			t.Fatalf("%s = %v, want the exact %d even past the listing cap", k, v[k], n)
		}
	}
	if v["by_kind"].(map[string]any)["hook_event"].(map[string]any)["pending"] != float64(n) {
		t.Fatalf("by_kind hook_event = %v", v["by_kind"])
	}
	if items := v["items"].([]any); len(items) != sample {
		t.Fatalf("items = %d, want the sample of %d", len(items), sample)
	}
	if v["items_truncated"] != true {
		t.Fatalf("items_truncated = %v, want true", v["items_truncated"])
	}
	if got := len(ids(t, s)); got != PerKind {
		t.Fatalf("listing = %d, want the cap %d", got, PerKind)
	}
}

func TestAPileOfUndatedWorkCannotHideTheSoonestDeadline(t *testing.T) {
	s := seeded(t)
	for i := range PerKind + 5 {
		hookEvent(t, s, fmt.Sprintf("n%04d", i), nil, 0)
	}
	hookEvent(t, s, "dated", strp("2030-01-01T00:00:00Z"), 0)

	soon, err := Soonest(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if soon == nil || soon.EntityID != "dated" {
		t.Fatalf("soonest = %+v, want the dated row even behind a pile of undated work", soon)
	}
	v := snapshot(t, s)
	if v["soonest"].(map[string]any)["entity_id"] != "dated" {
		t.Fatalf("snapshot soonest = %v", v["soonest"])
	}
	if v["pending"] != float64(PerKind+6) {
		t.Fatalf("pending = %v, want %d: undated work counts too", v["pending"], PerKind+6)
	}
}

func openShadowAt(t *testing.T, live, path string) (*db.CoreStore, func()) {
	t.Helper()
	conn, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	s, err := db.NewCoreStore(conn)
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	return s, func() { _ = conn.Close() }
}

func TestDueActionsSurviveARestartBecauseTheyNeverLivedInTheProcess(t *testing.T) {
	live, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(live))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	s1, close1 := openShadowAt(t, live, path)
	seedBotAndConversation(t, s1)
	assignment(t, s1, "a-retry", "delivered", strp("2099-01-01T00:00:00Z"), nil, 1)
	assignment(t, s1, "a-quota", "quota_blocked", nil, strp("2099-01-01T00:00:00Z"), 0)
	before := ids(t, s1)
	close1()
	if len(before) != 2 {
		t.Fatalf("before the restart pending = %v, want 2", before)
	}

	s2, close2 := openShadowAt(t, live, path)
	defer close2()
	if after := ids(t, s2); !slices.Equal(after, before) {
		t.Fatalf("after restart pending = %v, want the same batch %v with no duplicates", after, before)
	}
}

func TestAnUntriedRemoteBotDirPurgeRowIsNotADueActionButAFailedOneIs(t *testing.T) {
	s := seeded(t)
	exec(t, s, "INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at) VALUES ('botU','zz-due-remote',NULL,0,NULL,NULL,?)", db.Now())
	exec(t, s, "INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at) VALUES ('botF','zz-due-remote',NULL,2,'boom',NULL,?)", db.Now())
	listed := ids(t, s)
	if !slices.Contains(listed, "botF@zz-due-remote") {
		t.Fatalf("a failed purge must be listed: %v", listed)
	}
	for _, id := range listed {
		if len(id) >= 4 && id[:4] == "botU" {
			t.Fatalf("an untried purge must not be listed: %v", listed)
		}
	}
}
