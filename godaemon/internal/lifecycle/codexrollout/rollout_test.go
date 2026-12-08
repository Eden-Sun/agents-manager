package codexrollout

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func rolloutUserMsg(at, text string) string {
	s, err := serdejson.MarshalString(map[string]any{
		"type":      "response_item",
		"timestamp": at,
		"payload": map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{
				map[string]any{"type": "input_text", "text": text},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return s
}

func rolloutTaskComplete(at, reply string) string {
	s, err := serdejson.MarshalString(map[string]any{
		"type":      "event_msg",
		"timestamp": at,
		"payload": map[string]any{
			"type":               "task_complete",
			"last_agent_message": reply,
		},
	})
	if err != nil {
		panic(err)
	}
	return s
}

func TestNativeTaskCompleteErrorRequiresMatchingNativeBoundaries(t *testing.T) {
	start, _ := serdejson.MarshalString(map[string]any{
		"type":      "event_msg",
		"timestamp": "2026-10-25T01:00:00Z",
		"payload":   map[string]any{"type": "task_started", "turn_id": "native-a"},
	})
	prompt, _ := serdejson.MarshalString(map[string]any{
		"type":      "response_item",
		"timestamp": "2026-10-25T01:00:01Z",
		"payload": map[string]any{
			"type":    "message",
			"role":    "user",
			"content": []any{map[string]any{"type": "input_text", "text": "test prompt"}},
		},
	})
	completeMap := map[string]any{
		"type":      "event_msg",
		"timestamp": "2026-10-25T01:00:02Z",
		"payload": map[string]any{
			"type":               "task_complete",
			"turn_id":            "native-a",
			"last_agent_message": nil,
			"error": map[string]any{
				"message":          "Access to this deployment ended.",
				"codex_error_info": "model_not_found",
			},
		},
	}
	complete, _ := serdejson.MarshalString(completeMap)
	logStr := start + "\n" + prompt + "\n" + complete
	got, ok := CodexOutcomeForTurn(logStr, []string{"test prompt"}, "2026-10-25T00:59:59Z")
	want := NativeOutcome{
		Kind:     NativeOutcomeError,
		NativeID: "native-a",
		Message:  "Access to this deployment ended.",
	}
	if !ok || got != want {
		t.Fatalf("got %+v,%v want %+v,true", got, ok, want)
	}

	completeMap["payload"].(map[string]any)["turn_id"] = "native-b"
	wrongComplete, _ := serdejson.MarshalString(completeMap)
	wrong := start + "\n" + prompt + "\n" + wrongComplete
	if _, ok := CodexOutcomeForTurn(wrong, []string{"test prompt"}, "2026-10-25T00:59:59Z"); ok {
		t.Fatal("expected wrong turn_id to return false")
	}

	completeMap["payload"].(map[string]any)["turn_id"] = "native-a"
	completeMap["payload"].(map[string]any)["last_agent_message"] = "Access to this deployment ended."
	withReply, _ := serdejson.MarshalString(completeMap)
	combined := start + "\n" + prompt + "\n" + withReply
	if r, ok := CodexReplyForTurn(combined, []string{"test prompt"}, "2026-10-25T00:59:59Z"); !ok || r != "Access to this deployment ended." {
		t.Fatalf("got %q,%v", r, ok)
	}
	got2, ok2 := CodexOutcomeForTurn(combined, []string{"test prompt"}, "2026-10-25T00:59:59Z")
	want2 := NativeOutcome{
		Kind:     NativeOutcomeError,
		NativeID: "native-a",
		Message:  "Access to this deployment ended.",
		Reply:    "Access to this deployment ended.",
		HasReply: true,
	}
	if !ok2 || got2 != want2 {
		t.Fatalf("got %+v,%v want %+v,true", got2, ok2, want2)
	}
}

func TestTurnReplyMatchesCompletedTurn(t *testing.T) {
	logStr := rolloutUserMsg("2026-10-25T01:00:00Z", "hello") + "\n" +
		rolloutTaskComplete("2026-10-25T01:00:05Z", "world")
	if got, ok := CodexReplyForTurn(logStr, []string{"hello"}, "2026-10-25T00:59:50Z"); !ok || got != "world" {
		t.Fatalf("got %q,%v want world,true", got, ok)
	}
}

func TestTurnReplyRejectsPreviousTurnReplyWhenCurrentTurnMissing(t *testing.T) {
	logStr := rolloutUserMsg("2026-10-25T01:00:00Z", "turn 1 prompt") + "\n" +
		rolloutTaskComplete("2026-10-25T01:00:05Z", "turn 1 reply") + "\n" +
		rolloutUserMsg("2026-10-25T01:05:00Z", "turn 2 prompt")
	if _, ok := CodexReplyForTurn(logStr, []string{"turn 2 prompt"}, "2026-10-25T01:04:50Z"); ok {
		t.Fatal("expected none for turn 2")
	}
	if _, ok := CodexReplyForTurn(logStr, []string{"turn 1 prompt"}, "2026-10-25T00:59:50Z"); ok {
		t.Fatal("expected none for turn 1 after turn 2")
	}
}

func TestTurnReplyRejectsDuplicateSentFromPreviousTurnBeforeSince(t *testing.T) {
	logStr := rolloutUserMsg("2026-10-25T01:00:00Z", "any updates") + "\n" +
		rolloutTaskComplete("2026-10-25T01:00:05Z", "old update reply")
	if _, ok := CodexReplyForTurn(logStr, []string{"any updates"}, "2026-10-25T01:05:00Z"); ok {
		t.Fatal("expected none before since")
	}
	if _, ok := CodexReplyForTurn(logStr, []string{"any updates"}, "invalid-time"); ok {
		t.Fatal("expected none for invalid-time")
	}
}

func TestTurnSinceAcceptsAPromptLoggedJustBeforeDelivery(t *testing.T) {
	since := TurnSince("2026-10-25T07:12:50.000Z", strPtr("2026-10-25T07:12:51.920Z"))
	logStr := rolloutUserMsg("2026-10-25T07:12:50.788Z", "notice") + "\n" +
		rolloutTaskComplete("2026-10-25T07:13:19.336Z", "done")
	if got, ok := CodexReplyForTurn(logStr, []string{"notice"}, since); !ok || got != "done" {
		t.Fatalf("got %q,%v want done,true", got, ok)
	}
}

func TestTurnSinceRejectsAPreviousSamePromptInsideTheSlackButBeforeCreation(t *testing.T) {
	since := TurnSince("2026-10-25T01:05:00.000Z", strPtr("2026-10-25T01:05:01.000Z"))
	if since != "2026-10-25T01:05:00.000Z" {
		t.Fatalf("since = %q", since)
	}
	logStr := rolloutUserMsg("2026-10-25T01:04:58Z", "any updates") + "\n" +
		rolloutTaskComplete("2026-10-25T01:04:59Z", "old reply")
	if _, ok := CodexReplyForTurn(logStr, []string{"any updates"}, since); ok {
		t.Fatal("expected none")
	}
}

func TestTurnSinceFallsBackToCreatedAtWithoutDelivery(t *testing.T) {
	if got := TurnSince("2026-10-25T01:05:00.000Z", nil); got != "2026-10-25T01:05:00.000Z" {
		t.Fatalf("got %q", got)
	}
	if got := TurnSince("2026-10-25T01:05:00.000Z", strPtr("not-a-time")); got != "2026-10-25T01:05:00.000Z" {
		t.Fatalf("got %q", got)
	}
}

func TestTurnReplyRejectsMidTurnWithoutTaskComplete(t *testing.T) {
	logStr := rolloutUserMsg("2026-10-25T01:00:00Z", "in progress prompt")
	if _, ok := CodexReplyForTurn(logStr, []string{"in progress prompt"}, "2026-10-25T00:59:50Z"); ok {
		t.Fatal("expected none")
	}
}

func TestLatestReplySinceRespectsTimeAndInterruption(t *testing.T) {
	logStr := rolloutUserMsg("2026-10-25T01:00:00Z", "q1") + "\n" +
		rolloutTaskComplete("2026-10-25T01:00:05Z", "reply 1") + "\n" +
		rolloutUserMsg("2026-10-25T01:05:00Z", "q2")
	if _, ok := CodexLatestReplySince(logStr, "2026-10-25T01:01:00Z"); ok {
		t.Fatal("expected none after 01:01:00Z")
	}
	if _, ok := CodexLatestReplySince(logStr, "2026-10-25T00:55:00Z"); ok {
		t.Fatal("expected none because q2 followed task_complete")
	}
}
