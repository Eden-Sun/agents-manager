package pickapi

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

func seedRelays(t *testing.T, store *db.CoreStore, base time.Time) {
	t.Helper()
	at := func(d time.Duration) string { return base.Add(d).Format(outcomeLayout) }
	stmts := []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/tmp/p1','p1','local',?)", []any{at(0)}},
		{"INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES ('b-sender','p1','sender','claude','[]',0,1,'tok','user',?)", []any{at(0)}},
		{"INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES ('b-w1','p1','w1','claude','[]',0,1,'tok','user',?)", []any{at(0)}},
		{"INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES ('b-w2','p1','w2','claude','[]',0,1,'tok','user',?)", []any{at(0)}},
		{"INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES ('r-w1','b-w1','running','idle','ws-1','pane-w1','agent','test',?)", []any{at(0)}},
		{"INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES ('r-w2','b-w2','running','idle','ws-2','pane-w2','agent','test',?)", []any{at(0)}},
		{"INSERT INTO conversations(id,bot_id,created_at) VALUES('c-w1','b-w1',?)", []any{at(0)}},
		{"INSERT INTO conversations(id,bot_id,created_at) VALUES('c-w2','b-w2',?)", []any{at(0)}},
		{"INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,delivered_at,created_at) VALUES('t1','c-w1','r-w1','web','completed','ok',?,?)", []any{at(12 * time.Second), at(10 * time.Second)}},
		{"INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,delivered_at,created_at) VALUES('t2','c-w2','r-w2','web','in_flight','unknown',?,?)", []any{at(22 * time.Second), at(20 * time.Second)}},
		{"INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,cluster,to_turn_id) VALUES('rq-1','b-sender','b-w1','c-1','p','[]','delivered',?,'auto:cheap','t1')", []any{at(10 * time.Second)}},
		{"INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,cluster,to_turn_id) VALUES('rq-2','b-sender','b-w2','c-2','p','[]','delivered',?,'auto:cheap','t2')", []any{at(20 * time.Second)}},
		{"INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,cluster) VALUES('rq-3','b-sender','b-w1','c-3','p','[]','pending',?,'auto:standard')", []any{at(50 * time.Second)}},
	}
	err := store.Write(context.Background(), func(q db.CoreConn) error {
		for _, s := range stmts {
			if _, err := q.ExecContext(context.Background(), s.sql, s.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestShadowRowsNameTheRelayRequestTheyWentToOncePerRequest(t *testing.T) {
	r := newRig(t)
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	seedRelays(t, r.d.Store, base)
	old := `{"id":1,"at":"2026-12-29T10:16:40Z","project_id":"p1","target":"bot:auto:cheap","actual_bot_id":"b-w1","rule_bot_id":"b-w1","candidates":[]}` + "\n"
	if err := os.WriteFile(r.d.Log.Path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	at := func(d time.Duration) string { return base.Add(d).UTC().Format(time.RFC3339) }
	for _, row := range []pickrules.Row{
		{At: at(0), ProjectID: "p1", FromBot: "b-sender", Target: "bot:auto:cheap", Actual: "b-w1", Choice: "b-w1"},
		{At: at(time.Second), ProjectID: "p1", FromBot: "b-sender", Target: "bot:auto:cheap", Actual: "b-w2", Choice: "b-w2"},
		{At: at(40 * time.Second), ProjectID: "p1", FromBot: "b-sender", Target: "bot:auto:cheap", Actual: "b-w1", Choice: "b-w1"},
		{At: at(500 * time.Second), ProjectID: "p1", FromBot: "b-sender", Target: "bot:auto:cheap", Actual: "b-w1", Choice: "b-w1"},
		{At: at(0), ProjectID: "p1", FromBot: "b-sender", Target: "for:x", Actual: "b-w1"},
	} {
		if err := r.d.Log.Append(row); err != nil {
			t.Fatal(err)
		}
	}
	code, out := r.call(shadow, http.MethodGet, "/x", "", "")
	if code != http.StatusOK {
		t.Fatal(code, out)
	}
	byKey := map[string]map[string]any{}
	for _, raw := range out["rows"].([]any) {
		row := raw.(map[string]any)
		byKey[row["at"].(string)+"|"+row["target"].(string)] = row
	}
	first := byKey[at(0)+"|bot:auto:cheap"]
	if first["request_id"] != "rq-1" || first["final_bot_id"] != "b-w1" || first["start_delay_secs"] != 2.0 ||
		first["request_state"] != "delivered" || first["turn_status"] != "completed" || first["turn_delivery"] != "ok" {
		t.Fatalf("%+v", first)
	}
	second := byKey[at(time.Second)+"|bot:auto:cheap"]
	if second["request_id"] != "rq-2" || second["final_bot_id"] != "b-w2" || second["turn_status"] != "in_flight" || second["turn_delivery"] != "unknown" {
		t.Fatalf("%+v", second)
	}
	if _, ok := second["start_delay_secs"]; ok {
		t.Fatalf("an unknown delivery must not give a start delay: %+v", second)
	}
	for _, key := range []string{
		at(40*time.Second) + "|bot:auto:cheap",
		at(500*time.Second) + "|bot:auto:cheap",
		at(0) + "|for:x",
		"2026-12-29T10:16:40Z|bot:auto:cheap",
	} {
		row := byKey[key]
		if _, ok := row["request_id"]; ok {
			t.Fatalf("%s matched a request it should not have: %+v", key, row)
		}
		if _, ok := row["final_bot_id"]; ok {
			t.Fatalf("%s carries outcome fields: %+v", key, row)
		}
	}
	if _, ok := byKey["2026-12-29T10:16:40Z|bot:auto:cheap"]["from_bot_id"]; ok {
		t.Fatal("an old row must still load without from_bot_id")
	}
}
