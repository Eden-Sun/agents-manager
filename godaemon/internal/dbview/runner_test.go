package dbview

import (
	"database/sql"
	"encoding/json"
	"testing"
)

func TestRunnerValueDropsTheForkRunKey(t *testing.T) {
	raw := sql.NullString{Valid: true, String: `{"bot_name":"cx","fork_run_id":"r1","kind":"codex"}`}
	got, ok := RunnerValue(raw).(json.RawMessage)
	if !ok || string(got) != `{"bot_name":"cx","kind":"codex"}` {
		t.Fatalf("RunnerValue = %#v", RunnerValue(raw))
	}
}
