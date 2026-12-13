package db_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	inStr := false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		default:
			if c == sep && depth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func extractSerdeAttrBodies(line string) []string {
	var out []string
	rest := line
	for {
		idx := strings.Index(rest, "serde(")
		if idx < 0 {
			break
		}
		start := idx + len("serde(")
		depth := 1
		inStr := false
		end := -1
		for i := start; i < len(rest); i++ {
			c := rest[i]
			if inStr {
				if c == '\\' && i+1 < len(rest) {
					i++
					continue
				}
				if c == '"' {
					inStr = false
				}
				continue
			}
			if c == '"' {
				inStr = true
			} else if c == '(' {
				depth++
			} else if c == ')' {
				depth--
				if depth == 0 {
					end = i
					break
				}
			}
		}
		if end < 0 {
			break
		}
		out = append(out, rest[start:end])
		rest = rest[end+1:]
	}
	return out
}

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
