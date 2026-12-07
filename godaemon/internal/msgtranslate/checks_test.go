package msgtranslate

import "testing"

func reason(source, reply string) string {
	f := localCheckFlags(source, reply)
	for _, k := range []string{"untranslated", "partially_untranslated", "markdown_structure", "japanese_output"} {
		if f[k].(bool) {
			return k
		}
	}
	return ""
}

func TestPartiallyUntranslatedCatchesKeptEnglishParagraphs(t *testing.T) {
	source := "This is the first English paragraph that describes the setup in detail.\n\n| 項目 | 說明 |\n|---|---|\n| 版本 | 1.0 |\n\nAnother English paragraph that explains the rollback procedure step by step."
	partial := "這是第一段。\n\n| 項目 | 說明 |\n|---|---|\n| 版本 | 1.0 |\n\nAnother English paragraph that explains the rollback procedure step by step."
	if got := reason(source, partial); got != "partially_untranslated" {
		t.Fatalf("reason = %q", got)
	}
	good := "這是第一段，描述設定的細節。\n\n| 項目 | 說明 |\n|---|---|\n| 版本 | 1.0 |\n\n這是回滾程序的逐步說明。"
	if got := reason(source, good); got != "" {
		t.Fatalf("good translation flagged: %q", got)
	}
}

func TestPartiallyUntranslatedIgnoresCodeAndShortLines(t *testing.T) {
	source := "中文說明在這裡。\n\n```\nthis is a long english code line that stays as is in the block\n```\n\nRun `cargo test --workspace` now.\n\nOK done"
	reply := "中文說明在這裡。\n\n```\nthis is a long english code line that stays as is in the block\n```\n\n現在執行 `cargo test --workspace`。\n\nOK done"
	if got := reason(source, reply); got != "" {
		t.Fatalf("reason = %q", got)
	}
}

func TestMostlyEnglishUsesTheCJKRatio(t *testing.T) {
	if !isMostlyEnglish("The quick brown fox jumps over the lazy dog and keeps running far away.") {
		t.Fatal("English prose must count as mostly English")
	}
	if isMostlyEnglish("這是中文翻譯的句子，裡面夾了一點 English。") {
		t.Fatal("Chinese prose must not count as mostly English")
	}
	if !isMostlyEnglishReply("The quick brown fox jumps over the lazy dog and keeps running far away.") {
		t.Fatal("reply check must see English too")
	}
}

func TestEnglishWordsInUrlsAndFencesDoNotCount(t *testing.T) {
	text := "see https://example.com/a/very/long/path/that/keeps/going/for/a/while/and/more here"
	if isMostlyEnglish(text) {
		t.Fatal("URL-only english must not count")
	}
	fenced := "```\nthis is a long english code block that should not count at all for the ratio\n```\n中文"
	if isMostlyEnglish(fenced) {
		t.Fatal("fenced code must not count")
	}
}

func TestMarkdownStructureMatchesOnTablesFencesAndHeadings(t *testing.T) {
	src := "# Title\n\n| a | b |\n|---|---|\n| 1 | 2 |\n| 3 | 4 |\n\n- one\n- two\n"
	if !markdownStructureMatches(src, "# 標題\n\n| 甲 | 乙 |\n|---|---|\n| 1 | 2 |\n| 3 | 4 |\n\n- 一\n- 二\n") {
		t.Fatal("same structure must match")
	}
	if markdownStructureMatches(src, "# 標題\n\n| 甲 | 乙 | 丙 |\n|---|---|---|\n| 1 | 2 | 3 |\n") {
		t.Fatal("different column count must not match")
	}
	if markdownStructureMatches("```\ncode\n```\n", "```\ncode\n") {
		t.Fatal("reply with an unclosed fence must not match")
	}
	if markdownStructureMatches("- a\n- b\n- c\n- d\n- e\n- f\n", "中文") {
		t.Fatal("dropped list items must not match")
	}
}

func TestJapaneseKanaOnlyFlagsWhenTheSourceHasNone(t *testing.T) {
	if !hasJapaneseKana("テスト") || hasJapaneseKana("测试") {
		t.Fatal("kana detection")
	}
	if reason("Hello world", "テスト") != "japanese_output" {
		t.Fatal("kana in reply must flag japanese_output")
	}
	if reason("テスト", "テスト") != "" {
		t.Fatal("kana already in source must not flag")
	}
}
