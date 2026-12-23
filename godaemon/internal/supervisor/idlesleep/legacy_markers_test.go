package idlesleep

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func seedLegacyMarker(t *testing.T, s *db.CoreStore, bot string) {
	t.Helper()
	execSQL(t, s, "INSERT OR IGNORE INTO projects(id,path,label,host,created_at) VALUES ('p','/fixture','p','local','2000-01-01')")
	execSQL(t, s, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES (?,'p',?,'claude',?,'2000-01-01')", bot, bot, "tok-"+bot)
	execSQL(t, s, "INSERT INTO runs(id,bot_id,state,agent_status,started_at,native_session_id) VALUES (?,?,'running','idle','2000-01-02T00:00:00Z','native')", "r-"+bot, bot)
	execSQL(t, s, "INSERT INTO bot_sleeps(bot_id,idle_minutes,slept_at) VALUES (?,90,'2000-01-01T00:00:00Z')", bot)
	execSQL(t, s, `INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at) VALUES (?,?,'claude','http',?,'2000-01-02T00:00:00Z')`,
		"h-"+bot, bot, `{"run_id":"r-`+bot+`","payload":{"hook_event_name":"SessionStart","session_id":"native"}}`)
}

func sleepMarkers(t *testing.T, s *db.CoreStore) int {
	t.Helper()
	var n int
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COUNT(*) FROM bot_sleeps")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLegacySleepMarkersAreRetiredOncePerDatabase(t *testing.T) {
	s := shadowStore(t)
	ctx := context.Background()
	seedLegacyMarker(t, s, "old")
	if err := RetireLegacySleepMarkers(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := sleepMarkers(t, s); n != 0 {
		t.Fatalf("the first run must retire the legacy marker, %d left", n)
	}
	seedLegacyMarker(t, s, "later")
	if err := RetireLegacySleepMarkers(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := sleepMarkers(t, s); n != 1 {
		t.Fatalf("later boots must not run the legacy cleanup again, %d markers left", n)
	}
}
