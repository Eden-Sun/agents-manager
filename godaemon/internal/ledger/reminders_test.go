package ledger

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var t0 = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func due(t *testing.T, s *db.CoreStore, at time.Time) []Reminder {
	t.Helper()
	var out []Reminder
	if err := s.Read(func(q db.CoreConn) (err error) {
		out, err = DueReminders(context.Background(), q, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func theOnly(t *testing.T, s *db.CoreStore, at time.Time) Reminder {
	t.Helper()
	got := due(t, s, at)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	return got[0]
}

func mark(t *testing.T, s *db.CoreStore, r Reminder) bool {
	t.Helper()
	ok, err := MarkReminded(context.Background(), s, r)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestRemindersBackOffThenEscalateOnceAndStartOverOnProgress(t *testing.T) {
	s := managed(t)
	item := commit(t, s, "p1", NewItem{Title: "孤兒"})
	sentAt := func() {
		exec(t, s, "UPDATE ledger_items SET last_reminded_at='2030-01-01T00:00:00.000Z' WHERE id=?", item.ID)
	}
	first := theOnly(t, s, t0)
	if first.Count != 1 || first.Escalate || first.Stage != "orphaned" || first.ItemID != item.ID || first.Version != 1 {
		t.Fatalf("%+v", first)
	}
	if !mark(t, s, first) {
		t.Fatal("mark")
	}
	sentAt()
	for i, wait := range []int{30 * 60, 2 * 3600, 6 * 3600, 6 * 3600} {
		sent := int64(i + 1)
		if got := due(t, s, t0.Add(time.Duration(wait)*time.Second-time.Millisecond)); len(got) != 0 {
			t.Fatalf("after reminder %d it is still too early: %+v", sent, got)
		}
		r := theOnly(t, s, t0.Add(time.Duration(wait)*time.Second))
		if r.Count != sent+1 || r.Escalate {
			t.Fatalf("reminder %d: %+v", sent+1, r)
		}
		if !mark(t, s, r) {
			t.Fatal("mark")
		}
		sentAt()
	}
	up := theOnly(t, s, t0.Add(6*time.Hour))
	if up.Count != 6 || !up.Escalate {
		t.Fatalf("after five reminders the sixth goes up: %+v", up)
	}
	if !mark(t, s, up) {
		t.Fatal("mark")
	}
	if got := due(t, s, t0.Add(1000*time.Hour)); len(got) != 0 {
		t.Fatalf("escalated once, then silent until the item moves: %+v", got)
	}
	exec(t, s, "UPDATE ledger_items SET due_at='2030-01-01T00:00:00Z' WHERE id=?", item.ID)
	if r := theOnly(t, s, t0); r.Stage != "due" || r.Count != 1 || r.Escalate {
		t.Fatalf("another stage counts from one: %+v", r)
	}
	exec(t, s, "UPDATE ledger_items SET due_at=NULL, version=version+1 WHERE id=?", item.ID)
	if r := theOnly(t, s, t0); r.Stage != "orphaned" || r.Count != 1 || r.Escalate || r.Version != 2 {
		t.Fatalf("another version counts from one: %+v", r)
	}
}

func TestAReminderThatCouldNotBeSentIsNotCounted(t *testing.T) {
	s := managed(t)
	commit(t, s, "p1", NewItem{Title: "孤兒"})
	state := func() string {
		return strings.Join(column(t, s, "SELECT COALESCE(last_reminded_version,'-')||'/'||COALESCE(last_reminded_stage,'-')||'/'||COALESCE(last_reminded_at,'-')||'/'||last_reminded_count FROM ledger_items"), "")
	}
	untouched := state()
	r := theOnly(t, s, t0)
	if !mark(t, s, r) || mark(t, s, r) {
		t.Fatal("one scan result is marked once")
	}
	if err := UnmarkReminded(context.Background(), s, r); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != untouched {
		t.Fatalf("%s, was %s", got, untouched)
	}
	if r = theOnly(t, s, t0); r.Count != 1 {
		t.Fatalf("%+v", r)
	}
	mark(t, s, r)
	exec(t, s, "UPDATE ledger_items SET last_reminded_at='2030-01-01T00:00:00.000Z'")
	once := state()
	second := theOnly(t, s, t0.Add(time.Hour))
	mark(t, s, second)
	if err := UnmarkReminded(context.Background(), s, second); err != nil || state() != once {
		t.Fatalf("back to one reminder, not to none: %s %v", state(), err)
	}
	mark(t, s, second)
	exec(t, s, "UPDATE ledger_items SET version=version+1")
	if mark(t, s, second) {
		t.Fatal("the item moved after the scan")
	}
	marked := state()
	if err := UnmarkReminded(context.Background(), s, second); err != nil || state() != marked {
		t.Fatalf("a moved item is left alone: %s %v", state(), err)
	}
}

func column(t *testing.T, s *db.CoreStore, query string) (out []string) {
	t.Helper()
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v sql.NullString
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = append(out, v.String)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWhichItemsAreWorthAReminder(t *testing.T) {
	s, ctx := managed(t), context.Background()
	exec(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('c3','b3','t')")
	if _, err := IngestUserMessage(ctx, s, "p1", "b1", "m1", str("t1"), "未分流"); err != nil {
		t.Fatal(err)
	}
	stage := func(at time.Time) string {
		got := due(t, s, at)
		if len(got) == 0 {
			return ""
		}
		return theOnly(t, s, at).Stage
	}
	exec(t, s, "UPDATE ledger_items SET created_at='2030-01-01T00:00:00.000Z', due_at='2029-01-01T00:00:00Z', owner_bot_id=NULL")
	if got := stage(t0.Add(time.Hour)); got != "" {
		t.Fatalf("the turn that brought it is still running: %q", got)
	}
	for status, want := range map[string]string{"completed": "untriaged", "completed_fallback": "untriaged", "failed": "untriaged", "queued": "", "in_flight": ""} {
		exec(t, s, "INSERT INTO turns (id,conversation_id,origin,status,created_at) VALUES ('t-'||?1,'c3','web',?1,'t')", status)
		exec(t, s, "UPDATE ledger_items SET source_turn_id='t-'||?", status)
		if got := stage(t0.Add(10 * time.Minute)); got != want {
			t.Errorf("turn %s: %q want %q", status, got, want)
		}
	}
	exec(t, s, "UPDATE ledger_items SET source_turn_id=NULL")
	if got := stage(t0.Add(10*time.Minute - time.Second)); got != "" {
		t.Errorf("younger than ten minutes: %q", got)
	}
	if got := stage(t0.Add(10 * time.Minute)); got != "untriaged" {
		t.Errorf("ten minutes: %q", got)
	}
	for _, c := range []struct{ set, want string }{
		{"status='following', owner_bot_id='b1', due_at=NULL", ""},
		{"status='following', owner_bot_id='b1', due_at='2030-01-01T00:00:00.001Z'", ""},
		{"status='following', owner_bot_id='b1', due_at='2030-01-01T08:00:00+08:00'", "due"},
		{"status='clarifying', owner_bot_id=NULL, due_at='2030-01-01T00:00:00Z'", "due"},
		{"status='clarifying', owner_bot_id=NULL, due_at='someday'", "orphaned"},
		{"status='following', owner_bot_id='b1', due_at='someday'", ""},
		{"status='answered', owner_bot_id=NULL, due_at='2000-01-01T00:00:00Z'", ""},
		{"status='done', owner_bot_id=NULL, due_at='2000-01-01T00:00:00Z'", ""},
	} {
		exec(t, s, "UPDATE ledger_items SET "+c.set)
		if got := stage(t0); got != c.want {
			t.Errorf("%s: %q want %q", c.set, got, c.want)
		}
	}
}

func TestTheStartupDigestListsWhatThisBotMustHandle(t *testing.T) {
	s, ctx := managed(t), context.Background()
	digest := func() *string {
		t.Helper()
		var out *string
		if err := s.Read(func(q db.CoreConn) (err error) {
			out, err = StartupDigestFor(ctx, q, "p1", "b1")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := digest(); got != nil {
		t.Fatal(*got)
	}
	commit(t, s, "p1", NewItem{Title: "孤兒\n第二行"})
	commit(t, s, "p1", NewItem{Title: "自己的", OwnerBotID: str("b1")})
	commit(t, s, "p1", NewItem{Title: "副手的", OwnerBotID: str("b3")})
	want := "\n\n## 目前待你處理的帳本項目\n- L1｜孤兒 第二行｜待跟進，待認領｜v1\n- L2｜自己的｜待跟進｜v1\n" +
		"用 `agm ledger claim|update … --expect-version <v>` 處理；版本可能已變，動手前先 `agm ledger list`。"
	if got := digest(); got == nil || *got != want || *digest() != *got {
		t.Fatalf("%v", *got)
	}
	for range StartupDigestLimit {
		commit(t, s, "p1", NewItem{Title: "多的"})
	}
	if got := *digest(); strings.Count(got, "\n- L") != 8 || !strings.Contains(got, "\n…另 2 件，用 `agm ledger list` 看全部\n") {
		t.Fatal(got)
	}
}
