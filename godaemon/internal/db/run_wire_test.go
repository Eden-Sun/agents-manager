package db_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func TestWireRunJSONKeysAreTheExpectedSet(t *testing.T) {
	t.Parallel()
	want := []string{"adopted", "agent_name", "agent_status", "agent_status_since", "agent_title", "agy_send_now", "bot_id", "cli_version", "codex_instant_interrupt", "daemon_url_injected", "ended_at", "herdr_session", "id", "last_read_revision", "last_read_tail_hash", "launch_rev", "live_rev", "native_session_id", "pane_id", "resume_outcome", "resume_session_id", "runtime_effort", "runtime_fast", "runtime_identity", "runtime_model", "runtime_role_policy", "started_at", "state", "status_json", "status_line", "subagent_json", "tab_id", "terminal_id", "transcript_path", "turn_error", "update_notice", "workspace_id"}
	raw, err := serdejson.Marshal(db.WireRun(db.Run{}))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := serdejson.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(obj))
	for k := range obj {
		got = append(got, k)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("db.RunWire JSON keys: got=%v want=%v", got, want)
	}
}

func TestWireRunCopiesFieldsToSnakeCaseJSON(t *testing.T) {
	t.Parallel()
	model := "claude-sonnet"
	fast := int64(1)
	r := db.Run{
		ID:                "run-1",
		BotID:             "bot-1",
		State:             "running",
		AgentStatus:       "working",
		Adopted:           1,
		RuntimeModel:      &model,
		RuntimeFast:       &fast,
		DaemonURLInjected: 1,
		StartedAt:         "2026-12-08T00:00:00.000Z",
	}
	raw, err := serdejson.Marshal(db.WireRun(r))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := serdejson.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	if obj["id"] != "run-1" || obj["bot_id"] != "bot-1" || obj["runtime_model"] != "claude-sonnet" || fmt.Sprint(obj["adopted"]) != "1" || fmt.Sprint(obj["runtime_fast"]) != "1" {
		t.Fatalf("unexpected serialized fields: %+v", obj)
	}
	if obj["pane_id"] != nil {
		t.Fatalf("expected nil pane_id, got %v", obj["pane_id"])
	}
}
