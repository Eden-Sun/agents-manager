package screen

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

var agyRule = strings.Repeat("─", 100)

func agyHeader() string {
	return "      ▄▀▀▄        Antigravity CLI 1.5.12\n" +
		"▀▀▀▀▀▀       me@example.com (Google AI Pro)\n" +
		"▀▀▀▀▀▀▀▀      Gemini 3.8 Flash (High)\n" +
		"▄▀▀    ▀▀▄     ~/project/agents-manager\n" +
		"▄▀▀      ▀▀▄\n\n"
}

func TestAgyScrollIndicatorPatternRecognition(t *testing.T) {
	for _, s := range []string{
		"↓ 25 lines · 2 turns",
		"↓ 1 line · 1 turn",
		"↓ 10 lines",
		"↓ 1 turn",
		"↓ 25 lines • 2 turns",
		"  ↓ 25 lines · 2 turns  ",
		"\x1b[38;5;8m↓ 25 lines · 2 turns\x1b[0m",
		"\x1b[2m↓ 1 line · 1 turn\x1b[22m",
	} {
		if !IsAgyScrollIndicator(s) {
			t.Fatalf("not recognised: %q", s)
		}
	}
	for _, s := range []string{"", "↓", "25 lines · 2 turns", "↓ not a scroll indicator", "↓ 25", "↓ 25 files", "> prompt", agyRule} {
		if IsAgyScrollIndicator(s) {
			t.Fatalf("wrongly recognised: %q", s)
		}
	}
}

func TestScrollIndicatorBetweenRuleAndPromptDoesNotBreakPromptOrReplyDetection(t *testing.T) {
	screen := agyHeader() +
		agyRule + "\n" +
		"> 請幫我重構資料庫模組\n" +
		"\n" +
		"● Read(db.rs) (ctrl+o to expand)\n" +
		"▸ Thought for 4s, 310 tokens\n" +
		"  Checking existing query signatures.\n" +
		"\n" +
		"  已成功重構 db.rs 模組，所有測試皆已通過。\n" +
		"\n" +
		agyRule + "\n" +
		"↓ 25 lines · 2 turns\n" +
		">\n" +
		agyRule + "\n" +
		"? for shortcuts                                                                 Gemini 3.8 Flash · high\n"

	if echo, ok := LastPromptEchoText("agy", screen); !ok || echo != "請幫我重構資料庫模組" {
		t.Fatalf("echo %q ok=%v", echo, ok)
	}
	reply, ok := clean(t, "agy", screen)
	if !ok {
		t.Fatal("no reply")
	}
	if !strings.Contains(reply, "已成功重構 db.rs 模組，所有測試皆已通過。") {
		t.Fatalf("reply %q", reply)
	}
	for _, bad := range []string{"↓ 25 lines", agyRule, "Antigravity CLI", "? for shortcuts"} {
		if strings.Contains(reply, bad) {
			t.Fatalf("%q leaked into reply: %q", bad, reply)
		}
	}
	if composer.BoxStateFor("agy", screen) != composer.BoxEmpty {
		t.Fatal("empty composer not empty")
	}
	if !composer.PaneAwaitsInput("agy", screen) {
		t.Fatal("pane should await input")
	}
	typed := strings.Replace(screen, "\n>\n", "\n> 新的問題\n", 1)
	if composer.BoxStateFor("agy", typed) != composer.BoxNonEmpty {
		t.Fatal("typed composer read as empty")
	}
	if text, ok := composer.ComposerText("agy", typed); !ok || text != "新的問題" {
		t.Fatalf("composer text %q ok=%v", text, ok)
	}
}

func TestScrollIndicatorAboveRuleDoesNotBreakPromptOrReplyDetection(t *testing.T) {
	screen := agyHeader() +
		agyRule + "\n" +
		"> 檢查修復\n" +
		"\n" +
		"  所有測試已全數通過，無任何報錯。\n" +
		"\n" +
		"↓ 12 lines · 1 turn\n" +
		agyRule + "\n" +
		"> \x1b[38;5;8mAuto mode: edits & safe commands auto-approved (shift+tab to cycle)\x1b[0m\n" +
		agyRule + "\n" +
		"? for shortcuts                                                                 Gemini 3.8 Flash · high\n"

	if echo, ok := LastPromptEchoText("agy", screen); !ok || echo != "檢查修復" {
		t.Fatalf("echo %q ok=%v", echo, ok)
	}
	reply, ok := clean(t, "agy", screen)
	if !ok {
		t.Fatal("no reply")
	}
	if !strings.Contains(reply, "所有測試已全數通過，無任何報錯。") || strings.Contains(reply, "↓ 12 lines") || strings.Contains(reply, agyRule) {
		t.Fatalf("reply %q", reply)
	}
	if composer.BoxStateFor("agy", screen) != composer.BoxEmpty {
		t.Fatal("auto-mode placeholder should read as empty")
	}
	if text, ok := composer.ComposerText("agy", screen); ok {
		t.Fatalf("placeholder read as text %q", text)
	}
	cleared := strings.Replace(screen, "> \x1b[38;5;8mAuto mode: edits & safe commands auto-approved (shift+tab to cycle)\x1b[0m", ">", 1)
	if !composer.PaneAwaitsInput("agy", cleared) {
		t.Fatal("cleared composer should await input")
	}
}

func TestStepListAndPhaseTimerAboveTheComposerAreNotTheReply(t *testing.T) {
	screen := "      ▄▀▀▄        Antigravity CLI 1.5.16\n" +
		"▀▀▀▀▀▀       me@example.com (Google AI Pro)\n" +
		agyRule + "\n" +
		"> 重構資料庫模組\n" +
		"\n" +
		"  先讀規格，再改解析器。\n" +
		"3/9 steps · 1 skipped\n" +
		"  ✓ Read the spec\n" +
		"  ▸ Run the tests\n" +
		"⋮ 1 earlier\n" +
		"  [ ] Update docs\n" +
		"⋮ 2 more\n" +
		"Running command... 18s\n" +
		agyRule + "\n" +
		">\n" +
		agyRule + "\n" +
		"? for shortcuts                                                                 Gemini 3.8 Flash · high\n"

	reply, ok := clean(t, "agy", screen)
	if !ok {
		t.Fatal("no reply")
	}
	if !strings.Contains(reply, "先讀規格，再改解析器。") {
		t.Fatalf("reply %q", reply)
	}
	for _, noise := range []string{"steps", "⋮", "Running command", "✓ Read", "▸ Run", "[ ] Update"} {
		if strings.Contains(reply, noise) {
			t.Fatalf("%q leaked: %q", noise, reply)
		}
	}
	if composer.BoxStateFor("agy", screen) != composer.BoxEmpty || !composer.PaneAwaitsInput("agy", screen) {
		t.Fatal("empty composer after step list")
	}
}

func TestABulletListEndingTheReplyWithoutProgressMarkersStaysInTheReply(t *testing.T) {
	screen := "      ▄▀▀▄        Antigravity CLI 1.5.16\n" +
		agyRule + "\n" +
		"> 列出待辦\n" +
		"\n" +
		"  • 補測試\n" +
		"  • 更新文件\n" +
		agyRule + "\n" +
		">\n" +
		agyRule + "\n" +
		"? for shortcuts                                                                 Gemini 3.8 Flash · high\n"

	reply, ok := clean(t, "agy", screen)
	if !ok || !strings.Contains(reply, "• 補測試") || !strings.Contains(reply, "• 更新文件") {
		t.Fatalf("reply %q ok=%v", reply, ok)
	}
}
