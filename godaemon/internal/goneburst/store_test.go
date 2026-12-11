package goneburst

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const storeSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','m4p','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('top','p','top','claude','h1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('kid','p','kid','claude','h2','t','child');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('del','p','del','claude','h3','t','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-top','top','exited','idle','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-kid','kid','exited','idle','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-del','del','exited','idle','t');`

func newStore(t *testing.T) (Store, *[]string) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, storeSeed)
	var emitted []string
	return Store{DB: store, Emit: func(_ context.Context, kind string, p map[string]any) {
		emitted = append(emitted, kind+":"+p["ops_alert"].(string))
	}}, &emitted
}

func (s Store) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if err := s.DB.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWhoIsOnlyALiveTopLevelBotWithItsProjectHost(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if w, ok := s.Who(ctx, "r-top"); !ok || w != (Who{BotID: "top", Name: "top", Host: "m4p"}) {
		t.Fatalf("%+v %v", w, ok)
	}
	for _, r := range []string{"r-kid", "r-del", "r-none"} {
		if _, ok := s.Who(ctx, r); ok {
			t.Fatalf("%s 不算", r)
		}
	}
}

func TestSpansReadTheOpenWindowAndClosedOnesCutAtTheirCloseTime(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.exec(t, "INSERT INTO herdr_maintenance (id, opened_at, until, opened_by, reason) VALUES (1,'2026-12-11T05:00:00.000Z','2026-12-11T05:30:00.000Z','patrol','test')")
	for kind, body := range map[string]map[string]any{
		"herdr_maintenance_end":     {"opened_at": "2026-12-11T04:00:00.000Z", "until": "2026-12-11T04:30:00.000Z"},
		"herdr_maintenance_expired": {"opened_at": "2026-12-11T03:00:00.000Z", "until": "2026-12-11T03:10:00.000Z"},
		"unrelated":                 {"opened_at": "x", "until": "y"},
	} {
		if _, err := supervisorinbox.AddNote(ctx, s.DB, kind, body); err != nil {
			t.Fatal(err)
		}
	}
	spans, ok := s.Spans(ctx, "2000-01-01T00:00:00.000Z")
	if !ok || len(spans) != 3 || spans[0] != (Span{From: "2026-12-11T05:00:00.000Z", To: "2026-12-11T05:30:00.000Z"}) {
		t.Fatalf("%v %v", spans, ok)
	}
	for _, sp := range spans[1:] {
		if CmpTS(sp.To, sp.From) <= 0 {
			t.Fatalf("關窗：結束取 until 與關窗時間較早者：%v", sp)
		}
	}
	if spans, _ := s.Spans(ctx, "2999-01-01T00:00:00.000Z"); len(spans) != 1 {
		t.Fatalf("since 之前關的 note 不讀：%v", spans)
	}
}

func TestPushQueuesOneOpsAlertPerWaveAndEmitsOnlyWhenNew(t *testing.T) {
	s, emitted := newStore(t)
	ctx := context.Background()
	wave := []Gone{{BotID: "a", Name: "a", RunID: "ra", At: "t1"}, {BotID: "b", Name: "b", RunID: "rb", At: "t2"}, {BotID: "c", Name: "c", RunID: "rc", At: "t3"}}
	for range 2 {
		if err := s.Push(ctx, "m4p", wave); err != nil {
			t.Fatal(err)
		}
	}
	if len(*emitted) != 1 || (*emitted)[0] != "supervisor_changed:ops_alert:daemon:agents_gone_burst:m4p:ra" {
		t.Fatalf("同一波只發一次：%v", *emitted)
	}
	var payloads []string
	if err := s.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT payload_json FROM supervisor_inbox WHERE kind = 'ops_alert'")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			payloads = append(payloads, p)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 1 {
		t.Fatal(payloads)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(payloads[0]), &p); err != nil {
		t.Fatal(err)
	}
	if p["reason"] != "agents_gone_burst" || p["count"] != float64(3) || p["window_secs"] != float64(30) || p["first_gone_at"] != "t1" || p["last_gone_at"] != "t3" {
		t.Fatal(p)
	}
}

func TestAgeIsZeroForFutureOrUnparsedTimestamps(t *testing.T) {
	now := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	age := AgeFrom(func() time.Time { return now })
	if age("2026-12-11T05:59:30.000Z") != 30*time.Second || age("2026-12-11T06:00:10.000Z") != 0 || age("bad") != 0 {
		t.Fatal(age("2026-12-11T05:59:30.000Z"))
	}
}

func TestAClosedWindowEndsAtItsCloseTimeWhenThatIsBeforeItsUntil(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	id, err := supervisorinbox.AddNote(ctx, s.DB, "herdr_maintenance_end", map[string]any{"opened_at": "2026-12-11T04:00:00.000Z", "until": "2026-12-11T05:00:00.000Z"})
	if err != nil {
		t.Fatal(err)
	}
	s.exec(t, "UPDATE supervisor_notes SET created_at='2026-12-11T04:10:00.000Z' WHERE id=?", id)
	spans, ok := s.Spans(ctx, "2026-12-11T00:00:00.000Z")
	if !ok || len(spans) != 1 || spans[0] != (Span{From: "2026-12-11T04:00:00.000Z", To: "2026-12-11T04:10:00.000Z"}) {
		t.Fatalf("提早關的窗口結束在關窗時間：%v", spans)
	}
}
