package hookrecv

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func decode(t *testing.T, raw string) any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err, raw)
	}
	return v
}

func kindOf(t *testing.T, provider, raw string) HookKind {
	t.Helper()
	return Classify(provider, decode(t, raw))
}

func wantType(t *testing.T, provider, raw string, want Type) HookKind {
	t.Helper()
	k := kindOf(t, provider, raw)
	if k.Type != want {
		t.Fatalf("%s %s: got %s (%s), want %s", provider, raw, k, k.Why, typeNames[want])
	}
	return k
}

func val(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func ptr(s string) *string { return &s }

func TestObservationHooksAreNotTurnOrStateEvents(t *testing.T) {
	for _, c := range [][2]string{{"claude", "UserPromptSubmit"}, {"claude", "Notification"}, {"codex", "SessionStart"}, {"codex", "UserPromptSubmit"}} {
		wantType(t, c[0], `{"hook_event_name":"`+c[1]+`","session_id":"s1","prompt":"fixture","notification_type":"permission_prompt"}`, Ignore)
	}
}

const grokStop = `{"hookEventName":"stop","sessionId":"01a072c2-9098-7d50-b3d1-f1750320ae28",
  "cwd":"/x","workspaceRoot":"/x","timestamp":"2026-09-05T18:09:13.833011+00:00",
  "transcriptPath":"/Users/me/.grok/sessions/%2Fx/01a072c2/updates.jsonl",
  "promptId":"089f03f9-594f-4e92-bfb0-5180eefaa250","permissionMode":"bypassPermissions",
  "reason":"end_turn","stopHookActive":false,"lastAssistantMessage":"GROK-OK",
  "backgroundTasks":[],"sessionCrons":[],"hook_event_name":"stop",
  "session_id":"01a072c2-9098-7d50-b3d1-f1750320ae28"}`

func TestAnUnparseableClaudePayloadIsIgnoredNotGuessedAsSessionStart(t *testing.T) {
	wantType(t, "claude", `{"raw":"{\"hook_event_name\":\"Stop\",\"last_assistant_mess"}`, Ignore)
	wantType(t, "claude", `{"raw":""}`, Ignore)
	wantType(t, "claude", `{"session_id":"s1"}`, Identity)
	wantType(t, "claude", `{"prompt_id":"p1"}`, TurnComplete)
}

func TestClaude21299SlashAndSkillPromptSubmitIsIgnoredAndStopStillPairs(t *testing.T) {
	for _, c := range [][2]string{
		{
			`{"session_id":"9f0c51f6-61b5-4f4e-9d0b-0a4f39b7c1d2","transcript_path":"/x/t.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"3041d9db-7bbc-4a44-a695-bc0ac9ceca3a","hook_event_name":"UserPromptSubmit","prompt":"/hicmd abc"}`,
			`{"session_id":"9f0c51f6-61b5-4f4e-9d0b-0a4f39b7c1d2","transcript_path":"/x/t.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"3041d9db-7bbc-4a44-a695-bc0ac9ceca3a","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"HI-CMD abc","background_tasks":[],"session_crons":[]}`,
		},
		{
			`{"session_id":"5b2e8d07-3c1a-4e8f-a2d6-7e9f0c4b1a35","transcript_path":"/x/t2.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"c4ef1704-0d91-4bd4-8722-b8c7c3052d66","hook_event_name":"UserPromptSubmit","prompt":"/greet"}`,
			`{"session_id":"5b2e8d07-3c1a-4e8f-a2d6-7e9f0c4b1a35","transcript_path":"/x/t2.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"c4ef1704-0d91-4bd4-8722-b8c7c3052d66","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"HI-SKILL","background_tasks":[],"session_crons":[]}`,
		},
	} {
		submit := decode(t, c[0])
		if !strings.HasPrefix(text(submit, "prompt"), "/") {
			t.Fatal(c[0])
		}
		wantType(t, "claude", c[0], Ignore)
		k := wantType(t, "claude", c[1], TurnComplete)
		if val(k.TurnID) != text(submit, "prompt_id") || !strings.HasPrefix(val(k.Assistant), "HI-") {
			t.Fatal(val(k.TurnID), val(k.Assistant))
		}
	}
}

func TestAClaimCollisionSpoolEventCarriesTheChildBotIDAndClaimID(t *testing.T) {
	k := wantType(t, "claude", `{"hook_event_name":"AmClaimCollisionCheck","issue":1797,"title":"遠端認領票","child":"worker","child_bot_id":" 01CHILD ","claim_id":"abc123"}`, ClaimCollisionCheck)
	if k.Child != "worker" || val(k.ChildBotID) != "01CHILD" || val(k.ClaimID) != "abc123" || *k.Issue != 1797 {
		t.Fatal(k.Child, val(k.ChildBotID), val(k.ClaimID))
	}
}

func TestAClaimCollisionSpoolEventIsNotTreatedAsAnUnknownProviderEvent(t *testing.T) {
	wantType(t, "claude", `{"hook_event_name":"AmClaimCollisionCheck","issue":1468,"title":"遠端認領票","child":"worker","branch":"fix/lx1468"}`, ClaimCollisionCheck)
	for _, bad := range []string{
		`{"hook_event_name":"AmClaimCollisionCheck","issue":-1,"title":"t","child":"c"}`,
		`{"hook_event_name":"AmClaimCollisionCheck","title":" ","child":"c"}`,
		`{"hook_event_name":"AmClaimCollisionCheck","title":"t"}`,
		`{"hook_event_name":"AmClaimCollisionCheck","title":"` + strings.Repeat("字", 501) + `","child":"c"}`,
	} {
		wantType(t, "claude", bad, Ignore)
	}
}

func TestRelayAnnounceAndSpawnClaimNeedTheirIDs(t *testing.T) {
	k := wantType(t, "claude", `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"b","to_run_id":"r","delivery_id":"d","text":" hi "}`, RelayAnnounce)
	if k.ToBotID != "b" || k.ToRunID != "r" || k.DeliveryID != "d" || k.Text != " hi " {
		t.Fatal("fields")
	}
	wantType(t, "claude", `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"b","to_run_id":" ","delivery_id":"d","text":"hi"}`, Ignore)
	c := wantType(t, "codex", `{"hook_event_name":"AmSpawnClaim","pane_id":" w1:p2 ","parent_run_id":"r1"}`, SpawnClaim)
	if c.PaneID != "w1:p2" || c.ParentRunID != "r1" {
		t.Fatal(c.PaneID, c.ParentRunID)
	}
	wantType(t, "claude", `{"hook_event_name":"AmSpawnClaim"}`, Ignore)
}

func TestGrokStopIsATurn(t *testing.T) {
	k := wantType(t, "grok", grokStop, TurnComplete)
	if val(k.SessionID) != "01a072c2-9098-7d50-b3d1-f1750320ae28" || val(k.TurnID) != "089f03f9-594f-4e92-bfb0-5180eefaa250" ||
		!strings.HasSuffix(val(k.TranscriptPath), "updates.jsonl") || val(k.Assistant) != "GROK-OK" || k.User != nil {
		t.Fatal("fields")
	}
}

func TestGrokSessionEndStopIsIgnored(t *testing.T) {
	wantType(t, "grok", `{"hookEventName":"stop","sessionId":"s","reason":"shutdown","stopHookActive":false}`, Ignore)
	wantType(t, "grok", `{"hookEventName":"stop","sessionId":"s","reason":"end_turn","stopHookActive":true}`, Ignore)
	wantType(t, "grok", `{"hookEventName":"session_end","sessionId":"s"}`, Ignore)
}

func TestGrokSessionStartIsIdentity(t *testing.T) {
	k := wantType(t, "grok", `{"hookEventName":"session_start","sessionId":"s1","source":"new"}`, Identity)
	if val(k.SessionID) != "s1" || k.TranscriptPath != nil {
		t.Fatal(val(k.SessionID))
	}
}

func TestCodexClassifyStopAndLegacyTurnComplete(t *testing.T) {
	k := wantType(t, "codex", `{"hook_event_name":"Stop","session_id":"sess-codex-123","turn_id":"turn-codex-456","transcript_path":"/path/to/transcript.jsonl","last_assistant_message":"Hello from codex stop","stop_hook_active":false}`, TurnComplete)
	if val(k.SessionID) != "sess-codex-123" || val(k.TurnID) != "turn-codex-456" || val(k.TranscriptPath) != "/path/to/transcript.jsonl" || val(k.Assistant) != "Hello from codex stop" || k.User != nil {
		t.Fatal("stop fields")
	}
	wantType(t, "codex", `{"hook_event_name":"Stop","session_id":"sess-codex-123","turn_id":"turn-codex-456","stop_hook_active":true}`, Ignore)
	wantType(t, "codex", `{"hook_event_name":"UnknownFutureEvent","session_id":"sess-codex-123"}`, Ignore)
	k = wantType(t, "codex", `{"type":"agent-turn-complete","thread-id":"sess-codex-123","turn-id":"turn-codex-456","input-messages":["user prompt 1"],"last-assistant-message":"Done legacy"}`, TurnComplete)
	if val(k.SessionID) != "sess-codex-123" || val(k.TurnID) != "turn-codex-456" || k.TranscriptPath != nil || val(k.Assistant) != "Done legacy" || val(k.User) != "user prompt 1" {
		t.Fatal("legacy fields")
	}
	if k = wantType(t, "codex", `{"type":"agent-turn-complete","thread-id":"th","turn-id":"n","input-messages":[],"last-assistant-message":null,"messages-omitted":true}`, TurnComplete); !k.MessagesOmitted || k.Assistant != nil || k.User != nil {
		t.Fatalf("%+v", k)
	}
	if k = wantType(t, "codex", `{"type":"agent-turn-complete","thread-id":"th","turn-id":"n","last-assistant-message":"done"}`, TurnComplete); k.MessagesOmitted {
		t.Fatalf("%+v", k)
	}
	k = wantType(t, "codex", `{"hook_event_name":"Stop","session_id":"sess-codex-123","turn_id":"turn-codex-title","last_assistant_message":"{\"title\":\"Some title\"}","stop_hook_active":false}`, TurnComplete)
	if val(k.Assistant) != `{"title":"Some title"}` {
		t.Fatal(val(k.Assistant))
	}
}

func TestCodex0169StopAndLegacyNotifyShareSessionAndTurn(t *testing.T) {
	stop := readTestFile(t, "testdata/codex_0.169_stop.json")
	legacy := readTestFile(t, "testdata/codex_0.169_notify.json")
	a, b := wantType(t, "codex", stop, TurnComplete), wantType(t, "codex", legacy, TurnComplete)
	if val(a.SessionID) != "SESSION" || val(a.TurnID) != "TURN" || val(a.SessionID) != val(b.SessionID) || val(a.TurnID) != val(b.TurnID) {
		t.Fatal(val(a.SessionID), val(a.TurnID))
	}
	_, inLegacy := get(decode(t, legacy), "input-messages")
	_, inStop := get(decode(t, stop), "input-messages")
	if !inLegacy || inStop {
		t.Fatal("input-messages")
	}
}

func TestCodexTitleTurnIsIgnored(t *testing.T) {
	wantType(t, "codex", `{"type":"agent-turn-complete","thread-id":"t","turn-id":"u","input-messages":["Generate a concise, single-line task title of at most 36 characters …"],"last-assistant-message":"{\"title\":\"Reply with MERGED-OK\"}"}`, Ignore)
	wantType(t, "codex", `{"type":"agent-turn-complete","thread-id":"t","turn-id":"v","input-messages":["Reply with exactly MERGED-OK"],"last-assistant-message":"MERGED-OK"}`, TurnComplete)
}

func TestARealTurnWhoseReplyIsATitleObjectIsNotATitleTurn(t *testing.T) {
	wantType(t, "codex", `{"type":"agent-turn-complete","thread-id":"t","turn-id":"v","input-messages":["把這篇文章的結論用 JSON 回我，只要一個欄位"],"last-assistant-message":"{\"title\":\"結論\"}"}`, TurnComplete)
	wantType(t, "codex", `{"type":"agent-turn-complete","thread-id":"t","turn-id":"w","last-assistant-message":"{\"title\":\"x\"}"}`, Ignore)
}

func agyStop(extra string) string {
	return `{"hookEventName":"Stop","conversationId":"c-1","modelName":"gemini-3.1-pro-low","workspacePaths":["/w"],"executionNum":0,` + extra + `}`
}

func TestAnAgyErrorStopFailsTheTurnAndTheErrorTextIsClassified(t *testing.T) {
	k := wantType(t, "agy", agyStop(`"terminationReason":"ERROR","error":"429 RESOURCE_EXHAUSTED: quota exceeded","fullyIdle":true`), TurnFailed)
	if val(k.SessionID) != "c-1" || k.Reason != FailureRateLimit || !strings.Contains(val(k.Detail), "quota exceeded") {
		t.Fatal(k.Reason, val(k.Detail))
	}
	wantType(t, "agy", agyStop(`"terminationReason":"ERROR","fullyIdle":true`), TurnFailed)
}

func TestAnAgy429StopCarryingTheQuotaLineRecordsItImmediately(t *testing.T) {
	k := wantType(t, "agy", agyStop(`"terminationReason":"ERROR","error":"transport error (ResourceExhausted, HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 10h30m31s.","fullyIdle":true`), TurnFailed)
	if k.QuotaLine == nil || !strings.Contains(*k.QuotaLine, "Individual quota reached") {
		t.Fatalf("429 ending carrying the quota line must keep it as the quota line, got %v", val(k.QuotaLine))
	}
	k = wantType(t, "agy", agyStop(`"terminationReason":"ERROR","error":"ResourceExhausted (HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 10h30m31s.","fullyIdle":true`), TurnFailed)
	if k.QuotaLine == nil || !strings.Contains(*k.QuotaLine, "Individual quota reached") {
		t.Fatalf("429 ending carrying the quota line must keep it as the quota line, got %v", val(k.QuotaLine))
	}
}

func TestAnAgyStopThatIsNotFullyIdleStaysOpen(t *testing.T) {
	k := wantType(t, "agy", agyStop(`"terminationReason":"NO_TOOL_CALL","fullyIdle":false`), Ignore)
	if k.Why != AgyNotIdleReason {
		t.Fatal(k.Why)
	}
}

func TestAgySessionStartAndPreInvocationGiveTheIdentityAndStateIsAStatusLine(t *testing.T) {
	for _, ev := range []string{"SessionStart", "PreInvocation"} {
		k := wantType(t, "agy", `{"hookEventName":"`+ev+`","conversationId":"c-9","transcriptPath":"/t/transcript_full.jsonl","invocationNum":0}`, Identity)
		if val(k.SessionID) != "c-9" || val(k.TranscriptPath) != "/t/transcript_full.jsonl" {
			t.Fatal(ev)
		}
	}
	wantType(t, "agy", `{"hookEventName":"state","conversation_id":"c-9"}`, StatusLine)
	wantType(t, "agy", `{"conversationId":"c-9"}`, Ignore)
	wantType(t, "agy", `{"hookEventName":"PostInvocation"}`, Ignore)
}

func TestPostToolUseClassifiesAHerdrSpawnAsAHint(t *testing.T) {
	k := wantType(t, "claude", `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_response":{"stdout":"{\"id\":\"cli:agent:start\",\"result\":{\"agent\":{\"pane_id\":\"w1:p2\"}}}","stderr":""}}`, SpawnHint)
	if len(k.PaneIDs) != 1 || k.PaneIDs[0] != "w1:p2" {
		t.Fatal(k.PaneIDs)
	}
	wantType(t, "claude", `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_response":{"stdout":"total 0\n","stderr":""}}`, Ignore)
}

func TestTheFailureClassifierKeepsRateLimitAuthAndInterruptsApart(t *testing.T) {
	for detail, want := range map[string]FailureReason{
		"API Error: 429 rate_limit_error":            FailureRateLimit,
		"You've hit your usage limit":                FailureRateLimit,
		"You've hit your session limit · resets 5pm": FailureRateLimit,
		"API Error: You've hit your weekly limit":    FailureRateLimit,
		"overloaded_error":                           FailureRateLimit,
		"401 Unauthorized: invalid api key":          FailureAuth,
		"OAuth token expired; please login":          FailureAuth,
		"API Error: 500 Internal Server Error":       FailureAPI,
		"[Request interrupted by user]":              FailureInterrupted,
		"cancelled":                                  FailureInterrupted,
		"   ":                                        FailureUnknown,
	} {
		if got := ClassifyFailure(&detail); got != want {
			t.Error(detail, got, want)
		}
	}
	if ClassifyFailure(nil) != FailureUnknown {
		t.Error("nil")
	}
}

func TestAGenericWordThatMerelyContainsEscIsNotAUserInterrupt(t *testing.T) {
	for detail, want := range map[string]FailureReason{
		"invalid_request_error: unescaped control character in string": FailureAPI,
		"A description of the rate limit reached for this account":     FailureRateLimit,
		"Cancelled (Esc)": FailureInterrupted,
		"esc":             FailureInterrupted,
	} {
		if got := ClassifyFailure(&detail); got != want {
			t.Error(detail, got, want)
		}
	}
}

func TestTheFailureDetailIsReadFromWhicheverFieldCarriesIt(t *testing.T) {
	for raw, want := range map[string]string{
		`{"reason":"rate_limit_error"}`:                                    "rate_limit_error",
		`{"error":{"type":"overloaded_error"}}`:                            "overloaded_error",
		`{"error":{"message":"Internal server error","type":"api_error"}}`: "Internal server error",
		`{"hook_event_name":"StopFailure","session_id":"s"}`:               "<nil>",
		`{"reason":"  "}`: "<nil>",
	} {
		if got := val(FailureDetail(decode(t, raw))); got != want {
			t.Error(raw, got, want)
		}
	}
}

func TestStopFailureClassifiesAsAFailedTurnAndPlainStopIsUntouched(t *testing.T) {
	k := wantType(t, "claude", `{"hook_event_name":"StopFailure","session_id":"s1","prompt_id":"p1","reason":"429 rate_limit"}`, TurnFailed)
	if val(k.SessionID) != "s1" || val(k.TurnID) != "p1" || k.Reason != FailureRateLimit || val(k.Detail) != "429 rate_limit" {
		t.Fatal(k.Reason, val(k.Detail))
	}
	wantType(t, "claude", `{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1"}`, TurnComplete)
}

func TestSubagentStartAndStopClassifyAsAPureSnapshot(t *testing.T) {
	k := wantType(t, "claude", `{"hook_event_name":"SubagentStart","session_id":"s1","agent_id":"a1","agent_type":"general-purpose"}`, SubagentEvent)
	if k.Event != "start" || val(k.AgentID) != "a1" || val(k.AgentType) != "general-purpose" || k.TranscriptPath != nil {
		t.Fatal("start")
	}
	k = wantType(t, "claude", `{"hook_event_name":"SubagentStop","agent_id":"a1","agent_type":"general-purpose","agent_transcript_path":"/tmp/a1.jsonl"}`, SubagentEvent)
	if k.Event != "stop" || val(k.TranscriptPath) != "/tmp/a1.jsonl" {
		t.Fatal("stop")
	}
	k = wantType(t, "claude", `{"hook_event_name":"SubagentStop","session_id":"s1","agent_id":"a1","agent_type":"general-purpose","stop_hook_active":true,"last_assistant_message":"SubagentHandback report"}`, SubagentEvent)
	if k.Event != "stop" || val(k.AgentID) != "a1" || k.Assistant != nil {
		t.Fatal("a blocked-then-retried SubagentStop stays a snapshot and never carries the handback report as the parent's reply")
	}
	wantType(t, "claude", `{"hook_event_name":"TeammateIdle"}`, Ignore)
}

func TestPreCompactClassifiesAsAPureCompactingMarker(t *testing.T) {
	for raw, want := range map[string]Type{
		`{"hook_event_name":"PreCompact","trigger":"auto"}`:   CompactStarting,
		`{"hook_event_name":"PostCompact"}`:                   CompactEnding,
		`{"hook_event_name":"SessionStart","session_id":"s"}`: Identity,
	} {
		if k := wantType(t, "claude", raw, want); k.AgentID != nil || k.AgentType != nil {
			t.Fatal(raw)
		}
	}
	for event, want := range map[string]Type{"PreCompact": CompactStarting, "PostCompact": CompactEnding, "SessionStart": Identity} {
		k := wantType(t, "claude", `{"hook_event_name":"`+event+`","session_id":"sub","agent_id":"subagent-xyz","agent_type":"general-purpose"}`, want)
		if val(k.AgentID) != "subagent-xyz" || val(k.AgentType) != "general-purpose" {
			t.Fatal(event)
		}
	}
}

func TestInterruptIsTheUsersUnlessASubAgentSentIt(t *testing.T) {
	k := wantType(t, "claude", `{"hook_event_name":"Interrupt","session_id":"s","prompt_id":"p","source":"user"}`, UserInterrupt)
	if val(k.PromptID) != "p" || val(k.Source) != "user" {
		t.Fatal("fields")
	}
	wantType(t, "claude", `{"hook_event_name":"Interrupt","session_id":"s","prompt_id":"p","agent_id":"a1"}`, Ignore)
	if !InterruptTargetsTurn(ptr("p"), ptr("p")) || InterruptTargetsTurn(ptr("p"), ptr("q")) || InterruptTargetsTurn(nil, nil) || InterruptTargetsTurn(ptr("p"), nil) {
		t.Fatal("target")
	}
}

func stopFailure(t *testing.T, extra string) HookKind {
	t.Helper()
	return wantType(t, "claude", `{"hook_event_name":"StopFailure","session_id":"s1","prompt_id":"p1"`+extra+`}`, TurnFailed)
}

func TestTheDocumentedErrorValuesMapToTheirReasons(t *testing.T) {
	for e, want := range map[string]FailureReason{
		"authentication_failed": FailureAuth, "oauth_org_not_allowed": FailureAuth, "cloud_credential_error": FailureAuth,
		"account_on_hold": FailurePermanent, "billing_error": FailurePermanent, "invalid_request": FailurePermanent,
		"model_not_found": FailurePermanent, "rate_limit": FailureRateLimit, "server_error": FailureAPI,
		"max_output_tokens": FailureAPI, "unknown": FailureAPI,
	} {
		k := stopFailure(t, `,"error":"`+e+`","last_assistant_message":"API Error: something happened"`)
		if k.Reason != want || val(k.Detail) != "API Error: something happened" {
			t.Error(e, k.Reason, val(k.Detail))
		}
	}
}

func TestAnErrorSentenceWithCancelOrAbortIsNotAUserInterrupt(t *testing.T) {
	k := stopFailure(t, `,"error":"server_error","last_assistant_message":"API Error: request was cancelled upstream, abort"`)
	if k.Reason != FailureAPI {
		t.Fatal(k.Reason)
	}
}

func TestANormalReplyInLastAssistantMessageIsNotShownAsTheError(t *testing.T) {
	k := stopFailure(t, `,"error":"server_error","last_assistant_message":"好的，我已經把測試改完了。\n\n接下來要跑整包檢查。","error_details":"Internal error 500"`)
	if val(k.Detail) != "Internal error 500" {
		t.Fatal(val(k.Detail))
	}
	for _, m := range []string{"API Error: " + strings.Repeat("x", 400), "這是上一段正常回覆，沒有原因的字眼"} {
		if k := stopFailure(t, `,"error":"server_error","last_assistant_message":"`+m+`"`); val(k.Detail) != "server_error" {
			t.Fatal(val(k.Detail))
		}
	}
}

func TestTheShownReasonMasksURLQueriesAndIsCapped(t *testing.T) {
	k := stopFailure(t, `,"error":"server_error","error_details":"Get https://api.example.com/v1/x?token=SECRET123&a=b failed"`)
	if val(k.Detail) != "Get https://api.example.com/v1/x?… failed" {
		t.Fatal(val(k.Detail))
	}
	k = stopFailure(t, `,"error":"server_error","error_details":"`+strings.Repeat("x", 1000)+`"`)
	if n := len([]rune(val(k.Detail))); n != 301 || !strings.HasSuffix(val(k.Detail), "…") {
		t.Fatal(n)
	}
}

func TestATransient429IsNotALimitHitButAnExhaustedQuotaIs(t *testing.T) {
	k := stopFailure(t, `,"error":"rate_limit","last_assistant_message":"API Error: 429 Too Many Requests"`)
	if k.Reason != FailureRateLimit || k.QuotaLine != nil {
		t.Fatal(k.Reason, val(k.QuotaLine))
	}
	k = stopFailure(t, `,"error":"rate_limit","last_assistant_message":"You've hit your usage limit · resets 5pm"`)
	if val(k.QuotaLine) != "You've hit your usage limit · resets 5pm" {
		t.Fatal(val(k.QuotaLine))
	}
}

func TestAnOldPayloadClassifiesAndShowsExactlyAsBefore(t *testing.T) {
	k := stopFailure(t, `,"reason":"429 rate_limit"`)
	if k.Reason != FailureRateLimit || val(k.Detail) != "429 rate_limit" || k.QuotaLine != nil {
		t.Fatal("429")
	}
	if stopFailure(t, `,"reason":"You've hit your usage limit · resets 5pm"`).QuotaLine == nil {
		t.Fatal("banner")
	}
	k = stopFailure(t, `,"error":{"type":"overloaded_error"}`)
	if k.Reason != FailureRateLimit || val(k.Detail) != "overloaded_error" {
		t.Fatal("object")
	}
	if stopFailure(t, `,"reason":"Interrupted by user"`).Reason != FailureInterrupted {
		t.Fatal("interrupt")
	}
	k = stopFailure(t, ``)
	if k.Reason != FailureUnknown || k.Detail != nil || k.QuotaLine != nil {
		t.Fatal("bare")
	}
}

func TestProviderMustMatchTheBotsKind(t *testing.T) {
	for _, c := range []struct {
		provider, kind string
		want           bool
	}{
		{"agy", "agy", true}, {"claude", "agy", false}, {"agy", "claude", false}, {"claude", "claude", true},
		{"Claude", "claude", true}, {"codex", "", true}, {"codex", "claude", false}, {"grok", "codex", false},
	} {
		if ProviderMatchesKind(c.provider, c.kind) != c.want {
			t.Error(c)
		}
	}
}

func TestHookKindNeverPrintsPayloadValues(t *testing.T) {
	secret := "PRIVATE-HOOK-PROMPT-982"
	for _, k := range []HookKind{
		{Type: TurnComplete, SessionID: ptr("session"), Assistant: &secret, User: &secret},
		{Type: TurnFailed, Reason: FailureUnknown, Detail: &secret},
		{Type: Ignore, Why: secret},
	} {
		var logged strings.Builder
		slog.New(slog.NewJSONHandler(&logged, nil)).Info("hook", "kind", k, "ptr", &k, "list", []HookKind{k})
		encoded, err := serdejson.MarshalString(k)
		if err != nil {
			t.Fatal(err)
		}
		for _, out := range []string{fmt.Sprintf("%v %+v %#v %s %v", k, k, k, k, &k), logged.String(), encoded} {
			if strings.Contains(out, secret) {
				t.Fatal(out)
			}
		}
	}
}

func hostWith(name, account string, loggedIn bool) tools.HostTools {
	return tools.HostTools{Identities: map[string]tools.IdentityInfo{
		name: {Name: name, Kind: "claude", LoggedIn: &loggedIn, Account: &account},
	}}
}

func TestRemoteBotUsesRemoteIdentityAccountNotLocalAccount(t *testing.T) {
	table := map[string]tools.HostTools{"local": hostWith("cc1", "local@example.com", true), "remote": hostWith("cc1", "remote@example.com", true)}
	email, warning := ClaudeAccountFromTools(table, "remote", ptr("cc1"))
	if val(email) != "remote@example.com" || warning != nil {
		t.Fatal(val(email), val(warning))
	}
}

func TestLocalIdentityProbeMissDoesNotFallBackToDefaultAccount(t *testing.T) {
	table := map[string]tools.HostTools{"local": hostWith("cc0", "stale@example.com", true)}
	if email, warning := ClaudeAccountFromTools(table, "local", ptr("cc1")); email != nil || warning != nil {
		t.Fatal(val(email), val(warning))
	}
}

func TestDefaultBotDoesNotShowStaleAccountWhenHostSaysLoggedOut(t *testing.T) {
	table := map[string]tools.HostTools{"local": hostWith("cc0", "stale@example.com", false)}
	if email, warning := ClaudeAccountFromTools(table, "local", nil); email != nil || warning != nil {
		t.Fatal(val(email), val(warning))
	}
	email, warning := ClaudeAccountFromTools(table, "local", ptr("cc0"))
	if email != nil || !strings.HasPrefix(val(warning), "身份 cc0 在 local 沒有登入") {
		t.Fatal(val(warning))
	}
}

func TestHookBodyDecodesLikeSerde(t *testing.T) {
	b, err := DecodeHookBody(`{"bot_id":"b","extra":1}`)
	if err != nil || b.Provider != "" || b.Payload != nil || b.ReceivedAt != nil || b.Truncated || b.RunID != nil {
		t.Fatal(b, err)
	}
	out, err := serdejson.MarshalString(b)
	if err != nil || out != `{"bot_id":"b","provider":"","payload":null,"received_at":null,"truncated":false}` {
		t.Fatal(out, err)
	}
	for _, bad := range []string{`{}`, `{"bot_id":null}`, `{"bot_id":"b","provider":null}`, `{"bot_id":"b","truncated":null}`, `{"bot_id":"b","bot_id":"c"}`, `[]`, `{"bot_id":"b"} x`} {
		if _, err := DecodeHookBody(bad); err == nil {
			t.Error("accepted", bad)
		}
	}
	if HookSessionID(map[string]any{"session_id": " ", "sessionId": "s"}) != nil || val(HookSessionID(map[string]any{"thread-id": " t "})) != "t" {
		t.Fatal("session id")
	}
}

func TestNRRelayLegacyNameOnlySpoolIsUnknown(t *testing.T) {
	wantType(t, "claude", `{"hook_event_name":"AmRelayAnnounce","to_agent":"old-name","text":"不能以舊名猜測這句話的收件身份"}`, Ignore)
}
