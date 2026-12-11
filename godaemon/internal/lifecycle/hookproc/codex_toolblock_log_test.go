package hookproc

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexPreToolFailureIsLoggedFromStopAndLegacyNotify(t *testing.T) {
	const session, native = "session-guard", "turn-guard"
	rollout := `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_guard","internal_chat_message_metadata_passthrough":{"turn_id":"turn-guard"}}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call_output","output":"Command blocked by PreToolUse hook: PreToolUse hook failed. This hook is configured to block continuation on failure. Command: private-fixture-command","call_id":"call_guard","internal_chat_message_metadata_passthrough":{"turn_id":"turn-guard"}}}` + "\n"
	for _, legacy := range []bool{false, true} {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		e := codexOrderSetup(t, session, native)
		dir := t.TempDir()
		date := filepath.Join(dir, "codex", "sessions", "2026", "12", "02")
		if err := os.MkdirAll(date, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(date, "rollout-2026-12-02T02-35-17-"+session+".jsonl")
		if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
			t.Fatal(err)
		}
		e.host.dir = dir
		e.sql("UPDATE runs SET transcript_path=? WHERE id='rx'", path)
		payload := `{"hook_event_name":"Stop","session_id":"` + session + `","turn_id":"` + native + `","last_assistant_message":"done","transcript_path":"` + path + `"}`
		if legacy {
			payload = `{"type":"agent-turn-complete","thread-id":"` + session + `","turn-id":"` + native + `","last-assistant-message":"done"}`
		}
		e.sendAt("x", "codex", payload, e.ago(-time.Second))
		slog.SetDefault(prev)
		contents := buf.String()
		lines := 0
		for _, l := range strings.Split(contents, "\n") {
			if strings.Contains(l, "codex PreToolUse hook blocked a tool") {
				lines++
				if !strings.Contains(l, "exec_command") || !strings.Contains(l, "call_guard") || !strings.Contains(l, "hook_failed") || !strings.Contains(l, session) {
					t.Fatal(legacy, l)
				}
			}
		}
		if lines != 1 || strings.Contains(contents, "private-fixture-command") {
			t.Fatal(legacy, lines, contents)
		}
	}
}
