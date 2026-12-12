package msgtranslate

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate/zhconvert"
)

const (
	localZHSimp = "这个问题我们需要修复一下，修复之后请再运行测试，确认没有问题了再告诉我们。"
	localZHTrad = "這個問題我們需要修復一下，修復之後請再執行測試，確認沒有問題了再告訴我們。"
	localZHJA   = "国会の議論を見て、会議の内容を社員に共有しました。ありがとうございます。"
)

func TestLocalZHAppliesToSimplifiedOnly(t *testing.T) {
	if !(LocalZH{}).LocalApplies(localZHSimp) {
		t.Error("簡體要走本地轉換")
	}
	if (LocalZH{}).LocalApplies(localZHTrad) {
		t.Error("繁體不要")
	}
	if (LocalZH{}).LocalApplies(localZHJA) {
		t.Error("日文不要")
	}
}

func TestLocalZHMixedSimplifiedDominantAppliesButEnglishDominantDoesNot(t *testing.T) {
	mixed := "修好了 parser 的 bug，这个问题我们需要修复一下，请再运行测试。"
	if !(LocalZH{}).LocalApplies(mixed) {
		t.Error("中英混雜、簡體為主：只轉繁，不送英翻中")
	}
	english := "I fixed the parser bug and re-ran every test in the whole suite again today, all green; 这个问题。"
	if !zhconvert.IsMostlySimplified(english) {
		t.Error("IsMostlySimplified(english) 應為 true")
	}
	if (LocalZH{}).LocalApplies(english) {
		t.Error("英文為主照舊走 LLM")
	}
}
