package hookproc

import (
	"slices"
	"testing"
)

const (
	hookPostToolUseWithRuntime = `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":""},"model":"claude-opus-5","context_window":{"context_window_size":1000000}}`
	hookStopWithRuntime        = `{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","stop_hook_active":false,"last_assistant_message":"ok","model":{"id":"claude-sonnet-5-5","display_name":"Sonnet 5.5"},"context_window":{"context_window_size":200000}}`
	hookPostToolUseLegacy      = `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":""}}`
	hookStopLegacy             = `{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","stop_hook_active":false,"last_assistant_message":"ok"}`
	hookSubagentToolUse        = `{"hook_event_name":"PostToolUse","session_id":"s1","agent_id":"a1","agent_type":"Explore","tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":""},"model":"claude-haiku-4-5","context_window":{"context_window_size":200000}}`
)

func TestClaudeToolAndStopHooksCarryTheModelAndWindowSize(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql(`UPDATE runs SET status_json = '{"context_window":{"context_window_size":200000,"total_input_tokens":5000},"session_id":"s1"}' WHERE id = 'rc'`)
	e.send("c", "claude", hookPostToolUseWithRuntime)
	if got := e.host.adopted.all(); !slices.Equal(got, []string{"rc claude-opus-5"}) {
		t.Fatalf("a string model is handed to the model adoption, got %v", got)
	}
	if got := e.one("SELECT status_json FROM runs WHERE id = 'rc'"); got != `{"context_window":{"context_window_size":1000000,"total_input_tokens":5000},"session_id":"s1"}` {
		t.Fatalf("the window size is replaced and the rest kept, got %s", got)
	}
	if e.count("status c") != 1 {
		t.Fatal("one bot_status for the new size", e.log.all())
	}
	e.send("c", "claude", hookPostToolUseWithRuntime)
	if e.count("status c") != 1 {
		t.Fatal("the same size writes nothing", e.log.all())
	}
	e.send("c", "claude", hookStopWithRuntime)
	if got := e.host.adopted.all(); len(got) != 3 || got[2] != "rc map[display_name:Sonnet 5.5 id:claude-sonnet-5-5]" {
		t.Fatalf("the Stop hook's object model is handed over too, got %v", got)
	}
	if got := e.one("SELECT json_extract(status_json, '$.context_window.context_window_size') FROM runs WHERE id = 'rc'"); got != "200000" {
		t.Fatalf("the Stop hook's size, got %s", got)
	}
}

func TestAHookWithoutTheNewFieldsKeepsTheCurrentSources(t *testing.T) {
	t.Parallel()
	e := setup(t)
	before := `{"context_window":{"context_window_size":200000},"session_id":"s1"}`
	e.sql(`UPDATE runs SET status_json = ? WHERE id = 'rc'`, before)
	e.send("c", "claude", hookPostToolUseLegacy)
	e.send("c", "claude", hookStopLegacy)
	if got := e.host.adopted.all(); len(got) != 0 {
		t.Fatalf("no model field, no adoption, got %v", got)
	}
	if got := e.one("SELECT status_json FROM runs WHERE id = 'rc'"); got != before {
		t.Fatalf("status_json untouched, got %s", got)
	}
	if e.log.has("status c") {
		t.Fatal("nothing changed, nothing emitted", e.log.all())
	}
}

func TestASubagentsHookNeverSetsTheMainSessionsModel(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", hookSubagentToolUse)
	if got := e.host.adopted.all(); len(got) != 0 {
		t.Fatalf("a subagent's model is not the session's, got %v", got)
	}
	if got := e.one("SELECT COALESCE(status_json, '') FROM runs WHERE id = 'rc'"); got != "" {
		t.Fatalf("status_json untouched, got %s", got)
	}
}

func TestTheHookWindowSizeStartsAnEmptyStatusAndSparesARestoredOne(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", hookPostToolUseWithRuntime)
	if got := e.one("SELECT status_json FROM runs WHERE id = 'rc'"); got != `{"context_window":{"context_window_size":1000000}}` {
		t.Fatalf("got %s", got)
	}
	e.sql(`UPDATE runs SET status_json = '{"_agm_resumed_context":"s0","context_window":{"context_window_size":200000}}' WHERE id = 'ro'`)
	e.send("o", "claude", hookPostToolUseWithRuntime)
	if got := e.one("SELECT json_extract(status_json, '$.context_window.context_window_size') FROM runs WHERE id = 'ro'"); got != "200000" {
		t.Fatalf("a restored status is left to the statusLine's own invalidation, got %s", got)
	}
}

func TestOtherProvidersAndOtherClaudeHooksAreNotRead(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", `{"hook_event_name":"SessionStart","session_id":"s1","source":"startup","model":"claude-opus-5","context_window":{"context_window_size":1000000}}`)
	e.send("k", "grok", `{"hook_event_name":"PreToolUse","session_id":"s1","model":"grok-5","context_window":{"context_window_size":1000000}}`)
	if got := e.host.adopted.all(); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if got := e.one("SELECT COALESCE(json_extract(status_json, '$.context_window.context_window_size'), '') FROM runs WHERE id = 'rc'"); got != "" {
		t.Fatalf("got %s", got)
	}
}
