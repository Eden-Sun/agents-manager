package screen

import (
	"strings"
	"testing"
)

func TestLastPromptEchoTextTakesTheWrappedContinuation(t *testing.T) {
	screen := "❯ 請直接呼叫 AskUserQuestion 工具問我兩題：第二題 header『功能』請設 multiSelect:\n  true，四個選項：『站內搜尋』『SEO 是主要目的』。問完就停著等我回答。\n  ⎿  You've reached your Fable limit. Run /usage-credits to continue.\n\n✻ Worked for 0s · done 5:08 PM\n"
	got, ok := LastPromptEchoText("claude", screen)
	if !ok {
		t.Fatal("no echo")
	}
	if !strings.HasPrefix(got, "請直接呼叫 AskUserQuestion") {
		t.Fatalf("first row lost: %q", got)
	}
	if !strings.Contains(got, "問完就停著等我回答。") {
		t.Fatalf("wrapped half lost: %q", got)
	}
	if strings.Contains(got, "Fable limit") {
		t.Fatalf("⎿ output taken as prompt: %q", got)
	}
}

func TestAShortEchoRowHasNoContinuation(t *testing.T) {
	if echoRowIsFull("❯ echo 2") || echoRowIsFull("› 幫我看一下這個 bug") {
		t.Fatal("short echo marked full")
	}
	if !echoRowIsFull("❯ 請直接呼叫 AskUserQuestion 工具問我兩題：第二題 header『功能』請設 multiSelect:") {
		t.Fatal("full echo not marked full")
	}
}

func TestEchoContinuationStopsAtAnythingThatIsNotTheSameSentence(t *testing.T) {
	for _, l := range []string{"⏺ 我看了一下", "done", "  ⎿  結果", "  ⏺ 回覆", "  ✻ Worked for 0s", "  │ box", "  ╭─────", "   ", "  ❯ 第二句"} {
		if _, ok := echoContinuation("claude", l); ok {
			t.Fatalf("%q read as continuation", l)
		}
	}
	if got, ok := echoContinuation("claude", "  第二半句"); !ok || got != "第二半句" {
		t.Fatalf("continuation %q ok=%v", got, ok)
	}
}

func TestLastPromptEchoTextStripsGrokDecor(t *testing.T) {
	screen := "❯ Reply with GROK-OK                    2:09 AM   █\n     GROK-OK\n"
	if got, ok := LastPromptEchoText("grok", screen); !ok || got != "Reply with GROK-OK" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestLastPromptEchoTextIsNoneWithoutAnEcho(t *testing.T) {
	for _, c := range []struct{ kind, text string }{
		{"claude", "⏺ orphaned reply\n"},
		{"claude", "❯\n"},
		{"claude", "❯    \n"},
		{"unknown", "❯ hello\n"},
	} {
		if got, ok := LastPromptEchoText(c.kind, c.text); ok {
			t.Fatalf("%s %q: got %q", c.kind, c.text, got)
		}
	}
}

func TestLastPromptEchoTextReadsWhatTheUserTyped(t *testing.T) {
	if got, ok := LastPromptEchoText("claude", twoTurns); !ok || got != "echo 2" {
		t.Fatalf("claude two turns: %q ok=%v", got, ok)
	}
	if got, ok := LastPromptEchoText("claude", notLoggedIn); !ok || got != "echo 1" {
		t.Fatalf("claude not logged in: %q ok=%v", got, ok)
	}
	if got, ok := LastPromptEchoText("codex", "› 幫我看一下這個 bug\n  thinking…\n"); !ok || got != "幫我看一下這個 bug" {
		t.Fatalf("codex: %q ok=%v", got, ok)
	}
}

func TestAnUnknownSpinnerGlyphNeverReachesAMessage(t *testing.T) {
	if got, ok := clean(t, "claude", "❯ go\n✛ Generating… (4s · thinking)\n"); ok {
		t.Fatalf("spinner row became message: %q", got)
	}
}

func TestBannerUntouchedOnWideAndNarrowPanes(t *testing.T) {
	banner := readFixture(t, "codex-0.159.3-security-setup-banner.txt")
	narrow := "› Reply with exactly: CODEX OK\n\n\n• CODEX OK\n\n  done 3:00 AM\n\n\n  Set up security for Daybreak mode\n  Set up Advanced Account Security with a\n  hardware security key. Already Persona-\n  verified? Add your key before October 15 to\n  skip re-verification. You can keep using\n  Codex while you finish setup.\n\n› 1. Set up security\n\n  Press a number to choose · esc to dismiss ·\n  type to continue\n\n› Ask Codex to do anything\n\n  gpt-6.1-sol default · /tmp/x\n"
	for name, screen := range map[string]string{"wide": banner, "narrow": narrow} {
		if got, ok := ExtractReply("codex", screen, nil); !ok || got != "CODEX OK" {
			t.Fatalf("%s extract %q ok=%v", name, got, ok)
		}
		if got, ok := LastPromptEchoText("codex", screen); !ok || got != "Reply with exactly: CODEX OK" {
			t.Fatalf("%s echo %q ok=%v", name, got, ok)
		}
		cleaned, _ := clean(t, "codex", screen)
		for _, chrome := range []string{"Daybreak", "Advanced Account Security", "Set up security", "Press a number", "type to continue"} {
			if strings.Contains(cleaned, chrome) {
				t.Fatalf("%s: banner in clean %q", name, cleaned)
			}
		}
		if !strings.Contains(cleaned, "CODEX OK") {
			t.Fatalf("%s: reply missing %q", name, cleaned)
		}
	}
}
