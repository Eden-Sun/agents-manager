package composer

import (
	"os"
	"strings"
	"testing"
)

func TestTheRealEmptyComposersOfEveryProviderAreEmpty(t *testing.T) {
	if BoxStateFor("grok", grokScreen) != BoxEmpty {
		t.Fatal("grok screen")
	}
	if BoxStateFor("grok", grokScreenNarrow) != BoxEmpty {
		t.Fatal("grok narrow screen")
	}
	if BoxStateFor("grok", grokAwaiting) != BoxEmpty {
		t.Fatal("grok awaiting (box cut to its bottom frame)")
	}
	if BoxStateFor("codex", codexIdleSplash) != BoxNonEmpty {
		t.Fatal("plain-text codex placeholder is text")
	}
	if BoxStateFor("codex", codexStartup) != BoxNonEmpty {
		t.Fatal("plain-text codex startup placeholder is text")
	}
	styled := strings.Replace(codexIdleSplash, "› Ask Codex to do anything", codexPlaceholderAnsi, 1)
	if BoxStateFor("codex", styled) != BoxEmpty {
		t.Fatal("styled codex placeholder is empty")
	}
	if BoxStateFor("claude", thinkingOnly) != BoxEmpty {
		t.Fatal("claude thinking-only screen")
	}
	if BoxStateFor("claude", claudeUnsentPrompt) != BoxNonEmpty {
		t.Fatal("claude unsent prompt")
	}
	for name, s := range map[string]string{
		"auto": agyIdleSplashAuto, "auto-ansi": agyIdleSplashAutoAnsi,
		"accept-edits": agyIdleSplashAcceptEdits, "plan": agyIdleSplashPlan,
		"best-of-n": agyIdleSplashBestOfN, "default": agyIdleSplashDefault,
	} {
		if BoxStateFor("agy", s) != BoxEmpty {
			t.Fatalf("agy %s", name)
		}
	}
	if _, ok := ComposerText("agy", agyIdleSplashAuto); ok {
		t.Fatal("agy auto placeholder read as text")
	}
	if _, ok := ComposerText("agy", agyIdleSplashAutoAnsi); ok {
		t.Fatal("agy auto ansi placeholder read as text")
	}
	if _, ok := ComposerTextWhole("agy", agyIdleSplashAuto); ok {
		t.Fatal("agy auto placeholder read as whole text")
	}
}

func TestTypedTextIdenticalToAPlaceholderIsNotEmpty(t *testing.T) {
	typed := "\x1b[0m\x1b[1m›\x1b[0m Ask Codex to do anything"
	s := strings.Replace(codexIdleSplash, "› Ask Codex to do anything", typed, 1)
	if BoxStateFor("codex", s) != BoxNonEmpty {
		t.Fatal("bold typed placeholder text")
	}
	half := "›\x1b[0m \x1b[2mAsk Codex\x1b[22m to do anything"
	s = strings.Replace(codexIdleSplash, "› Ask Codex to do anything", half, 1)
	if BoxStateFor("codex", s) != BoxNonEmpty {
		t.Fatal("half-dim typed placeholder")
	}
}

