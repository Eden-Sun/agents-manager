package live

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const (
	oneshotChanged     = "• Model changed to gpt-6-astra high fast for this session only"
	oneshotUnavailable = "■ Model 'nosuchmodel' is unavailable. Use /model to see available models."
	oneshotBadLevel    = "■ Reasoning level 'bogus' is unavailable for gpt-6-astra. Available: low, medium, high, xhigh, max, ultra."
	oneshotBadSpeed    = "■ Speed 'turbo' is unavailable for gpt-6-astra. Available: standard, flex, priority."
	oneshotBadArg      = "■ Unexpected argument 'high'. Use '--reasoning=<level>' or '--speed=<tier>'."
	oneshotBefore      = "  gpt-5.6-sol low · ~/project/agents-manager · Context 3% used · 5h 10% left"
	oneshotVersion     = "0.164.0"
)

func oneshotWithFooter(fixture, footer string) string {
	lines := strings.Split(fixture, "\n")
	lines = lines[:len(lines)-2]
	return strings.Join(lines, "\n") + "\n" + footer + "\n"
}

func oneshotIdle(t *testing.T, footer string) string {
	t.Helper()
	return oneshotWithFooter(fixtureText(t, "codex-0.155-idle.ansi"), footer)
}

func oneshotResidue(t *testing.T, footer string) string {
	t.Helper()
	return oneshotWithFooter(fixtureText(t, "codex-0.155-draft.ansi"), footer)
}

type oneshotDone struct {
	res   CodexRuntime
	err   error
	typed []string
	keys  []string
}

func runOneshot(t *testing.T, bot Settings, fields []string, version, defaultEffort, beforeFooter, after string) oneshotDone {
	t.Helper()
	before := oneshotIdle(t, beforeFooter)
	tui := &scriptedTUI{reads: map[string][]readStep{"p": {
		{text: before}, {text: before}, {text: before}, {text: before}, {text: after},
	}}}
	a := testApplier(tui)
	rt, err := a.Apply(context.Background(), "p", bot, boolPtr(false), fields, version, defaultEffort)
	var typed, keys []string
	for _, s := range tui.sent {
		if strings.HasPrefix(s, "text ") {
			typed = append(typed, strings.TrimPrefix(s, "text "))
		} else {
			keys = append(keys, strings.TrimPrefix(s, "key "))
		}
	}
	return oneshotDone{res: rt, err: err, typed: typed, keys: keys}
}

func TestASupportedCodexAppliesModelEffortAndSpeedInOneLineAndReadsTheStatusLineBack(t *testing.T) {
	after := "  " + oneshotChanged + "\n" + oneshotIdle(t, "  GPT-6-Astra high fast · ~/project/agents-manager · Context 3% used · 5h 10% left")
	d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high", Fast: true}, []string{"model", "effort", "fast"}, oneshotVersion, "", oneshotBefore, after)
	if d.err != nil || d.res != (CodexRuntime{Model: "gpt-6-astra", Effort: "high", Fast: true}) {
		t.Fatalf("res=%+v err=%v", d.res, d.err)
	}
	if want := []string{"/model gpt-6-astra --reasoning=high --speed=priority"}; !reflect.DeepEqual(d.typed, want) {
		t.Fatalf("typed = %v, want %v", d.typed, want)
	}
	if want := []string{"Enter"}; !reflect.DeepEqual(d.keys, want) {
		t.Fatalf("keys = %v, want %v", d.keys, want)
	}
}

