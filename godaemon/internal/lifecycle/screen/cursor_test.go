package screen

import (
	"strings"
	"testing"
)

func sentOf(p string) []string { return []string{p} }

func TestTheWindowStartsAfterTheSentEcho(t *testing.T) {
	got, ok := SliceAfterSentEcho("claude", "舊回合\n❯ 第一句\n⏺ 舊回覆\n\n❯ 做個調查\n⏺ 新回覆\n", sentOf("做個調查"))
	if !ok || got != "⏺ 新回覆" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestAnIndentedQuoteInTheReplyIsNotTheEcho(t *testing.T) {
	text := "❯ 做個調查\n⏺ 結論\n  ❯ 做個調查 是你那句\n後續"
	got, ok := SliceAfterSentEcho("claude", text, sentOf("做個調查"))
	if !ok || got != "⏺ 結論\n  ❯ 做個調查 是你那句\n後續" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestAColumnZeroLookAlikeAfterTheEchoRefusesTheCut(t *testing.T) {
	if _, ok := SliceAfterSentEcho("claude", "❯ 做個調查\n⏺ 結論\n❯ 別的話\n後續", sentOf("做個調查")); ok {
		t.Fatal("cut at a look-alike")
	}
}

func TestTheSameSentLineTwiceOnScreenIsAmbiguous(t *testing.T) {
	if _, ok := SliceAfterSentEcho("claude", "❯ 做個調查\n⏺ 第一次\n❯ 做個調查\n⏺ 第二次", sentOf("做個調查")); ok {
		t.Fatal("ambiguous echo was cut")
	}
}

func TestAMultiLinePromptMatchesOnItsFirstLine(t *testing.T) {
	got, ok := SliceAfterSentEcho("claude", "❯ 第一行\n  第二行\n⏺ 回覆", sentOf("第一行\n第二行"))
	if !ok || got != "  第二行\n⏺ 回覆" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestNoEchoOrNoSentMatchIsNone(t *testing.T) {
	for _, text := range []string{"⏺ 只有回覆", "❯ 別句\n⏺ 回覆", "❯ \n⏺ 回覆"} {
		if _, ok := SliceAfterSentEcho("claude", text, sentOf("做個調查")); ok {
			t.Fatalf("%q matched", text)
		}
	}
}

func TestTheFingerprintIsShortAndNotTheText(t *testing.T) {
	fp := Fingerprint("機密內容 secret reply")
	if len(fp) != 8 {
		t.Fatalf("len %d", len(fp))
	}
	if strings.Contains(fp, "機密") {
		t.Fatal("fingerprint leaks text")
	}
}

func TestExactAndWhitespaceMatches(t *testing.T) {
	if !IsSameOrNearlySameReply("hello world", "hello world") {
		t.Error("identical")
	}
	if !IsSameOrNearlySameReply("hello   world\n", "hello world") {
		t.Error("whitespace")
	}
	if IsSameOrNearlySameReply("hello", "world") {
		t.Error("different")
	}
	if IsSameOrNearlySameReply("", "") {
		t.Error("empty")
	}
}

func TestMarkdownStrippedMatches(t *testing.T) {
	hook := "The summary is complete, pushed to `1a2b3c4d`.\n\n- **Item 1**: Done\n- **Item 2**: Fixed"
	scraped := "The summary is complete, pushed to 1a2b3c4d.\n\nItem 1: Done\nItem 2: Fixed"
	if !IsSameOrNearlySameReply(hook, scraped) {
		t.Fatal("markdown-stripped reply did not match")
	}
}

func TestPartialScrollSubstringMatches(t *testing.T) {
	longHook := "Paragraph one with detailed findings and explanations.\nParagraph two with verification numbers.\nParagraph three wrapping up the task successfully."
	scrolled := "Paragraph two with verification numbers.\nParagraph three wrapping up the task successfully."
	if !IsSameOrNearlySameReply(longHook, scrolled) {
		t.Fatal("scrolled substring did not match")
	}
}

func TestCompletelyDifferentRepliesDoNotMatch(t *testing.T) {
	a := "Finished refactoring the storage adapter module with passing tests."
	b := "Found three unexpected network errors during downstream verification."
	if IsSameOrNearlySameReply(a, b) {
		t.Fatal("different replies matched")
	}
}
