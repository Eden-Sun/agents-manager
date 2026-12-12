//go:build unix

package main

import (
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func TestPR8ReplayLeavesPromoteIntentUntouched(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	src, _ := pr1Seed(t, c, repo, cfgDir)
	payload, err := serdejson.Marshal(map[string]any{
		"new_id": "promoted", "name": "promoted", "session_id": pr1SID, "project_id": "pr1proj",
		"source": src, "dest": filepath.Join(c.shadowRoot, "dest.jsonl"),
	})
	if err != nil {
		t.Fatal(err)
	}
	const id = "promote-replay"
	pr1Exec(t, c, `INSERT INTO intents (id,kind,subject_id,host,payload_json,status,created_at,updated_at,expires_at)
		VALUES (?,'promote','pr1child','local',?,'pending','2026-12-12T00:00:00Z','2026-12-12T00:00:00Z','2099-01-01T00:00:00Z')`, id, string(payload))
	snapshot := func() string {
		t.Helper()
		var row string
		err := c.conn.QueryRowContext(wireCtx, `SELECT json_array(kind, subject_id, host, payload_json, step, status, owner_boot, attempts, last_error, created_at, updated_at, expires_at) FROM intents WHERE id=?`, id).Scan(&row)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}

	c.rt.Mode = ports.ModeReplay
	before := snapshot()
	c.recoverPromoteIntents(wireCtx, "local")
	if after := snapshot(); after != before {
		t.Fatalf("replay changed intent: before %s, after %s", before, after)
	}
}
