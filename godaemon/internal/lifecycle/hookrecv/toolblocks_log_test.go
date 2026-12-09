package hookrecv

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestCodexPreToolUseBlockIsLoggedOnceWithoutThePayloadCommand(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	tail := `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_guard","internal_chat_message_metadata_passthrough":{"turn_id":"turn-guard"}}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call_output","output":"Command blocked by PreToolUse hook: PreToolUse hook failed. This hook is configured to block continuation on failure. Command: private-fixture-command","call_id":"call_guard","internal_chat_message_metadata_passthrough":{"turn_id":"turn-guard"}}}` + "\n"
	LogToolBlocks(tail, "turn-guard", "bot", "c")
	contents := buf.String()
	lines := 0
	for _, l := range strings.Split(contents, "\n") {
		if strings.Contains(l, "codex PreToolUse hook blocked a tool") {
			lines++
			if !strings.Contains(l, "exec_command") || !strings.Contains(l, "call_guard") || !strings.Contains(l, "hook_failed") {
				t.Fatal(l)
			}
		}
	}
	if lines != 1 || strings.Contains(contents, "private-fixture-command") {
		t.Fatal(lines, contents)
	}
}
