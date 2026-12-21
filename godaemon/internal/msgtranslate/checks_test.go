package msgtranslate

import (
	"fmt"
	"strings"
	"testing"
)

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

func TestMostlyEnglishWithCJKTable(t *testing.T) {
	var rows []string
	for i := 0; i < 13; i++ {
		rows = append(rows, fmt.Sprintf("| %d | 2026122014003%d | 12/21 11:11 | 新竹貨運 | 8766259246 | 否 | 未發 |", i+1, i))
	}
	table := strings.Join(append([]string{
		"| # | 訂單 | 寄出 (+8) | 配送 | 物流單號 | 已填表 | 簡訊 |",
		"|---|---|---|---|---|---|---|",
	}, rows...), "\n")
	prose := strings.Join([]string{
		"12 sizing kits went out between Friday 12/18 16:00 and today 12/21 16:00 (+8). No official-site orders are waiting to ship.",
		"All of the tracking numbers below came from the carrier notices that arrived this morning, and every order on this list has already left the warehouse.",
		"- **#2 can't get a text:** it isn't in witsper's orders yet, so the script found no order status and no mobile number.",
		"That leaves 10 orders to text. Do you want me to send them now, or would you rather review the list first and tell me which ones to skip today?",
	}, "\n")
	text := prose + "\n\n" + table + "\n"
	if englishByCJKRatio(text, 4) {
		t.Fatal("regression case must fail the whole-message ratio")
	}
	if !isMostlyEnglish(text) {
		t.Fatal("English prose alongside a CJK table must count as mostly English")
	}
	cjkText := "以下是今日出貨清單，共有十筆訂單已經寄出，剩下十筆還在等候處理中。\n\n" + table + "\n"
	if isMostlyEnglish(cjkText) {
		t.Fatal("mostly CJK prose with a CJK table must not count as mostly English")
	}
}

func TestTableLineInsideFenceIsNotRemoved(t *testing.T) {
	text := "English prose line here for context.\n| 訂單 | 狀態 |\n|---|---|\n```\ncode | 不應刪除的中文行\n```\n中文說明 | English words here\n尾行 English closing line."
	want := "English prose line here for context.\n```\ncode | 不應刪除的中文行\n```\n中文說明 | English words here\n尾行 English closing line."
	if got := withoutTableLines(text); got != want {
		t.Fatalf("withoutTableLines = %q, want %q", got, want)
	}
	fenced := "這是中文說明，內容很長，繼續說明處理方式與結果。\n\n```\na | b | c | this english line should not count at all here\n```"
	if isMostlyEnglish(fenced) {
		t.Fatal("English inside a fence must not make CJK prose mostly English")
	}
}

func TestMostlyEnglishTableRowRule(t *testing.T) {
	inlineCode := "The nightly backup finished without any errors at all.\n請先執行 `ps aux | grep herdr` 確認相關行程是否還在執行中。\n接著再執行 `cat app.log | tail -n 50` 查看最後輸出的錯誤內容。"
	if isMostlyEnglish(inlineCode) {
		t.Fatal("a pipe inside inline code must not make CJK prose a table row")
	}
	status := "The nightly run finished without errors.\n建置：通過 | 測試：通過 | 部署：等待中\n發布：完成 | 備份：完成 | 通知：已送出\n檢查：通過 | 復原：可用 | 監控：正常中"
	if isMostlyEnglish(status) {
		t.Fatal("status lines joined with a pipe must not count as table rows")
	}
	if got := withoutTableLines(status); got != status {
		t.Fatalf("withoutTableLines(status) = %q, want unchanged", got)
	}
	prose := strings.Join([]string{
		"12 sizing kits went out between Friday 12/18 16:00 and today 12/21 16:00 (+8). No official-site orders are waiting to ship.",
		"All of the tracking numbers below came from the carrier notices that arrived this morning, and every order on this list has already left the warehouse.",
		"- **#2 can't get a text:** it isn't in witsper's orders yet, so the script found no order status and no mobile number.",
		"That leaves 10 orders to text. Do you want me to send them now, or would you rather review the list first and tell me which ones to skip today?",
	}, "\n")
	var pipeRows []string
	var githubRows []string
	for i := 0; i < 8; i++ {
		pipeRows = append(pipeRows, fmt.Sprintf("| 第%d筆 | 新竹貨運物流配送中心 | 已經寄出等待簽收 | 未發 |", i+1))
		githubRows = append(githubRows, fmt.Sprintf("第%d筆 | 新竹貨運物流配送中心 | 已經寄出等待簽收 | 未發", i+1))
	}
	pipeTable := strings.Join(append([]string{"| 項目 | 配送 | 狀態 | 備註 |", "|---|---|---|---|"}, pipeRows...), "\n")
	if !isMostlyEnglish(prose + "\n\n" + pipeTable + "\n") {
		t.Fatal("English prose alongside a pipe-led CJK table must count as mostly English")
	}
	githubTable := strings.Join(append([]string{"項目 | 配送 | 狀態 | 備註", "--- | --- | --- | ---"}, githubRows...), "\n")
	if !isMostlyEnglish(prose + "\n\n" + githubTable + "\n") {
		t.Fatal("English prose alongside a GitHub-style CJK table must count as mostly English")
	}
	fenced := "這是中文說明，內容很長，繼續說明處理方式與結果以及後續安排。\n\n```\na | b | c | this english line inside a fence should not count at all here\n```"
	if isMostlyEnglish(fenced) {
		t.Fatal("a pipe inside a fence must not make the fenced English count")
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
