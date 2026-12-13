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
