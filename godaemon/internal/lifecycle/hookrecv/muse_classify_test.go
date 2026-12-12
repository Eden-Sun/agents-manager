package hookrecv

import "testing"

const (
	museSession = "01a265dc-0c80-7863-bd76-13b0a3b82700"
	museTurn    = "01a265dc-2d9d-7aa2-9fc2-67e906bf7b10"
)

func museHook(t *testing.T, event string, extra string) any {
	t.Helper()
	raw := `{"hook_event_name":"` + event + `","session_id":"` + museSession + `","turn_id":"` + museTurn + `","transcript_path":null` + extra + `}`
	return decode(t, raw)
}

func TestMuseSessionStartBindsTheNativeSessionWithoutATranscript(t *testing.T) {
	k := Classify("muse", decode(t, `{"hook_event_name":"SessionStart","model":"muse-spark-1.3","model_provider":"meta","permission_mode":"default","session_id":"`+museSession+`","source":"startup","transcript_path":null}`))
	if k.Type != Identity || k.SessionID == nil || *k.SessionID != museSession {
		t.Fatalf("kind=%v session=%v", k, k.SessionID)
	}
	if k.TranscriptPath != nil || k.AgentID != nil || k.AgentType != nil {
		t.Fatalf("a muse identity carries no transcript or agent: %+v", k)
	}
}

func TestMuseMainStopCompletesTheTurnWithTheLastAssistantMessage(t *testing.T) {
	k := Classify("muse", museHook(t, "Stop", `,"last_assistant_message":"You chose Red.","stop_hook_active":false`))
	if k.Type != TurnComplete || k.SessionID == nil || *k.SessionID != museSession {
		t.Fatalf("kind=%v", k)
	}
	if k.TurnID == nil || *k.TurnID != museTurn {
		t.Fatalf("the stop must name its turn by turn_id: %v", k.TurnID)
	}
	if k.Assistant == nil || *k.Assistant != "You chose Red." || k.User != nil || k.TranscriptPath != nil {
		t.Fatalf("assistant=%v user=%v transcript=%v", k.Assistant, k.User, k.TranscriptPath)
	}
}

func TestMuseAnActiveStopHookContinuationIsNotATurnEnd(t *testing.T) {
	k := Classify("muse", museHook(t, "Stop", `,"last_assistant_message":"x","stop_hook_active":true`))
	if k.Type != Ignore || k.Why != "stop_hook_active" {
		t.Fatalf("kind=%v why=%q", k.Type, k.Why)
	}
}

func TestMuseObservationEventsAreIgnoredByName(t *testing.T) {
	for _, event := range []string{"UserPromptSubmit", "Notification", "SessionEnd", "PostLLMCall"} {
		k := Classify("muse", museHook(t, event, ""))
		if k.Type != Ignore || k.Why != event {
			t.Fatalf("%s: kind=%v why=%q", event, k.Type, k.Why)
		}
	}
}

func TestMuseStopFailureClosesTheTurnAsFailedWithItsTurnID(t *testing.T) {
	k := Classify("muse", museHook(t, "StopFailure", `,"error":"rate_limit"`))
	if k.Type != TurnFailed || k.SessionID == nil || *k.SessionID != museSession {
		t.Fatalf("kind=%v", k)
	}
	if k.TurnID == nil || *k.TurnID != museTurn {
		t.Fatalf("turn=%v", k.TurnID)
	}
	if k.Reason != FailureRateLimit {
		t.Fatalf("reason=%v", k.Reason)
	}
}

func TestMuseInterruptTargetsTheTurnByItsTurnID(t *testing.T) {
	k := Classify("muse", museHook(t, "Interrupt", `,"source":"user"`))
	if k.Type != UserInterrupt || k.SessionID == nil || *k.SessionID != museSession {
		t.Fatalf("kind=%v", k)
	}
	if k.PromptID == nil || *k.PromptID != museTurn {
		t.Fatalf("prompt=%v", k.PromptID)
	}
	if k.Source == nil || *k.Source != "user" {
		t.Fatalf("source=%v", k.Source)
	}
}

func TestMuseToolAndSubagentEventsNeverTouchATurn(t *testing.T) {
	for _, event := range []string{"SubagentStart", "SubagentStop", "PreToolUse", "PostToolUse", "PreLLMCall", "PostToolBatch", "ToolUseStart"} {
		k := Classify("muse", museHook(t, event, `,"tool_name":"bash"`))
		if k.Type != Ignore || k.Why != event {
			t.Fatalf("%s must be ignored for a muse turn, got %v why=%q", event, k.Type, k.Why)
		}
	}
}
