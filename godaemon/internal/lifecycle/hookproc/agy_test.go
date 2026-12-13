package hookproc

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
)

func agyStopPayload(extra map[string]any) map[string]any {
	p := map[string]any{
		"hookEventName": "Stop", "conversationId": "c-1", "modelName": "gemini-3.1-pro-low",
		"transcriptPath":    "/h/.gemini/antigravity-cli/brain/c-1/.system_generated/logs/transcript_full.jsonl",
		"workspacePaths":    []string{"/w"},
		"executionNum":      0,
		"terminationReason": "NO_TOOL_CALL",
		"fullyIdle":         true,
	}
	maps.Copy(p, extra)
	return p
}

func agyBody(t *testing.T, p map[string]any) hookrecv.HookBody {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return body(t, "g", "agy", string(raw))
}

func (e env) agyProcess(p map[string]any) {
	e.t.Helper()
	if err := e.p.Process(ctx, agyBody(e.t, p)); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) agyTurn(id, prompt string) {
	e.t.Helper()
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at)
VALUES (?,'cg','rg','web','in_flight','ok',?,?)`, id, prompt, e.ago(time.Minute))
}

func (e env) agyNative() string {
	return e.one("SELECT COALESCE(native_session_id,'') FROM runs WHERE id='rg'")
}

func agyFixtureAll(t *testing.T, name string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var all []map[string]any
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	return all
}

func agyFixture(t *testing.T, name string) (main, child []map[string]any) {
	t.Helper()
	all := agyFixtureAll(t, name)
	mainConv := agyConv(all[len(all)-1])
	for _, p := range all {
		if agyConv(p) == mainConv {
			main = append(main, p)
		} else {
			child = append(child, p)
		}
	}
	return main, child
}

func agyConv(p map[string]any) string {
	s, _ := p["conversationId"].(string)
	return s
}

func agyEvent(t *testing.T, payloads []map[string]any, name string) map[string]any {
	t.Helper()
	for i := len(payloads) - 1; i >= 0; i-- {
		if payloads[i]["hookEventName"] == name {
			return payloads[i]
		}
	}
	t.Fatal("no", name, "event in the fixture")
	return nil
}

func agyWithReply(p map[string]any, reply string) map[string]any {
	c := maps.Clone(p)
	c["lastAssistantMessage"] = reply
	c["lastUserMessage"] = "say OK"
	return c
}

func (e env) agySubagentFlow(main, child []map[string]any) {
	e.t.Helper()
	e.agyProcess(agyEvent(e.t, main, "PreInvocation"))
	conv := agyConv(main[0])
	if e.agyNative() != conv {
		e.t.Fatal("the main conversation binds the run", e.agyNative(), conv)
	}
	if len(child) < 2 {
		e.t.Fatal("the fixture has at least two child events")
	}
	for _, p := range child {
		e.agyProcess(agyWithReply(p, "CHILD"))
		if e.agyNative() != conv || e.status("t1") != "in_flight" {
			e.t.Fatal("a child event leaves the session and the turn alone", p, e.agyNative(), e.status("t1"))
		}
	}
	busy := maps.Clone(agyEvent(e.t, child, "Stop"))
	busy["fullyIdle"] = false
	busy["terminationReason"] = "NO_TOOL_CALL"
	busy["error"] = ""
	e.agyProcess(busy)
	if e.p.AgyBusy.Holds("rg", "t1") {
		e.t.Fatal("a child's background work is not the main conversation's fullyIdle evidence")
	}
	if e.replies("t1") != "" {
		e.t.Fatal("the child stop writes no reply", e.replies("t1"))
	}
	e.agyProcess(agyWithReply(agyEvent(e.t, main, "Stop"), "MAIN"))
	if e.status("t1") != "completed" || e.replies("t1") != "MAIN" {
		e.t.Fatal("the main conversation's stop closes the turn", e.status("t1"), e.replies("t1"))
	}
}

func TestAStopCompletesTheInFlightTurnWithTheTranscriptReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	stop := agyStopPayload(map[string]any{"lastAssistantMessage": "OK", "lastUserMessage": "say OK"})
	e.agyProcess(stop)
	if e.status("t1") != "completed" || e.replies("t1") != "OK" {
		t.Fatal(e.status("t1"), e.replies("t1"))
	}
	e.agyProcess(stop)
	if e.replies("t1") != "OK" {
		t.Fatal("a repeated stop adds no second reply", e.replies("t1"))
	}
}

func TestAStopRecordsTheModelAndContextTokensForTheStatusCard(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.sql("UPDATE bots SET model = 'gemini-3.8-flash-medium' WHERE id = 'g'")
	e.agyProcess(agyStopPayload(map[string]any{"lastAssistantMessage": "OK", "lastUserMessage": "say OK", "lastInputTokens": 11824}))
	var st struct {
		Model struct {
			ID string `json:"id"`
		} `json:"model"`
		Context struct {
			Total int `json:"total_input_tokens"`
		} `json:"context_window"`
	}
	raw := e.one("SELECT status_json FROM runs WHERE id = 'rg'")
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err, raw)
	}
	if st.Model.ID != "gemini-3.8-flash-medium" || st.Context.Total != 11824 {
		t.Fatal("the status card gets the model and the input tokens", raw)
	}
}

func TestAResumedAgyConversationIsVerifiedOrReportedAsAMismatch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ reported, outcome string }{{"conv-expected", "verified"}, {"conv-fresh", "mismatch"}} {
		e := setup(t)
		e.sql("UPDATE runs SET resume_session_id='conv-expected' WHERE id='rg'")
		e.agyProcess(map[string]any{"hookEventName": "PreInvocation", "conversationId": c.reported, "transcriptPath": "/x/transcript_full.jsonl"})
		if got := e.one("SELECT resume_outcome FROM runs WHERE id='rg'"); got != c.outcome {
			t.Fatal(c.reported, got)
		}
		if e.agyNative() != c.reported {
			t.Fatal("the reported conversation is recorded", c.reported, e.agyNative())
		}
		if e.one("SELECT COALESCE(resume_session_id,'') FROM runs WHERE id='rg'") != "" {
			t.Fatal("the one-shot resume request is cleared", c.reported)
		}
		if e.log.has("context_lost g resume_mismatch conv-expected") != (c.outcome == "mismatch") {
			t.Fatal("only a mismatch reports the lost context", c.reported, e.log.all())
		}
	}
}

func TestAnErrorStopClosesTheTurnAsFailedWithTheAgyErrorInTheNote(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.agyProcess(agyStopPayload(map[string]any{"terminationReason": "ERROR", "error": "API key not valid"}))
	if e.status("t1") != "failed" {
		t.Fatal(e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='system' AND content LIKE '%API key not valid%'") != "1" {
		t.Fatal("the agy error text is in a system note", e.log.all())
	}
}

func TestTheFirstPreInvocationRecordsTheConversationAndItsTranscript(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	tp := "/ok/.gemini/antigravity-cli/brain/c-first/.system_generated/logs/transcript_full.jsonl"
	e.agyProcess(map[string]any{"hookEventName": "PreInvocation", "conversationId": "c-first", "transcriptPath": tp, "invocationNum": 0})
	if e.agyNative() != "c-first" || e.one("SELECT transcript_path FROM runs WHERE id='rg'") != tp {
		t.Fatal("the first PreInvocation records the conversation and its transcript", e.agyNative())
	}
}

func TestAStatusLineBeforeTheConversationExistsRecordsNothing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.agyProcess(map[string]any{"hookEventName": "state", "conversation_id": "", "transcript_path": "/placeholder/transcript_full.jsonl"})
	if e.agyNative() != "" || e.one("SELECT COALESCE(transcript_path,'') FROM runs WHERE id='rg'") != "" {
		t.Fatal("no conversation yet: nothing is recorded")
	}
}

func TestAStatusLineTranscriptPathIsSummaryOnlyAndNotRecorded(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.agyProcess(map[string]any{"hookEventName": "state", "conversation_id": "c-sl", "transcript_path": "/h/.gemini/antigravity/brain/x/.system_generated/logs/transcript.jsonl"})
	if e.agyNative() != "c-sl" {
		t.Fatal("the statusLine conversation is recorded", e.agyNative())
	}
	if e.one("SELECT COALESCE(transcript_path,'') FROM runs WHERE id='rg'") != "" {
		t.Fatal("the statusLine's summary transcript path is never recorded")
	}
}

func TestATranscriptPathOutsideTheAgyBrainDirIsNotRecorded(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.agyProcess(map[string]any{"hookEventName": "SessionStart", "conversationId": "c-evil", "transcriptPath": "/etc/passwd.jsonl"})
	if e.agyNative() != "c-evil" || e.one("SELECT COALESCE(transcript_path,'') FROM runs WHERE id='rg'") != "" {
		t.Fatal("the bot's own token cannot point the transcript at an arbitrary file")
	}
}

func TestAHookFromAnotherProviderIsRefusedForAnAgyBot(t *testing.T) {
	t.Parallel()
	if !hookrecv.ProviderMatchesKind("agy", "agy") {
		t.Fatal("agy matches an agy bot")
	}
	if hookrecv.ProviderMatchesKind("claude", "agy") || hookrecv.ProviderMatchesKind("agy", "claude") {
		t.Fatal("a provider of another kind is refused")
	}
}

func TestBuiltinSubagentNeitherTakesTheSessionNorEndsTheTurn(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"agy_1.5.22_subagent_hooks.json", "agy_1.5.22_subagent_error_hooks.json"} {
		e := setup(t)
		e.agyTurn("t1", "say OK")
		main, child := agyFixture(t, name)
		e.agySubagentFlow(main, child)
	}
	_, child := agyFixture(t, "agy_1.5.22_subagent_error_hooks.json")
	if hookrecv.Classify("agy", agyEvent(t, child, "Stop")).Type != hookrecv.TurnFailed {
		t.Fatal("the fixture's child Stop is the error kind")
	}
}

func TestSubagentHooksThatArriveBeforeTheMainIdentityDoNotBindOrEndTheTurn(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"agy_1.5.22_subagent_hooks.json", "agy_1.5.22_subagent_error_hooks.json"} {
		e := setup(t)
		e.agyTurn("t1", "say OK")
		main, child := agyFixture(t, name)
		for _, ev := range []string{"SessionStart", "Stop"} {
			e.agyProcess(agyWithReply(agyEvent(t, child, ev), "CHILD"))
			if e.agyNative() != "" || e.status("t1") != "in_flight" {
				t.Fatal("a child event before the main identity binds nothing", name, ev)
			}
		}
		e.agyProcess(agyEvent(t, main, "PreInvocation"))
		if e.agyNative() != agyConv(main[0]) || e.status("t1") != "in_flight" {
			t.Fatal("the main identity binds the run", name)
		}
		e.agyProcess(agyWithReply(agyEvent(t, main, "Stop"), "MAIN"))
		if e.agyNative() != agyConv(main[0]) || e.status("t1") != "completed" || e.replies("t1") != "MAIN" {
			t.Fatal("only the main Stop ends the turn", name, e.status("t1"))
		}
	}
}

func TestASubagentErrorInSnakeCaseDoesNotFailTheTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.sql("UPDATE runs SET native_session_id='main' WHERE id='rg'")
	e.agyProcess(map[string]any{"hookEventName": "Stop", "conversation_id": "child", "root_conversation_id": "main", "terminationReason": "ERROR", "error": "API key not valid", "fullyIdle": true})
	if e.status("t1") != "in_flight" || e.agyNative() != "main" {
		t.Fatal("a subagent's error does not fail the main turn", e.status("t1"), e.agyNative())
	}
}

func TestAClonedMainConversationStillCompletesTurnsAndItsSubagentsDoNot(t *testing.T) {
	t.Parallel()
	main, child := agyFixture(t, "agy_1.5.22_cloned_conversation_hooks.json")
	copyID := agyConv(main[0])
	if main[0]["rootConversationId"] == copyID {
		t.Fatal("the clone's root is its source conversation")
	}
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.sql("INSERT OR REPLACE INTO agy_conversation_copies (id, bot_id, host, identity, purpose, run_id, created_at) VALUES (?, 'g', 'local', NULL, 'run', 'rg', ?)", copyID, e.ago(0))
	if e.agyNative() != "" {
		t.Fatal("the copy binds even before the run has a conversation")
	}
	e.agySubagentFlow(main, child)

	for _, c := range []struct {
		ownerIsThisBot bool
		want           string
	}{{true, "completed"}, {false, "in_flight"}} {
		e := setup(t)
		e.agyTurn("t1", "say OK")
		e.sql("UPDATE runs SET native_session_id='earlier' WHERE id='rg'")
		owner := "o"
		if c.ownerIsThisBot {
			owner = "g"
		}
		e.sql("INSERT OR REPLACE INTO agy_conversation_copies (id, bot_id, host, identity, purpose, run_id, created_at) VALUES (?, ?, 'local', NULL, 'run', NULL, ?)", copyID, owner, e.ago(0))
		e.agyProcess(agyWithReply(agyEvent(t, main, "Stop"), "MAIN"))
		if e.status("t1") != c.want {
			t.Fatal("the copy's owner decides whether the stop completes the turn", c.ownerIsThisBot, e.status("t1"))
		}
	}
}

func TestADirectlyResumedChildConversationIsTheMainConversation(t *testing.T) {
	t.Parallel()
	payloads := agyFixtureAll(t, "agy_1.5.22_resumed_child_hooks.json")
	conv := agyConv(payloads[0])
	if payloads[0]["rootConversationId"] == conv {
		t.Fatal("the resumed child's root differs from its own id")
	}
	for _, c := range []struct{ switchedInTUI, boundBefore bool }{{false, false}, {true, true}, {true, false}} {
		e := setup(t)
		e.agyTurn("t1", "say OK")
		if c.boundBefore {
			e.sql("UPDATE runs SET native_session_id='earlier' WHERE id='rg'")
		}
		if c.switchedInTUI {
			e.agyProcess(map[string]any{"hookEventName": "state", "conversation_id": conv, "agent_state": "idle"})
		} else {
			e.sql("UPDATE runs SET resume_session_id=? WHERE id='rg'", conv)
		}
		e.agyProcess(agyEvent(t, payloads, "PreInvocation"))
		if e.agyNative() != conv {
			t.Fatal("the resumed child is the run's main conversation", c, e.agyNative())
		}
		e.agyProcess(agyWithReply(agyEvent(t, payloads, "Stop"), "MAIN"))
		if e.status("t1") != "completed" {
			t.Fatal("its stop completes the turn", c, e.status("t1"))
		}
	}
}

func TestWithoutADifferentRootTheOldBehaviourStays(t *testing.T) {
	t.Parallel()
	main, _ := agyFixture(t, "agy_1.5.22_subagent_hooks.json")
	conv := agyConv(main[0])
	for _, root := range []any{nil, "", conv} {
		e := setup(t)
		e.agyTurn("t1", "say OK")
		e.sql("UPDATE runs SET native_session_id='earlier' WHERE id='rg'")
		for _, name := range []string{"PreInvocation", "Stop"} {
			p := agyWithReply(agyEvent(t, main, name), "MAIN")
			if root == nil {
				delete(p, "rootConversationId")
			} else {
				p["rootConversationId"] = root
			}
			e.agyProcess(p)
		}
		if e.agyNative() != conv || e.status("t1") != "completed" {
			t.Fatal("without a different root the conversation switch still follows", root, e.agyNative(), e.status("t1"))
		}
	}
}

func TestAnUnreadableCopyTableIsAnErrorForTheInboxToRetry(t *testing.T) {
	t.Parallel()
	main, _ := agyFixture(t, "agy_1.5.22_cloned_conversation_hooks.json")
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.sql("UPDATE runs SET native_session_id='earlier' WHERE id='rg'")
	e.sql("ALTER TABLE agy_conversation_copies RENAME TO gone")
	if err := e.p.Process(ctx, agyBody(t, agyWithReply(agyEvent(t, main, "Stop"), "MAIN"))); err == nil {
		t.Fatal("a copy-table read failure is returned for the inbox to retry")
	}
	if e.status("t1") != "in_flight" {
		t.Fatal("the turn is left for the retry", e.status("t1"))
	}
}

func agyStatePayload() map[string]any {
	return map[string]any{
		"hookEventName":   "state",
		"conversation_id": "conv-sl-1",
		"transcript_path": "/h/.gemini/antigravity/brain/conv-sl-1/.system_generated/logs/transcript.jsonl",
		"model": map[string]any{
			"id":           "gemini-4-argon",
			"display_name": "Gemini 4 Argon (High)",
			"effort":       "high",
		},
		"context_window": map[string]any{
			"total_input_tokens":   150000,
			"total_output_tokens":  3000,
			"context_window_size":  1048576,
			"used_percentage":      14.3,
			"remaining_percentage": 85.7,
			"current_usage": map[string]any{
				"input_tokens":                10000,
				"output_tokens":               600,
				"cache_creation_input_tokens": 0,
				"cache_read_input_tokens":     140000,
			},
		},
		"agent_state":               "tool_use",
		"tool_confirmation_pending": true,
		"task_count":                2,
		"pending_input_count":       1,
		"quota":                     map[string]any{"gemini": map[string]any{"remaining_fraction": 0.75}},
	}
}

type agyStatusCard struct {
	ContextWindow struct {
		Size       int `json:"context_window_size"`
		TotalInput int `json:"total_input_tokens"`
		Usage      struct {
			CacheRead int `json:"cache_read_input_tokens"`
		} `json:"current_usage"`
	} `json:"context_window"`
	Model struct {
		ID string `json:"id"`
	} `json:"model"`
	Effort struct {
		Level string `json:"level"`
	} `json:"effort"`
	AgentState  string `json:"agent_state"`
	ToolPending bool   `json:"tool_confirmation_pending"`
	TaskCount   int    `json:"task_count"`
	PendingIn   int    `json:"pending_input_count"`
	Quota       struct {
		Gemini struct {
			Remaining float64 `json:"remaining_fraction"`
		} `json:"gemini"`
	} `json:"quota"`
}

func (e env) agyStatusCard() agyStatusCard {
	e.t.Helper()
	raw := e.one("SELECT status_json FROM runs WHERE id='rg'")
	var st agyStatusCard
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		e.t.Fatal(err, raw)
	}
	return st
}

func TestStatusLineOfficialPayloadTakesPrecedenceAndDrivesBlockedAndBack(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.sql("UPDATE bots SET model = 'gemini-3.8-flash-medium' WHERE id = 'g'")
	e.sql("UPDATE runs SET runtime_model = 'gemini-3.8-flash-medium', agent_status = 'idle' WHERE id = 'rg'")

	state := agyStatePayload()
	e.agyProcess(state)
	if e.agyNative() != "conv-sl-1" {
		t.Fatal("the statusLine conversation is recorded", e.agyNative())
	}
	if e.one("SELECT COALESCE(transcript_path,'') FROM runs WHERE id='rg'") != "" {
		t.Fatal("the statusLine's summary transcript path is never written")
	}
	if got := e.one("SELECT agent_status FROM runs WHERE id='rg'"); got != "blocked" {
		t.Fatal("tool_confirmation_pending marks the run blocked", got)
	}
	if got := e.one("SELECT runtime_model FROM runs WHERE id='rg'"); got != "gemini-4-argon-high" {
		t.Fatal("the statusLine's model.id and effort correct the runtime model", got)
	}
	reason, ok := e.p.BlockedReasonOf("rg")
	if !ok || reason.Code != "agy_dialog" || !strings.Contains(reason.Text, "權限") {
		t.Fatal("the permission dialog is the block reason with code agy_dialog", reason)
	}
	st := e.agyStatusCard()
	if st.ContextWindow.Size != 1048576 || st.ContextWindow.TotalInput != 150000 || st.ContextWindow.Usage.CacheRead != 140000 {
		t.Fatal("the official context window is kept", st.ContextWindow)
	}
	if st.Model.ID != "gemini-4-argon-high" || st.Effort.Level != "high" || st.AgentState != "tool_use" || !st.ToolPending {
		t.Fatal("the model, effort and agent state are kept", st.Model, st.Effort, st.AgentState)
	}
	if st.TaskCount != 2 || st.PendingIn != 1 || st.Quota.Gemini.Remaining != 0.75 {
		t.Fatal("task, input and quota fields are kept", st.TaskCount, st.PendingIn, st.Quota)
	}

	e.agyProcess(agyStopPayload(map[string]any{"conversationId": "conv-sl-1", "lastAssistantMessage": "DONE", "lastUserMessage": "say OK", "lastInputTokens": 11824}))
	after := e.agyStatusCard()
	if after.ContextWindow.Size != 1048576 || after.ContextWindow.TotalInput != 150000 {
		t.Fatal("the stop hook does not overwrite the statusLine's window or tokens", after.ContextWindow)
	}

	cleared := maps.Clone(state)
	cleared["tool_confirmation_pending"] = false
	cleared["agent_state"] = "idle"
	cleared["task_count"] = 0
	cleared["pending_input_count"] = 0
	e.agyProcess(cleared)
	if e.one("SELECT agent_status FROM runs WHERE id='rg'") != "idle" {
		t.Fatal("clearing the confirmation restores the status from before the block")
	}
	if _, ok := e.p.BlockedReasonOf("rg"); ok {
		t.Fatal("the permission block is no longer reported")
	}
}

func TestBlockedReasonFromAConfirmingStatusLineOnARunBlockedForAnotherReason(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.sql("UPDATE runs SET agent_status = 'blocked' WHERE id = 'rg'")
	e.agyProcess(agyStatePayload())
	reason, ok := e.p.BlockedReasonOf("rg")
	if !ok || reason.Code != "agy_dialog" || !strings.Contains(reason.Text, "權限") {
		t.Fatal("a confirming statusLine gives agy_dialog even when the run was already blocked", reason, ok)
	}
	if e.one("SELECT agent_status FROM runs WHERE id='rg'") != "blocked" {
		t.Fatal("the run stays blocked")
	}
}

func TestWaitingSubagentStatusLineMarksRunBlockedAndBack(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyTurn("t1", "say OK")
	e.sql("UPDATE runs SET runtime_model = 'gemini-3.8-flash-medium', agent_status = 'idle' WHERE id = 'rg'")

	waiting := agyStatePayload()
	waiting["tool_confirmation_pending"] = false
	waiting["agent_state"] = "working"
	waiting["subagents"] = []any{map[string]any{"id": "s1", "status": "running"}, map[string]any{"id": "s2", "status": "waiting"}}
	e.agyProcess(waiting)
	if got := e.one("SELECT agent_status FROM runs WHERE id='rg'"); got != "blocked" {
		t.Fatal("waiting subagent marks the run blocked (awaiting approval)", got)
	}
	if reason, ok := e.p.BlockedReasonOf("rg"); !ok || reason.Code != "agy_dialog" {
		t.Fatal("waiting subagent reports the permission dialog reason", reason, ok)
	}
	if !e.p.AgyBusy.ToolConfirmationPending("rg") {
		t.Fatal("waiting subagent counts as tool confirmation pending in the tracker")
	}

	cleared := maps.Clone(waiting)
	cleared["agent_state"] = "idle"
	cleared["task_count"] = 0
	cleared["pending_input_count"] = 0
	cleared["subagents"] = []any{map[string]any{"id": "s1", "status": "running"}}
	e.agyProcess(cleared)
	if got := e.one("SELECT agent_status FROM runs WHERE id='rg'"); got != "idle" {
		t.Fatal("clearing the waiting subagent restores the previous status", got)
	}
	if _, ok := e.p.BlockedReasonOf("rg"); ok {
		t.Fatal("the permission block is no longer reported")
	}
}
