package quota

import "testing"

func TestAModelBucketOnlyBlocksBotsOnThatModel(t *testing.T) {
	cases := []struct {
		bucket, model *string
		blocks        bool
	}{
		{sp("fable"), sp("fable"), true},
		{sp("fable"), sp("claude-fable-5-1"), true},
		{sp("fable"), sp("Fable 5.1"), true},
		{sp("fable"), sp("opus"), false},
		{sp("fable"), sp("opus[1m]"), false},
		{sp("fable"), sp("sonnet"), false},
		{sp("fable"), nil, true},
		{sp("fable"), sp("default"), true},
		{sp("opus"), sp("opus"), true},
		{sp("opus"), sp("claude-opus-5"), true},
		{sp("opus"), sp("fable"), false},
		{sp("opus"), sp("sonnet"), false},
		{sp("sonnet"), sp("sonnet"), true},
		{sp("sonnet"), sp("opus"), false},
		{sp("opus"), nil, true},
		{sp("five_hour"), sp("opus"), true},
		{sp("seven_day"), sp("opus"), true},
		{nil, sp("opus"), true},
		{nil, sp("gpt-5.6-sol"), true},
		{sp("claude_gpt"), sp("claude-opus-5-5-high"), true},
		{sp("claude_gpt"), sp("claude-sonnet-5-5-low"), true},
		{sp("claude_gpt"), sp("gpt-5.6-sol"), true},
		{sp("claude_gpt"), sp("gemini-3.8-flash-medium"), false},
		{sp("claude_gpt"), sp("gemini-pro-orchestrator-neon"), false},
		{sp("claude_gpt"), nil, true},
		{sp("gemini"), sp("gemini-4-argon-high"), true},
		{sp("gemini"), sp("claude-opus-5-5-high"), false},
		{sp("gemini"), sp("gpt-5.6-sol"), false},
		{sp("gemini"), nil, true},
	}
	for _, c := range cases {
		equal(t, BucketBlocksModel(c.bucket, c.model), c.blocks, "bucket × model")
	}
}

func TestAgyPoolViewSwapsInTheClaudeGptWindowsOnlyForClaudeGptModels(t *testing.T) {
	q := Quota{
		FiveHour:          wnd(10, nil),
		SevenDay:          wnd(20, nil),
		ClaudeGPTFiveHour: wnd(97, nil),
		ClaudeGPTWeekly:   wnd(50, nil),
		UpdatedAt:         "2026-12-06T00:00:00.000Z",
		Source:            "agy-usage",
		Host:              LocalHost,
	}
	gemini := PoolView("agy", sp("gemini-3.8-flash-medium"), &q)
	equal(t, gemini.FiveHour.UsedPct, 10.0, "Gemini 模型看 Gemini 池")
	claude := PoolView("agy", sp("claude-opus-5-5-high"), &q)
	equal(t, claude.FiveHour.UsedPct, 97.0, "Claude 模型看 Claude GPT 5h")
	equal(t, claude.SevenDay.UsedPct, 50.0, "Claude 模型看 Claude GPT 週窗")
	equal(t, PoolView("agy", nil, &q).FiveHour.UsedPct, 10.0, "不知道模型就照舊看 Gemini")
	equal(t, PoolView("claude", sp("claude-opus-5-5-high"), &q).FiveHour.UsedPct, 10.0, "只有 agy 換池")
}

func TestAgyWeeklyBucketsBlockOnlyTheirOwnPool(t *testing.T) {
	cases := []struct {
		bucket, model *string
		blocks        bool
	}{
		{sp(AgyGeminiWeeklyBucket), sp("gemini-3.8-flash-medium"), true},
		{sp(AgyGeminiWeeklyBucket), sp("claude-opus-5-5-high"), false},
		{sp(AgyGeminiWeeklyBucket), sp("gpt-5.6-sol"), false},
		{sp(AgyGeminiWeeklyBucket), nil, true},
		{sp(AgyClaudeGPTWeeklyBucket), sp("claude-opus-5-5-high"), true},
		{sp(AgyClaudeGPTWeeklyBucket), sp("gpt-5.6-sol"), true},
		{sp(AgyClaudeGPTWeeklyBucket), sp("gemini-3.8-flash-medium"), false},
		{sp(AgyClaudeGPTWeeklyBucket), nil, true},
	}
	for _, c := range cases {
		equal(t, BucketBlocksModel(c.bucket, c.model), c.blocks, "weekly bucket × model")
	}
}
