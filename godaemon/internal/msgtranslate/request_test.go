package msgtranslate

import (
	"strings"
	"testing"
)

func TestPromptKeepsCodeAndTargetsZhTW(t *testing.T) {
	r := BuildRequest("Run `cargo test` in /tmp")
	if r.UseCase != "message_translate" || r.MaxTokens != 8000 || r.System == nil || r.Format != nil {
		t.Fatal(r)
	}
	sys := *r.System
	for _, want := range []string{"Translate the English parts", "Keep existing Traditional Chinese text", "do not rewrite", "Never output Japanese", "version numbers", "Convert Simplified Chinese"} {
		if !strings.Contains(sys, want) {
			t.Fatal(want)
		}
	}
	for _, want := range []string{"<source>\nRun `cargo test` in /tmp\n</source>", "原文中已經是中文（繁體）的段落、引用、名稱請原樣保留", "不要改寫或重譯", "簡體段落請轉成台灣繁體", "版本號", "指令"} {
		if !strings.Contains(r.Prompt, want) {
			t.Fatal(want)
		}
	}
	if !strings.HasPrefix(r.Prompt, "Translate the English parts of the text inside <source>") || !strings.HasSuffix(r.Prompt, "\n</source>") {
		t.Fatal(r.Prompt)
	}
}

func TestPromptKeepsCompanyAndProductAbbreviations(t *testing.T) {
	r := BuildRequest("Ticket CTBC on MIA02 for UAT.")
	sys := *r.System
	for _, want := range []string{"CTBC", "MIA02", "UAT", "PR", "stay exactly as written in the source"} {
		if !strings.Contains(sys, want) {
			t.Fatal(want)
		}
	}
	if !strings.Contains(r.Prompt, "照原文保留") {
		t.Fatal(r.Prompt)
	}
}

func TestCleanReplyStripsSourceTags(t *testing.T) {
	for in, want := range map[string]string{
		"<source>你好，這是測試。</source>":         "你好，這是測試。",
		"  <source>\n你好，這是測試。\n</source>  ": "你好，這是測試。",
		"翻譯如下：\n<source>你好</source>":        "你好",
		"你好，這是正常的翻譯。":                       "你好，這是正常的翻譯。",
		"</source>abc<source>":              "abc",
		"前<source>中":                        "前中",
		"<source></source>":                 "",
		"<source>你好，這是測試":                   "你好，這是測試",
	} {
		if got := CleanReply(in); got != want {
			t.Fatalf("%q -> %q", in, got)
		}
	}
}

func TestRetryPromptNamesThePreviousFailure(t *testing.T) {
	first := BuildRequest("x")
	if strings.Contains(first.Prompt, "previous attempt") {
		t.Fatal("first request carries no correction")
	}
	for reason, want := range map[string]string{
		"untranslated":       "previous attempt returned the source unchanged",
		"":                   "previous attempt returned the source unchanged",
		"japanese_output":    "previous attempt contained Japanese",
		"markdown_structure": "previous attempt broke the Markdown structure",
	} {
		r := BuildRetryRequest("x", reason)
		if !strings.HasSuffix(r.Prompt, "\n"+first.Prompt) || *r.System != *first.System {
			t.Fatal(reason, "retry must prepend the note to the same request")
		}
		if !strings.Contains(strings.SplitN(r.Prompt, "\n", 2)[0], want) {
			t.Fatal(reason, r.Prompt)
		}
	}
}

func TestProseStatsCountsOnlyProseLettersAndCJK(t *testing.T) {
	text := "Hello world `ignored_identifier` 掃碼移庫\n```\ncode block words\n```\nhttps://example.com/xx done"
	if l, c := ProseStats(text); l != 14 || c != 4 {
		t.Fatal(l, c)
	}
	if l, c := ProseStats("https://x```code```abc"); l != 3 || c != 0 {
		t.Fatal("a fence splits words", l, c)
	}
	if l, c := ProseStats("한국 カナ ```unterminated words"); l != 0 || c != 4 {
		t.Fatal(l, c)
	}
}

func TestRejectionBody(t *testing.T) {
	tr := "譯文"
	v := RejectionBody("untranslated", &tr, map[string]any{"check": "untranslated"})
	if v["error"] != "translate_rejected" || v["reason"] != "untranslated" || v["translation"] != "譯文" || v["detail"] == nil {
		t.Fatal(v)
	}
	blank := " "
	v = RejectionBody("x", &blank, nil)
	if _, ok := v["translation"]; ok {
		t.Fatal(v)
	}
	if _, ok := v["detail"]; ok {
		t.Fatal(v)
	}
}
