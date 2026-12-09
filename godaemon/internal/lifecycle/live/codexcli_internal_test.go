package live

import "testing"

const (
	changedLine     = "• Model changed to gpt-6-astra high fast for this session only"
	unavailableLine = "■ Model 'nosuchmodel' is unavailable. Use /model to see available models."
	badLevelLine    = "■ Reasoning level 'bogus' is unavailable for gpt-6-astra. Available: low, medium, high, xhigh, max, ultra."
	badSpeedLine    = "■ Speed 'turbo' is unavailable for gpt-6-astra. Available: standard, flex, priority."
	badArgLine      = "■ Unexpected argument 'high'. Use '--reasoning=<level>' or '--speed=<tier>'."
)

func TestOneshotAnswersAreToldApart(t *testing.T) {
	for _, c := range []struct {
		line string
		kind ModelResponse
	}{
		{changedLine, ModelChanged},
		{"• Model changed to gpt-6-astra medium flex for this session only", ModelChanged},
		{unavailableLine, ModelRejected},
		{badLevelLine, ModelRejected},
		{badSpeedLine, ModelRejected},
		{badArgLine, ModelRejected},
	} {
		got := modelResponses("  " + c.line + "\n\n› Ask Codex to do anything\n")
		want := []modelReply{{Kind: c.kind, Line: c.line}}
		if len(got) != 1 || got[0] != want[0] {
			t.Errorf("%q: got %+v, want %+v", c.line, got, want)
		}
	}
	if n := modelResponses("• Model changed to gpt-6-astra high\n■ something else broke\n  > ■ Unexpected argument"); len(n) != 0 {
		t.Fatalf("unrelated lines must not count: %+v", n)
	}
	before := modelResponses(changedLine + "\n")
	if _, ok := newModelResponse(before, before); ok {
		t.Fatal("an unchanged screen has no new response")
	}
	if k, ok := newModelResponse(before, modelResponses(changedLine+"\n"+changedLine+"\n")); !ok || k != ModelChanged {
		t.Fatal("the same text appearing again is a new response")
	}
	if k, ok := newModelResponse(before, modelResponses(changedLine+"\n"+unavailableLine+"\n")); !ok || k != ModelRejected {
		t.Fatal("a new rejection after an old success is the new response")
	}
}
