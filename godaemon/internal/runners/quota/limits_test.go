package quota

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestModelOfRunPrefersTheRunThenTheBotAndBlankIsNone(t *testing.T) {
	t.Parallel()
	botModel := "gpt-bot"
	bot := db.Bot{Model: &botModel}
	runModel := "gpt-run"
	blank := "   "
	cases := []struct {
		name string
		run  *db.Run
		want *string
	}{
		{"no run uses the bot", nil, &botModel},
		{"run wins", &db.Run{RuntimeModel: &runModel}, &runModel},
		{"blank run model is not a model and does not fall back", &db.Run{RuntimeModel: &blank}, nil},
		{"run without model uses the bot", &db.Run{}, &botModel},
	}
	for _, c := range cases {
		got := ModelOfRun(bot, c.run)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	if ModelOfRun(db.Bot{}, nil) != nil {
		t.Fatal("no model anywhere must be none")
	}
}

func hitWithUntil(until string, bucket *string) *qm.LimitHit {
	return &qm.LimitHit{Message: "limit", Until: &until, At: "2026-12-05T09:00:00.000Z", Bucket: bucket}
}

func quotaWithHit(h *qm.LimitHit) qm.Quota {
	return qm.Quota{LimitHit: h, Source: "codex-app-server", Host: "local"}
}

func TestPickLimitHitOwedWinsThenLiveHitsInKeyOrder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 9, 30, 0, 0, time.UTC)
	owed := hitWithUntil("2026-12-05T10:00:00.000Z", nil)
	live := hitWithUntil("2026-12-05T10:00:00.000Z", nil)
	quotas := map[string]qm.Quota{"codex:co0": quotaWithHit(live)}

	if got := PickLimitHit(owed, []string{"codex:co0"}, nil, quotas, now, nil); got != owed {
		t.Fatal("an owed hit must win over the readings")
	}
	if got := PickLimitHit(nil, []string{"codex", "codex:co0"}, nil, quotas, now, nil); got == nil || got.Until == nil || *got.Until != "2026-12-05T10:00:00.000Z" {
		t.Fatalf("live hit not found: %+v", got)
	}
	if got := PickLimitHit(nil, []string{"codex"}, nil, quotas, now, nil); got != nil {
		t.Fatal("a key with no hit must not block")
	}
}

func TestPickLimitHitIgnoresExpiredAndOtherModelBuckets(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 9, 30, 0, 0, time.UTC)
	expired := hitWithUntil("2026-12-05T09:00:00.000Z", nil)
	if got := PickLimitHit(nil, []string{"k"}, nil, map[string]qm.Quota{"k": quotaWithHit(expired)}, now, nil); got != nil {
		t.Fatal("an expired hit must not block")
	}
	gptBucket := qm.AgyClaudeGPTBucket
	gpt := hitWithUntil("2026-12-05T10:00:00.000Z", &gptBucket)
	quotas := map[string]qm.Quota{"k": quotaWithHit(gpt)}
	model := "gemini-3.8-flash-low"
	if got := PickLimitHit(nil, []string{"k"}, &model, quotas, now, nil); got != nil {
		t.Fatal("a bucket that does not cover the running model must not block")
	}
	weeklyBucket := qm.AgyGeminiWeeklyBucket
	weekly := hitWithUntil("2026-12-06T10:00:00.000Z", &weeklyBucket)
	quotas = map[string]qm.Quota{"k": quotaWithHit(weekly)}
	if got := PickLimitHit(nil, []string{"k"}, &model, quotas, now, nil); got == nil {
		t.Fatal("a weekly gemini hit must block a gemini bot")
	}
	claudeModel := "claude-opus-5-5-high"
	if got := PickLimitHit(nil, []string{"k"}, &claudeModel, quotas, now, nil); got != nil {
		t.Fatal("a weekly gemini hit must not block a claude bot")
	}
	gptWeeklyBucket := qm.AgyClaudeGPTWeeklyBucket
	gptWeekly := hitWithUntil("2026-12-06T10:00:00.000Z", &gptWeeklyBucket)
	quotas = map[string]qm.Quota{"k": quotaWithHit(gptWeekly)}
	if got := PickLimitHit(nil, []string{"k"}, &claudeModel, quotas, now, nil); got == nil {
		t.Fatal("a weekly claude/gpt hit must block a claude bot")
	}
	if got := PickLimitHit(nil, []string{"k"}, &model, quotas, now, nil); got != nil {
		t.Fatal("a weekly claude/gpt hit must not block a gemini bot")
	}
}

func TestBaseFromIdentitiesSharesTheDefaultOnlyWhenItDoes(t *testing.T) {
	t.Parallel()
	co0 := "co0"
	cc1 := "cc1"
	ids := []qm.IdentityCfg{
		{Name: "co0", Kind: "codex", Env: map[string]string{}},
		{Name: "co1", Kind: "codex", Env: map[string]string{"CODEX_HOME": "/h/co1"}},
		{Name: "cc1", Kind: "claude", Env: nil},
	}
	if got := BaseFromIdentities("codex", nil, ids); got != "codex" {
		t.Fatalf("no identity: %q", got)
	}
	if got := BaseFromIdentities("codex", sp("  "), ids); got != "codex" {
		t.Fatalf("blank identity: %q", got)
	}
	if got := BaseFromIdentities("codex", &co0, ids); got != "codex" {
		t.Fatalf("co0 shares the default: %q", got)
	}
	co1 := "co1"
	if got := BaseFromIdentities("codex", &co1, ids); got != "codex:co1" {
		t.Fatalf("co1 has its own home: %q", got)
	}
	if got := BaseFromIdentities("codex", &cc1, ids); got != "codex" {
		t.Fatalf("a claude identity of another kind shares the codex default: %q", got)
	}
	if got := BaseFromIdentities("codex", sp("missing"), ids); got != "codex:missing" {
		t.Fatalf("unknown identity keeps its own key: %q", got)
	}
}

func TestPickLimitHitSkipsAHitTheKeyIgnores(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 9, 30, 0, 0, time.UTC)
	five := "five_hour"
	quotas := map[string]qm.Quota{"claude:cc1": quotaWithHit(hitWithUntil("2026-12-05T10:00:00.000Z", &five))}
	ignore := func(key string, hit *qm.LimitHit) bool {
		return key == "claude:cc1" && hit.Bucket != nil && *hit.Bucket == "five_hour"
	}
	if got := PickLimitHit(nil, []string{"claude:cc1"}, nil, quotas, now, ignore); got != nil {
		t.Fatal("a five-hour hit on an identity without a five-hour window must not block")
	}
	if got := PickLimitHit(nil, []string{"claude:cc1"}, nil, quotas, now, nil); got == nil {
		t.Fatal("without the rule the hit blocks")
	}
}
