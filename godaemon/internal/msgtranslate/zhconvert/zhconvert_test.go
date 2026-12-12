package zhconvert

import "testing"

const (
	simp = "这个问题我们需要修复一下，修复之后请再运行测试，确认没有问题了再告诉我们。"
	trad = "這個問題我們需要修復一下，修復之後請再執行測試，確認沒有問題了再告訴我們。"
	ja   = "国会の議論を見て、会議の内容を社員に共有しました。ありがとうございます。"
)

func TestSimplifiedIsDetectedTraditionalEnglishAndJapaneseAreNot(t *testing.T) {
	if !IsMostlySimplified(simp) {
		t.Error("簡體應被偵測")
	}
	if IsMostlySimplified(trad) {
		t.Error("繁體不動")
	}
	if IsMostlySimplified(ja) {
		t.Error("日文不動（新字體不算簡體）")
	}
	if IsMostlySimplified("I fixed the parser bug and re-ran every test in the suite.") {
		t.Error("英文不算")
	}
	if IsMostlySimplified("好") {
		t.Error("太短、沒有簡體字")
	}
}

func TestSimplifiedConvertsToTaiwanTraditional(t *testing.T) {
	if got := ToTraditional(simp); got != trad {
		t.Errorf("ToTraditional(simp) = %q, want %q", got, trad)
	}
	if got := ToTraditional(trad); got != trad {
		t.Errorf("ToTraditional(trad) = %q, want unchanged", got)
	}
}

func TestCodeUrlsAndInlineCodeAreKeptVerbatim(t *testing.T) {
	text := "这个问题我们需要修复：\n```rust\nlet 这个 = \"这个\";\n```\n运行 `这个命令` 然后看 https://example.com/这个 结果，这个问题就好了。"
	want := "這個問題我們需要修復：\n```rust\nlet 这个 = \"这个\";\n```\n執行 `这个命令` 然後看 https://example.com/这个 結果，這個問題就好了。"
	if got := ToTraditional(text); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSimplifiedCharsListHasTheExpectedPairs(t *testing.T) {
	set := simplified()
	for _, c := range []rune{'个', '们', '国', '问', '这', '为'} {
		if !set[c] {
			t.Errorf("%c 應在簡體字表", c)
		}
	}
	for _, c := range []rune{'個', '們', '國', '問', '這', '為', '的'} {
		if set[c] {
			t.Errorf("%c 是繁體或兩邊同形，不應在表內", c)
		}
	}
}