func TestTheSameModelWithAnUnsetEffortNamesTheDefaultEffortAndTheReadbackMustMatchIt(t *testing.T) {
	same := "  gpt-6.1-sol high · ~/project/agents-manager · Context 3% used · 5h 10% left"
	ok := "  " + strings.Replace(oneshotChanged, "astra high fast", "sol low", 1) + "\n" + oneshotIdle(t, "  GPT-6.1-Sol low · ~/project/agents-manager · Context 3% used · 5h 10% left")
	d := runOneshot(t, Settings{Model: "gpt-6.1-sol"}, []string{"effort"}, oneshotVersion, "low", same, ok)
	if d.err != nil || d.res != (CodexRuntime{Model: "gpt-6.1-sol", Effort: "low"}) {
		t.Fatalf("res=%+v err=%v", d.res, d.err)
	}
	if want := []string{"/model gpt-6.1-sol --reasoning=low --speed=standard"}; !reflect.DeepEqual(d.typed, want) {
		t.Fatalf("typed = %v, want %v", d.typed, want)
	}
	stillHigh := "  " + strings.Replace(oneshotChanged, "astra high fast", "sol high", 1) + "\n" + oneshotIdle(t, same)
	d = runOneshot(t, Settings{Model: "gpt-6.1-sol"}, []string{"effort"}, oneshotVersion, "low", same, stillHigh)
	if d.err != ReasonReadbackEffort {
		t.Fatalf("err = %v, want readback_effort_mismatch", d.err)
	}
}

func TestAnUnsetEffortWithoutAKnownDefaultUsesTheMenuDefaultRow(t *testing.T) {
	d := runOneshot(t, Settings{Model: "gpt-6.1-sol"}, []string{"model", "effort"}, oneshotVersion, "", oneshotBefore, oneshotIdle(t, oneshotBefore))
	if want := []string{"/model"}; !reflect.DeepEqual(d.typed, want) {
		t.Fatalf("typed = %v, want %v", d.typed, want)
	}
	if d.err != ReasonPickerFailed {
		t.Fatalf("err = %v, want picker_failed", d.err)
	}
}

func TestARejectedOneLineCommandFailsTheApplyAndNeverRetriesThroughTheMenus(t *testing.T) {
	for _, rejection := range []string{oneshotUnavailable, oneshotBadLevel, oneshotBadSpeed, oneshotBadArg} {
		after := "  " + rejection + "\n" + oneshotIdle(t, oneshotBefore)
		d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high"}, []string{"model"}, oneshotVersion, "low", oneshotBefore, after)
		if d.err != ReasonOneshotRejected {
			t.Fatalf("%s: err = %v", rejection, d.err)
		}
		if len(d.typed) != 1 {
			t.Fatalf("%s: a rejected command stops; typed = %v", rejection, d.typed)
		}
		if want := []string{"Enter"}; !reflect.DeepEqual(d.keys, want) {
			t.Fatalf("%s: keys = %v", rejection, d.keys)
		}
	}
}

func TestAScreenThatDidNotChangeAtAllFallsBackToTheMenusExactlyOnce(t *testing.T) {
	d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high"}, []string{"model"}, oneshotVersion, "", oneshotBefore, oneshotIdle(t, oneshotBefore))
	if d.err != ReasonPickerFailed {
		t.Fatalf("err = %v, want picker_failed", d.err)
	}
	if want := []string{"/model gpt-6-astra --reasoning=high --speed=standard", "/model"}; !reflect.DeepEqual(d.typed, want) {
		t.Fatalf("typed = %v, want %v", d.typed, want)
	}
}

