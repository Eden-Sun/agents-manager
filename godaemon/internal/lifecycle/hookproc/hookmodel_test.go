package hookproc

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type recordingHost struct {
	fakeHost
	adopted *[]any
}

func (h recordingHost) AdoptStatuslineModel(_ context.Context, _ db.Run, payload any) {
	*h.adopted = append(*h.adopted, payload)
}

func TestClaudeToolHookModelAndWindowLandOnTheRun(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var adopted []any
	e.p.Host = recordingHost{fakeHost: *e.host, adopted: &adopted}
	e.send("c", "claude", `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Bash","model":"claude-opus-5-5","context_window":{"context_window_size":1000000}}`)
	if len(adopted) != 1 {
		t.Fatalf("the tool hook model was adopted %d times, log %v", len(adopted), e.log.all())
	}
	if got := e.one("SELECT status_json FROM runs WHERE id='rc'"); got != `{"context_window":{"context_window_size":1000000}}` {
		t.Fatalf("window size stored on the run, got %s", got)
	}
	e.send("c", "claude", `{"hook_event_name":"PermissionRequest","session_id":"s1","tool_name":"Bash","agent_id":"sub","model":"claude-sonnet-5-5","context_window":{"context_window_size":200000}}`)
	if len(adopted) != 1 {
		t.Fatalf("a sub-agent hook must not adopt, got %d", len(adopted))
	}
	if got := e.one("SELECT status_json FROM runs WHERE id='rc'"); got != `{"context_window":{"context_window_size":1000000}}` {
		t.Fatalf("a sub-agent hook must not change the stored window, got %s", got)
	}
	e.send("c", "claude", `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Bash"}`)
	if len(adopted) != 1 {
		t.Fatalf("a legacy hook without model fields adopts nothing, got %d", len(adopted))
	}
	if got := e.one("SELECT status_json FROM runs WHERE id='rc'"); got != `{"context_window":{"context_window_size":1000000}}` {
		t.Fatalf("a legacy hook keeps the stored window, got %s", got)
	}
}

func TestClaudeSessionStartAndRestoredWindowAreNotRead(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var adopted []any
	e.p.Host = recordingHost{fakeHost: *e.host, adopted: &adopted}
	e.send("c", "claude", `{"hook_event_name":"SessionStart","session_id":"s1","source":"startup","model":"claude-opus-5","context_window":{"context_window_size":1000000}}`)
	if len(adopted) != 0 {
		t.Fatalf("a SessionStart hook must not adopt, got %v", len(adopted))
	}
	if got := e.one("SELECT COALESCE(status_json, '') FROM runs WHERE id='rc'"); got != "" {
		t.Fatalf("a SessionStart hook must not store a window, got %s", got)
	}
	e.sql(`UPDATE runs SET status_json = '{"_agm_resumed_context":"s0","context_window":{"context_window_size":200000}}' WHERE id = 'ro'`)
	e.send("o", "claude", `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":""},"model":"claude-opus-5","context_window":{"context_window_size":1000000}}`)
	if got := e.one("SELECT json_extract(status_json, '$.context_window.context_window_size') FROM runs WHERE id = 'ro'"); got != "200000" {
		t.Fatalf("a restored status is left to the statusLine's own invalidation, got %s", got)
	}
}
