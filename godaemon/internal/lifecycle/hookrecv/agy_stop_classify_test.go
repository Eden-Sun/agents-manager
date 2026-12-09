package hookrecv

import "testing"

func TestANormalAgyStopIsATurnWithTheReplyTheHookProcessReadAndNoDedupKey(t *testing.T) {
	t.Parallel()
	k := wantType(t, "agy", agyStop(`"transcriptPath":"/h/brain/c-1/.system_generated/logs/transcript_full.jsonl","lastAssistantMessage":"OK","lastUserMessage":"say OK","fullyIdle":true`), TurnComplete)
	if val(k.SessionID) != "c-1" || k.TurnID != nil {
		t.Fatal("the conversation is the session and no turn id dedups the stop", val(k.SessionID), val(k.TurnID))
	}
	if tp := val(k.TranscriptPath); len(tp) < len("transcript_full.jsonl") || tp[len(tp)-len("transcript_full.jsonl"):] != "transcript_full.jsonl" {
		t.Fatal("the transcript path is kept", tp)
	}
	if val(k.Assistant) != "OK" || val(k.User) != "say OK" {
		t.Fatal("the reply and the user text are read", val(k.Assistant), val(k.User))
	}
	cases := []struct{ extra, user string }{
		{`"lastUserMessage":"from transcript","lastUserInput":"from stdin"`, "from transcript"},
		{`"lastUserMessage":"","lastUserInput":"from stdin"`, "from stdin"},
		{`"lastUserInput":"only input"`, "only input"},
		{`"last_user_input":"snake case input"`, "snake case input"},
	}
	for _, c := range cases {
		k := wantType(t, "agy", agyStop(`"lastAssistantMessage":"OK",`+c.extra), TurnComplete)
		if val(k.User) != c.user {
			t.Fatal("the user text prefers lastUserMessage, then lastUserInput", c.extra, val(k.User))
		}
	}
	if k := wantType(t, "agy", agyStop(`"lastAssistantMessage":"OK","lastUserInput":12345`), TurnComplete); k.User != nil {
		t.Fatal("a non-string lastUserInput is ignored", val(k.User))
	}
	wantType(t, "agy", agyStop(`"terminationReason":"model_stop"`), TurnComplete)
	wantType(t, "agy", agyStop(`"terminationReason":"SOMETHING_NEW"`), TurnComplete)
}