func TestEveryFailureExitAfterSendingReportsAComposerThatIsNotEmpty(t *testing.T) {
	changed := "  " + oneshotChanged + "\n"
	cases := []struct {
		name  string
		after string
		want  Reason
	}{
		{"hidden", changed + oneshotWithFooter(fixtureText(t, "codex-0.155-draft.ansi"), "") + "\n  M A X\n", ReasonOneshotResidue},
		{"mismatch", changed + oneshotResidue(t, "  GPT-6-Astra low · ~/project/agents-manager · Context 3% used · 5h 10% left"), ReasonOneshotResidue},
		{"no-answer", oneshotResidue(t, oneshotBefore), ReasonOneshotResidue},
		{"hidden-empty", changed + oneshotWithFooter(fixtureText(t, "codex-0.155-idle.ansi"), "") + "\n  M A X\n", ReasonOneshotUnverified},
	}
	for _, c := range cases {
		d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high"}, []string{"model", "effort"}, oneshotVersion, "", oneshotBefore, c.after)
		if d.err != c.want {
			t.Fatalf("%s: err = %v, want %v", c.name, d.err, c.want)
		}
		if len(d.typed) != 1 {
			t.Fatalf("%s: no typing after the failure; typed = %v", c.name, d.typed)
		}
	}
	mismatchEmpty := changed + oneshotIdle(t, "  GPT-6-Astra low · ~/project/agents-manager · Context 3% used · 5h 10% left")
	d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high"}, []string{"model", "effort"}, oneshotVersion, "", oneshotBefore, mismatchEmpty)
	if d.err != ReasonReadbackEffort {
		t.Fatalf("empty composer reports the readback reason: %v", d.err)
	}
}

func TestAnyNewLineOnTheScreenAfterSendingIsNeverTakenForAnUnknownSyntax(t *testing.T) {
	withNote := oneshotIdle(t, oneshotBefore) + "  (something new on screen)\n"
	d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high"}, []string{"model"}, oneshotVersion, "", oneshotBefore, withNote)
	if d.err != ReasonOneshotUnverified {
		t.Fatalf("err = %v, want unverified", d.err)
	}
	if len(d.typed) != 1 {
		t.Fatalf("no fallback typing: %v", d.typed)
	}
	if !HasNewNonblankLine("a\nb\n", "a\nb\nb\n") {
		t.Fatal("the same line appearing once more counts as new")
	}
	if HasNewNonblankLine("a\n\n  b  \n", "b\na\n\n") {
		t.Fatal("blank lines and reordering are not new")
	}
}

func TestASlowAnswerWhenTheTargetIsAlreadyReachedIsNeverResentThroughTheMenus(t *testing.T) {
	atTarget := "  gpt-6-astra high fast · ~/project/agents-manager · Context 3% used · 5h 10% left"
	d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high", Fast: true}, []string{"model", "effort", "fast"}, oneshotVersion, "", atTarget, oneshotIdle(t, atTarget))
	if d.err != ReasonOneshotUnverified {
		t.Fatalf("err = %v", d.err)
	}
	if len(d.typed) != 1 {
		t.Fatalf("no menu fallback: typed = %v", d.typed)
	}
	control := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high", Fast: true}, []string{"model", "effort", "fast"}, oneshotVersion, "", oneshotBefore, oneshotIdle(t, oneshotBefore))
	if len(control.typed) != 2 {
		t.Fatalf("the control case does fall back: typed = %v", control.typed)
	}
}

func TestALineThatTurnedIntoAPromptIsNeverFollowedByMoreTyping(t *testing.T) {
	after := "› /model gpt-6-astra --reasoning=high --speed=standard\n• Working (1s • esc to interrupt)\n" + oneshotIdle(t, oneshotBefore)
	d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high"}, []string{"model"}, oneshotVersion, "", oneshotBefore, after)
	if d.err != ReasonOneshotBecamePrompt {
		t.Fatalf("err = %v", d.err)
	}
	if len(d.typed) != 1 {
		t.Fatalf("typed = %v", d.typed)
	}
}

func TestAnOlderOrUnseenCodexKeepsTheMenuPathAndNeverTypesArguments(t *testing.T) {
	for _, version := range []string{"", "0.163.2", "0.162.1"} {
		d := runOneshot(t, Settings{Model: "gpt-6-astra", Effort: "high", Fast: true}, []string{"model", "effort", "fast"}, version, "low", oneshotBefore, oneshotIdle(t, oneshotBefore))
		if d.err != ReasonPickerFailed {
			t.Fatalf("%q: err = %v", version, d.err)
		}
		if want := []string{"/model"}; !reflect.DeepEqual(d.typed, want) {
			t.Fatalf("%q: typed = %v, want %v", version, d.typed, want)
		}
	}
}
