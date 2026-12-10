package events

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func rustSource(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(raw)), " ")
}

func TestStoreSQLMatchesTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	events := rustSource(t, "../../../../daemon/src/runners/events.rs")
	for name, sql := range map[string]string{"sqlSetAgentStatus": sqlSetAgentStatus, "sqlClearWorkspaceBinding": sqlClearWorkspaceBinding} {
		if !strings.Contains(events, `sqlx::query("`+sql+`")`) {
			t.Errorf("runners/events.rs no longer runs %s: %s", name, sql)
		}
	}
	if !strings.Contains(events, `Ok(Some(b)) if b.managed_by == "`+managedByChild+`"`) {
		t.Error("runners/events.rs no longer tells a child by managed_by")
	}
	base := rustSource(t, "../../../../crates/am-base/src/db.rs")
	tail := strings.TrimPrefix(sqlLiveBotsOnHost, "SELECT b.id ")
	if tail == sqlLiveBotsOnHost || !strings.Contains(base, `"SELECT b.* `+tail+`"`) {
		t.Errorf("am-base db.rs live_bots_on_host drifted from: %s", sqlLiveBotsOnHost)
	}
}

const storeSeed = `
INSERT INTO projects(id,path,label,host,workspace_id,created_at) VALUES('p1','/p1','p1','local','ws-1','t');
INSERT INTO projects(id,path,label,host,workspace_id,handed_off_to,created_at) VALUES('p2','/p2','p2','local','ws-1','m4p','t');
INSERT INTO projects(id,path,label,host,workspace_id,created_at) VALUES('p3','/p3','p3','far','ws-1','t');
INSERT INTO projects(id,path,label,host,deleted_at,created_at) VALUES('p4','/p4','p4','local','t','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-late','p1','late','grok','k1','2026-01-02');
INSERT INTO bots(id,project_id,name,kind,hook_token,managed_by,created_at) VALUES('b-child','p1','child','claude','k2','child','2026-01-01');
INSERT INTO bots(id,project_id,name,kind,hook_token,deleted_at,created_at) VALUES('b-gone','p1','gone','claude','k3','t','2026-01-01');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-far','p3','far','claude','k4','2026-01-01');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-dead-project','p4','dp','claude','k5','2026-01-01');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-handed','p2','handed','claude','k6','2026-01-03');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c1','b-late','t');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,herdr_session,started_at) VALUES('r1','b-late','running','idle','pane-1',NULL,'t');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at) VALUES('r-old','b-late','exited','idle','pane-1','t');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t1','c1','r1','web','in_flight','ok','t');
`

func TestStoreReadsAndWritesWhatTheStatusAndClosePathsNeed(t *testing.T) {
	t.Parallel()
	core, _ := testdb.ShadowStore(t, storeSeed)
	s := Store{S: core}
	ctx := context.Background()

	runs, err := s.ActiveRunsForPane(ctx, "local", "pane-1", "main", "main")
	if err != nil || len(runs) != 1 || runs[0].ID != "r1" {
		t.Fatalf("active runs for pane = %+v, %v", runs, err)
	}
	if err := s.SetAgentStatus(ctx, "r1", "working"); err != nil {
		t.Fatal(err)
	}
	run, err := s.RunByID(ctx, "r1")
	if err != nil || run == nil || run.AgentStatus != "working" {
		t.Fatalf("status write must be read back, got %+v, %v", run, err)
	}
	if missing, err := s.RunByID(ctx, "nope"); err != nil || missing != nil {
		t.Fatalf("a missing run is nil without an error, got %+v, %v", missing, err)
	}
	if active, err := s.ActiveRun(ctx, "b-late"); err != nil || active == nil || active.ID != "r1" {
		t.Fatalf("active run = %+v, %v", active, err)
	}
	if busy, err := s.InFlightTurn(ctx, "r1"); err != nil || !busy {
		t.Fatalf("r1 has a turn in flight, got %v, %v", busy, err)
	}
	if busy, err := s.InFlightTurn(ctx, "r-old"); err != nil || busy {
		t.Fatalf("r-old has no turn in flight, got %v, %v", busy, err)
	}

	for bot, want := range map[string]string{"b-late": "grok", "b-child": "claude", "nope": ""} {
		if kind, err := s.BotKind(ctx, bot); err != nil || kind != want {
			t.Errorf("kind of %s = %q, %v; want %q", bot, kind, err, want)
		}
	}
	for bot, want := range map[string]bool{"b-late": false, "b-child": true, "nope": false} {
		if child, err := s.BotIsChild(ctx, bot); err != nil || child != want {
			t.Errorf("%s child = %v, %v; want %v", bot, child, err, want)
		}
	}
	if to, err := s.BotHandedOffTo(ctx, "b-handed"); err != nil || to == nil || *to != "m4p" {
		t.Fatalf("handed off to = %v, %v", to, err)
	}
	if to, err := s.BotHandedOffTo(ctx, "b-late"); err != nil || to != nil {
		t.Fatalf("b-late is not handed off, got %v, %v", to, err)
	}

	ids, err := s.LiveBotsOnHost(ctx, "local")
	if err != nil || !reflect.DeepEqual(ids, []string{"b-child", "b-late", "b-handed"}) {
		t.Fatalf("live bots on local = %v, %v", ids, err)
	}

	if err := s.ClearWorkspaceBinding(ctx, "local", "ws-1"); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	err = core.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id, COALESCE(workspace_id,'') FROM projects ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ws string
			if err := rows.Scan(&id, &ws); err != nil {
				return err
			}
			got[id] = ws
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"p1": "", "p2": "ws-1", "p3": "ws-1", "p4": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("only the local project that was not handed off loses its workspace: got %v want %v", got, want)
	}
}