func TestARealComposerWithTypedTextIsNotEmpty(t *testing.T) {
	grokTyped := strings.Replace(grokScreen, "│ ❯                                                                        │", "│ ❯ 我在打字                                                               │", 1)
	if BoxStateFor("grok", grokTyped) != BoxNonEmpty {
		t.Fatal("grok typed")
	}
	codexTyped := strings.Replace(codexIdleSplash, "› Ask Codex to do anything", "› Ask Codex to do anything please", 1)
	if BoxStateFor("codex", codexTyped) != BoxNonEmpty {
		t.Fatal("placeholder plus one word is the user's text")
	}
	codexSpace := strings.Replace(codexIdleSplash, "› Ask Codex to do anything", "›  ", 1)
	if BoxStateFor("codex", codexSpace) != BoxNonEmpty {
		t.Fatal("one extra space after the marker")
	}
	agyTyped := strings.Replace(agyIdleSplashAuto, "> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)", "> test draft from user", 1)
	if BoxStateFor("agy", agyTyped) != BoxNonEmpty {
		t.Fatal("agy typed")
	}
	if got, ok := ComposerText("agy", agyTyped); !ok || got != "test draft from user" {
		t.Fatalf("agy typed text %q ok=%v", got, ok)
	}
	if got, ok := ComposerTextWhole("agy", agyTyped); !ok || got != "test draft from user" {
		t.Fatalf("agy typed whole text %q ok=%v", got, ok)
	}
	agyExtra := strings.Replace(agyIdleSplashAuto, "> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)", "> Auto mode: edits & safe commands auto-approved (shift+tab to cycle) extra", 1)
	if BoxStateFor("agy", agyExtra) != BoxNonEmpty {
		t.Fatal("agy placeholder plus extra word")
	}
	if got, ok := ComposerText("agy", agyExtra); !ok || got != "Auto mode: edits & safe commands auto-approved (shift+tab to cycle) extra" {
		t.Fatalf("agy extra text %q ok=%v", got, ok)
	}
	agyAnsi := "───────────────────────────────────────────────────────────────────────────────────────────────────────\r\n" +
		"\x1b[0m\x1b[38;5;12m> \x1b[0mtest draft from user\r\n" +
		"───────────────────────────────────────────────────────────────────────────────────────────────────────\r\n" +
		"                                                                                \x1b[0m\x1b[2mGemini 3.8 Flash · high\x1b[0m"
	if BoxStateFor("agy", agyAnsi) != BoxNonEmpty {
		t.Fatal("agy typed ansi")
	}
}

func TestANoBreakSpaceAfterTheMarkerStillReadsAsTheComposer(t *testing.T) {
	screen := strings.Replace(claudeUnsentPrompt, "❯ [Image #6]", "❯ [Image #6]", 1)
	if _, ok := ComposerText("claude", screen); !ok {
		t.Fatal("no-break space after the marker hid the composer")
	}
	if PaneAwaitsInput("claude", screen) {
		t.Fatal("unsent prompt awaits input")
	}
}

func TestAnEmptyComposerIsRecognisedThroughTheBoxFrame(t *testing.T) {
	if !PaneAwaitsInput("grok", grokAwaiting) {
		t.Fatal("grok awaiting")
	}
	if !PaneAwaitsInput("claude", "⏺ done\n╭────╮\n│ ❯  │\n╰────╯\n") {
		t.Fatal("claude framed empty box")
	}
	if !PaneAwaitsInput("codex", "• done\n╭────╮\n│ ›  │\n╰────╯\n") {
		t.Fatal("codex framed empty box")
	}
	if !PaneAwaitsInput("claude", thinkingOnly) {
		t.Fatal("claude thinking-only")
	}
}

func TestAComposerWithTextInItIsNotAwaitingInput(t *testing.T) {
	if PaneAwaitsInput("grok", "╭────────╮\n│ ❯ hi   │\n╰─ Grok ─╯\n") {
		t.Fatal("grok typed")
	}
	if PaneAwaitsInput("claude", "⏺ still writing the answer\n") {
		t.Fatal("claude mid-answer")
	}
	var b strings.Builder
	b.WriteString("╭──╮\n│ ❯ │\n╰──╯\n")
	for i := 0; i < 20; i++ {
		b.WriteString("output line\n")
	}
	if PaneAwaitsInput("claude", b.String()) {
		t.Fatal("composer scrolled far above the output")
	}
}

func TestGrokDecorStripKeepsProseTimes(t *testing.T) {
	if got := StripGrokDecor("     GROK-OK                 2:09 AM   █"); got != "     GROK-OK" {
		t.Fatalf("decor: %q", got)
	}
	if got := StripGrokDecor("meet at 2:09 PM"); got != "meet at 2:09 PM" {
		t.Fatalf("prose time: %q", got)
	}
	if got := StripGrokDecor("plain line █"); got != "plain line" {
		t.Fatalf("scrollbar: %q", got)
	}
}

func TestBoxStateOnReal0155ScreensIsEmptyNotUnready(t *testing.T) {
	for _, name := range []string{"idle", "working", "working-summary", "finished"} {
		raw, err := os.ReadFile("testdata/codex-0.155-" + name + ".ansi")
		if err != nil {
			t.Fatal(err)
		}
		if BoxStateFor("codex", string(raw)) != BoxEmpty {
			t.Fatalf("%s: not empty", name)
		}
	}
}
