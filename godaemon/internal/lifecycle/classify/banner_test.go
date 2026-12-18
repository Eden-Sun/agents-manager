package classify

import (
	"os"
	"strings"
	"testing"
)

const connectionLost = `❯ 幫我把那段改掉
⏺ 我先看一下現在的實作。
  ⎿  Read daemon/src/lifecycle.rs

⏺ API Error: Connection lost mid-response. The response above may be incomplete.

✻ Baked for 5m 21s · done 12:56 AM
────────────────────────────────────────────
❯
────────────────────────────────────────────
  tony. | pt | HAI4.5 | 5h:- | 7d:-
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents
`

const agyWrappedHead = "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in"
const agyWrappedTail = "13m11s."
const agyJoined = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 13m11s."

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantLine(t *testing.T, screen, want string) {
	t.Helper()
	got, ok := APIErrorLine(screen)
	if !ok || got != want {
		t.Errorf("APIErrorLine = (%q, %v), want %q", got, ok, want)
	}
}

func wantNoLine(t *testing.T, screen string) {
	t.Helper()
	if got, ok := APIErrorLine(screen); ok {
		t.Errorf("APIErrorLine(%q) = %q, want none", screen, got)
	}
}

func TestConnectionLostIsTheLastThingOnScreen(t *testing.T) {
	wantLine(t, connectionLost, "API Error: Connection lost mid-response. The response above may be incomplete.")
}

func TestOtherAPIErrorVariantsCountToo(t *testing.T) {
	wantLine(t, "❯ hi\n⏺ API Error: 500 Internal Server Error\n\n✻ Worked for 3s · done 1:07 AM\n❯\n", "API Error: 500 Internal Server Error")
	wantLine(t, "❯ hi\n✻ API error · Retrying in 0s · attempt 1/10\n❯\n", "API error · Retrying in 0s · attempt 1/10")
}

func TestARetryThatRecoveredIsNotAnInterruption(t *testing.T) {
	wantNoLine(t, "❯ hi\n✻ API error · Retrying in 0s · attempt 1/10\n⏺ 好了，改完了。\n✻ Worked for 9s · done 1:07 AM\n❯\n")
}

func TestUsageLimitRefusalCountsAsAnError(t *testing.T) {
	screen := "❯ 用戶回報 cf2go\n" +
		"  ⎿  2 skills available\n" +
		"  ⎿  You've reached your Fable limit. Run /usage-credits to continue or switch models with /model.\n" +
		"✻ Crunched for 0s · done 4:11 PM\n" +
		"                  current: 2.1.266 · latest: 2.1.267 ✔ Update installed · Restart to update\n" +
		"─────────────────────────────────────────────────────────────────────────────────────────────\n" +
		"❯\n"
	wantLine(t, screen, "You've reached your Fable limit. Run /usage-credits to continue or switch models with /model.")
}

func TestCodex0157RateLimitSuggestionIsNotAnExhaustedQuota(t *testing.T) {
	screen := fixture(t, "codex-0.157-rate-limit-switch.txt")
	wantNoLine(t, screen)
	if IsQuotaLimit(screen) {
		t.Error("IsQuotaLimit(fixture) = true")
	}
	if IsQuotaExhaustion(screen) {
		t.Error("IsQuotaExhaustion(fixture) = true")
	}
	if !IsQuotaLimit("You've hit your weekly limit. Switch to gpt-6-luna for lower credit usage.") {
		t.Error("weekly limit banner not a quota limit")
	}
}

func TestCodexModelAtCapacityIsATurnErrorNotAQuotaLimit(t *testing.T) {
	screen := "› 幫我看一下 repo 狀態\n" +
		"■ Selected model is at capacity. Please try a different model.\n" +
		"›\n" +
		"  gpt-6.1-sol medium · ~/project/agents-manager · 5h 82% left · weekly 97% left\n"
	line, ok := APIErrorLine(screen)
	if !ok {
		t.Fatal("capacity line not found")
	}
	if line != "模型目前滿載，請換模型或稍後再試（Selected model is at capacity. Please try a different model.）" {
		t.Errorf("line = %q", line)
	}
	if IsQuotaLimit(line) || IsQuotaExhaustion(line) {
		t.Error("capacity line counted as quota")
	}
}

func TestTurnErrorKindTellsCapacityFromQuotaAndPlainAPIErrors(t *testing.T) {
	capacity, ok := APIErrorLine("› hi\n■ Selected model is at capacity. Please try a different model.\n\n›\n")
	if !ok {
		t.Fatal("capacity line not found")
	}
	if got := KindOf(capacity); got != "model_at_capacity" {
		t.Errorf("capacity kind = %q", got)
	}
	if got := KindOf("You've reached your 5-hour limit"); got != "quota_limit" {
		t.Errorf("quota kind = %q", got)
	}
	if got := KindOf("API Error: Connection lost mid-response."); got != "api_error" {
		t.Errorf("plain kind = %q", got)
	}
}

func TestACodexJSONErrorBannerIsATurnErrorWithTheReason(t *testing.T) {
	screen := "› 你是 `robins-hub-gd6afd` 的子 agent：先讀 console/AGENTS.md\n" +
		"■ {\"type\":\"error\",\"status\":400,\"error\":{\"type\":\"invalid_request_error\",\"message\":\"The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account.\"}}\n" +
		"›\n" +
		"  gpt-6.1-sol medium · ~/project/sample-agents/projects/rt · 5h 90% left · weekly 98% left\n"
	line, ok := APIErrorLine(screen)
	if !ok {
		t.Fatal("JSON error banner not found")
	}
	want := "API 拒絕這次請求（400 invalid_request_error）：The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account."
	if line != want {
		t.Errorf("line = %q, want %q", line, want)
	}
	if KindOf(line) != "api_error" || IsQuotaLimit(line) || IsQuotaExhaustion(line) {
		t.Errorf("JSON error classified as %q", KindOf(line))
	}
}

func TestJSONThatIsNotACodexErrorBannerIsLeftAlone(t *testing.T) {
	js := `{"type":"error","status":400,"error":{"type":"invalid_request_error","message":"nope"}}`
	wantNoLine(t, "› hi\n• 錯誤長這樣："+js+"\n\n›\n")
	wantNoLine(t, "› hi\n• 錯誤長這樣：\n  ■ "+js+"\n\n›\n")
	wantNoLine(t, "› hi\n■ {\"status\":200,\"ok\":true}\n\n›\n")
	wantNoLine(t, "› hi\n■ {壞掉的 JSON\n\n›\n")
}

func TestACodexContentBlockedBannerIsATurnError(t *testing.T) {
	screen := "› let it 同併children多一點\n" +
		"• Ran sed -n '548,665p' crates/am-lifecycle/src/lifecycle/stop.rs\n" +
		"  └ pub async fn purge_bot_dir(\n" +
		"    +288 lines (^t to view transcript)\n" +
		"ⓘ This content can’t be shown\n" +
		"  We take extra care with some cybersecurity requests. If you’re doing authorized security work, apply for Daybreak to get broader access.\n" +
		"  Learn more: https://help.openai.com/en/articles/20001326\n" +
		"  Apply for Daybreak: https://openai.com/form/enterprise-trusted-access-for-cyber/\n" +
		"› Ask Codex to do anything\n" +
		"  GPT-6.1-Sol medium · ~/project/agents-manager · 優化 CICD 測試\n"
	line, ok := APIErrorLine(screen)
	if !ok || line != contentBlocked {
		t.Fatalf("content blocked = (%q, %v)", line, ok)
	}
	if KindOf(line) != "api_error" || IsQuotaLimit(line) || IsQuotaExhaustion(line) {
		t.Error("content blocked classified as quota")
	}
	wantLine(t, "› hi\nⓘ This content can't be shown\n\n›\n", contentBlocked)
}

func TestAReplyThatQuotesTheContentBlockedBannerIsNotAnError(t *testing.T) {
	wantNoLine(t, "› 這是什麼\n• 畫面上的 ⓘ This content can’t be shown 是資安過濾。\n\n›\n")
	wantNoLine(t, "› 這是什麼\n• 長這樣：\n  ⓘ This content can’t be shown\n  We take extra care…\n\n›\n")
	wantNoLine(t, "› hi\nⓘ This content can’t be shown\n  Learn more: https://help.openai.com/\n\n› 改問別的\n• 好了，已經改完。\n\n›\n")
}

func TestAReplyThatQuotesTheCapacityMessageIsNotAnError(t *testing.T) {
	wantNoLine(t, "› 這是什麼意思\n• 畫面上的 ■ Selected model is at capacity 表示模型滿載，請換模型。\n\n›\n")
	wantNoLine(t, "› 解釋一下\n• Selected model is at capacity. Please try a different model.\n\n›\n")
	wantNoLine(t, "› 解釋一下\n• 這個錯誤長這樣：\n  ■ Selected model is at capacity. Please try a different model.\n\n›\n")
}

func TestACleanTurnHasNoError(t *testing.T) {
	wantNoLine(t, "❯ echo 1\n⏺ PONG\n✻ Worked for 0s · done 1:07 AM\n──────\n❯\n")
	wantNoLine(t, "❯ hi\n⏺ 這個 API Error 要自己處理\n✻ done\n❯\n")
	wantNoLine(t, "")
}

func TestAReplyLineThatMerelyStartsWithAPIErrorIsNotABanner(t *testing.T) {
	wantNoLine(t, "❯ 補上錯誤處理\n⏺ API error handling 已補上，測試也過了。\n✻ Worked for 9s · done 1:07 AM\n❯\n")
	wantNoLine(t, "❯ fix\n⏺ API errors are now retried three times.\n✻ done\n❯\n")
	wantLine(t, "❯ fix\n⏺ API Error: Request timed out.\n✻ done\n❯\n", "API Error: Request timed out.")
}

func TestBoxedLineIsUnwrapped(t *testing.T) {
	wantLine(t, "❯ hi\n│ ⏺ API Error: Connection lost mid-response. │\n│ ❯                                        │\n",
		"API Error: Connection lost mid-response.")
}

func TestAnAgyIndividualQuotaBannerIsDetectedFromTheScreen(t *testing.T) {
	line := "Individual quota reached for Gemini Pro. Resets in 1h 30m"
	wantLine(t, "❯ prompt\n"+line+"\n─────\n❯\n", line)
	if !IsQuotaLimit(line) || !IsQuotaExhaustion(line) {
		t.Error("agy individual quota not a quota limit/exhaustion")
	}
	if got, _ := AgyResetUntil(line, "2026-10-05T10:00:00Z"); got != "2026-10-05T11:30:00.000Z" {
		t.Errorf("AgyResetUntil = %q", got)
	}
}

func TestAnAgyThirdPartyQuotaBannerIsExhaustionNotARateLimitRetry(t *testing.T) {
	for _, line := range []string{
		"Third-party quota reached.",
		"Third-party quota reached for Claude Opus 4.5. Resets in 2h0m0s.",
	} {
		wantLine(t, "❯ prompt\n⚠ "+line+"\nError ID: 12ab\n─────\n❯\n", line)
		if !IsQuotaLimit(line) || !IsQuotaExhaustion(line) || KindOf(line) != "quota_limit" {
			t.Errorf("%q not quota exhaustion", line)
		}
		if !IsQuotaExhaustion("RESOURCE_EXHAUSTED (code 8): " + line) {
			t.Errorf("grpc-wrapped %q not exhaustion", line)
		}
	}
	if got, _ := AgyResetUntil("Third-party quota reached. Resets in 2h0m0s.", "2026-12-18T10:00:00Z"); got != "2026-12-18T12:00:00.000Z" {
		t.Errorf("AgyResetUntil = %q", got)
	}
	if IsQuotaExhaustion("third-party quota reachedness is a made-up word") {
		t.Error("prose counted as third-party quota banner")
	}
}

func TestARetryRowIsNotAFinalAPIError(t *testing.T) {
	for _, name := range []string{"claude-2.1.337-retry-529.txt", "claude-2.1.337-retry-429-usage-limit.txt"} {
		wantNoLine(t, fixture(t, name))
	}
}

func TestThe2_1_337APIErrorNoticeIsReadFromTheScreen(t *testing.T) {
	wantLine(t, fixture(t, "claude-2.1.337-api-error-400-notice.txt"), "API Error: 400 fake bad request")
}

func TestALimitBannerUnderThe2_1_337NoticeMarkerIsExhaustion(t *testing.T) {
	banner := "You've hit your session limit · resets 8pm (Asia/Taipei)"
	if !IsQuotaExhaustion("∷ " + banner) {
		t.Error("∷ notice banner not exhaustion")
	}
	if !IsQuotaExhaustion("⎿ " + banner) {
		t.Error("⎿ banner not exhaustion")
	}
	wantLine(t, "∷ "+banner, banner)
}

func TestAnAgyQuotaBannerAboveTheFeedbackSurveyIsStillTheTurnError(t *testing.T) {
	screen := "❯ prompt\n" + agyWrappedHead + "\n" + agyWrappedTail +
		"\n How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts\n"
	wantLine(t, screen, agyJoined)
	wantNoLine(t, "❯ prompt\n How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts\n")
}

func TestAWrappedAgyBannerWithAWarningGlyphIsDetectedFromTheScreen(t *testing.T) {
	screen := "❯ prompt\n" + agyWrappedHead + "\n" + agyWrappedTail + "\n─────\n❯\n"
	wantLine(t, screen, agyJoined)
	if !IsQuotaLimit(agyJoined) || !IsQuotaExhaustion(agyJoined) {
		t.Error("joined agy banner not quota exhaustion")
	}
	if KindOf(agyJoined) != "quota_limit" {
		t.Errorf("kind = %q", KindOf(agyJoined))
	}
	if got, _ := AgyResetUntil(agyJoined, "2026-10-24T10:00:00Z"); got != "2026-10-24T10:13:11.000Z" {
		t.Errorf("AgyResetUntil = %q", got)
	}
}

func TestAnAgyPrepaidBalanceBannerIsQuotaExhaustion(t *testing.T) {
	line := "Your organization's prepaid balance is insufficient. Contact your administrator to add funds."
	wantLine(t, "❯ prompt\n⚠ "+line+"\n─────\n❯\n", line)
	if !IsQuotaLimit(line) || !IsQuotaExhaustion(line) || KindOf(line) != "quota_limit" {
		t.Error("prepaid banner not quota exhaustion")
	}
	if !IsQuotaExhaustion("RESOURCE_EXHAUSTED (code 8): " + line) {
		t.Error("grpc-wrapped prepaid banner not exhaustion")
	}
	if !IsQuotaExhaustion("You have exhausted your quota on this model.") {
		t.Error("exhausted quota line not exhaustion")
	}
	if IsQuotaExhaustion("The prepaid balance is insufficient, so I cannot run this query.") {
		t.Error("prose counted as prepaid banner")
	}
}

func TestOnlyAnExhaustedAccountCountsAsAQuotaStopFailure(t *testing.T) {
	for _, yes := range []string{
		"You've hit your session limit · resets 5pm",
		"API Error: You've hit your weekly limit · resets Sep 20",
		"You've reached your usage limit",
		"usage_limit_exceeded",
		"Claude usage limit reached. Your limit will reset at 5pm",
		"Individual quota reached for Gemini Pro. Resets in 1h 30m",
	} {
		if !IsQuotaExhaustion(yes) {
			t.Errorf("IsQuotaExhaustion(%q) = false", yes)
		}
	}
	for _, no := range []string{"429 rate_limit", "overloaded_error", "API Error: 529 Overloaded", "You've hit your monthly spend limit", "API Error: 500"} {
		if IsQuotaExhaustion(no) {
			t.Errorf("IsQuotaExhaustion(%q) = true", no)
		}
	}
}

func TestAMentionOfUsageLimitInProseIsNotAnExhaustion(t *testing.T) {
	grokReply := "Here is how the usage limit works for SuperGrok.\nIf you see a usage limit warning, check /usage first.\n- usage limit reset: weekly"
	if IsQuotaExhaustion(grokReply) || IsQuotaLimit(grokReply) {
		t.Error("grok reply prose counted as exhaustion")
	}
	for _, d := range []string{
		"the request was rejected; the usage limit documentation is at docs.example",
		"retry policy: rate limit and usage limit errors are retried twice",
		"error while reading usage limit config: missing key",
		"API Error: usage limit exceeded for your team's monthly budget",
	} {
		if IsQuotaExhaustion(d) || IsQuotaLimit(d) {
			t.Errorf("prose %q counted", d)
		}
	}
	if IsQuotaExhaustion("You've hit your usage limit. " + strings.Repeat("x", 300)) {
		t.Error("over-length prose counted as exhaustion")
	}
}

func TestALongRealBannerUnderTheLengthCapIsStillAnExhaustion(t *testing.T) {
	head := "You've hit your usage limit · resets Sep 20 · "
	filler := "upgrade your plan for more capacity or ask your workspace admin to raise the limit "
	banner := []rune((head + strings.Repeat(filler, 3)))[:250]
	if len(banner) != 250 {
		t.Fatal("fixture length")
	}
	if !IsQuotaExhaustion(string(banner)) {
		t.Errorf("long banner not exhaustion: %s", string(banner))
	}
	if !IsQuotaExhaustion("API Error: " + string(banner)) {
		t.Error("API Error-prefixed long banner not exhaustion")
	}
}

func TestRealLimitBannersAreExhaustionsInGrokRepliesAndHookDetails(t *testing.T) {
	for _, banner := range []string{
		"You've hit your usage limit. Try again at 6:43 PM.",
		"You've reached your usage limit",
		"■ You've hit your usage limit. … try again at 6:43 PM.",
		"ERROR: You've hit your usage limit. Upgrade to Pro, or try again at Aug 8th, 2025 1:47 PM.",
		"API Error: You've hit your weekly limit · resets Sep 20",
		"Claude usage limit reached. Your limit will reset at 5pm",
		"usage_limit_exceeded",
	} {
		if !IsQuotaExhaustion(banner) {
			t.Errorf("IsQuotaExhaustion(%q) = false", banner)
		}
		if !IsQuotaExhaustion("Sure, here is the answer.\n" + banner + "\n") {
			t.Errorf("embedded %q not exhaustion", banner)
		}
	}
	if !IsQuotaExhaustion("Summary of the run.\n⏺ You've reached your usage limit. Try again at 6:43 PM.\n") {
		t.Error("grok reply banner not exhaustion")
	}
}

func TestTheTokenCountTrailerDoesNotHideTheLimitBanner(t *testing.T) {
	if !isTokenCount("0 tokens") || !isTokenCount("1,234 tokens") || isTokenCount("tokens") || isTokenCount("API error handling tokens") {
		t.Error("token count trailer classification")
	}
	screen := "❯ ping\n\nYou've reached your Fable limit. Run /usage-credits to continue or switch models with /model.\n\n0 tokens\n─────\n❯\n─────\n  tony. | agents-manager | Fable 5.1 | 5h:67% | F5:0%\n"
	wantLine(t, screen, "You've reached your Fable limit. Run /usage-credits to continue or switch models with /model.")
}

func TestARealLimitDetailFromCodexGrokTerminalAndAgyIsQuotaExhaustion(t *testing.T) {
	for _, d := range []string{
		"ERROR: You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits or try again at Oct 3rd, 2:00 PM.",
		"ERROR: You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/codex/settings/usage to purchase more credits.",
		"You hit your weekly limit.",
		"⚠ Usage limit reached · limit resets 11am (Asia/Taipei)",
		"Usage limit reached · continuing automatically at 3:00pm",
		"Usage limit reached again · continuing automatically at 3:00pm",
		"generating and executing: RESOURCE_EXHAUSTED (code 8): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 13m11s.",
		"generating and executing: transport error (ResourceExhausted, HTTP 429): RESOURCE_EXHAUSTED (code 8): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 13m11s.",
		"usage_limit_reached",
		`{"type":"error","error":{"type":"usage_limit_reached","message":"The usage limit has been reached. Your limit resets at 2026-11-25T10:00:00Z.","resets_at":1795000000,"plan_type":"plus","request_id":"req_0000000000000000000000000000000000000000000000000000000000000000"}}`,
	} {
		if !IsQuotaExhaustion(d) {
			t.Errorf("IsQuotaExhaustion(%q) = false", d)
		}
	}
}

func TestRealMentionsOfLimitsInProseAreNotQuotaExhaustion(t *testing.T) {
	for _, m := range []string{
		"/upgrade to increase your usage limit.",
		"排進佇列等了 12 分鐘：目標身分沒有額度（ERROR: You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage）",
		"- **辨識不能放寬：** 必須同時看到「N-hour usage limit」和兩個選項才算是這個選單",
		"- **改法**：`is_quota_exhaustion` 改為逐行判。",
		"codex 畫面上顯示「You have 2 usage limit reset available」",
		"- 認出 usage_limit 代碼那條就好，句中提到不算",
	} {
		if IsQuotaExhaustion(m) {
			t.Errorf("prose %q counted as exhaustion", m)
		}
	}
}

func TestAnAgyFiveHourBannerIsExhaustion(t *testing.T) {
	for _, line := range []string{
		"5-hour usage limit reached",
		"⚠ 5-hour usage limit reached.",
		"RESOURCE_EXHAUSTED (code 8): 5-hour usage limit reached",
		"5-hour usage limit reached · Select another model",
	} {
		if !IsQuotaExhaustion(line) {
			t.Errorf("IsQuotaExhaustion(%q) = false", line)
		}
	}
}

func TestAnAgyFiveHourBannerIsPickedFromTheScreen(t *testing.T) {
	wantLine(t, "❯ prompt\n⚠ 5-hour usage limit reached.\n─────\n❯\n", "5-hour usage limit reached.")
}

func TestAProseMentionOfTheFiveHourLimitIsNotABannerAndNotExhaustion(t *testing.T) {
	line := "I think the 5-hour usage limit reached its cap yesterday, so…"
	if IsQuotaExhaustion(line) {
		t.Error("prose counted as exhaustion")
	}
	if KindOf(line) != "api_error" {
		t.Errorf("kind = %q", KindOf(line))
	}
}

func TestAnAgyQuotaLineThatIsNotAHitIsNotABanner(t *testing.T) {
	quoted := "❯ 幫我查一下\n■ 你看到的是 Individual quota reached. Resets in 1h 30m\n─────\n❯\n"
	wantNoLine(t, quoted)
	if IsQuotaLimit("Individual quota reached. Upgrade your plan.") {
		t.Error("no-reset quota line counted")
	}
	wantNoLine(t, "❯ x\nIndividual quota reached. Upgrade your plan.\n─────\n❯\n")
	wantNoLine(t, "❯ x\n13m11s.\n─────\n❯\n")
	wantNoLine(t, "❯ x\n⚠ Individual quota reached. Resets in\nPlease wait a while.\n─────\n❯\n")
	wantNoLine(t, "❯ x\nHow's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n─────\n>\n─────\n? for shortcuts\n")
	prose := "The quota reached its limit; resets in spring."
	if IsQuotaLimit(prose) || IsQuotaExhaustion(prose) {
		t.Error("prose counted")
	}
	wantNoLine(t, "❯ x\n"+prose+"\n─────\n❯\n")
}

func TestAnOrdinaryReplyThatStartsLikeABannerIsNotAnExhaustion(t *testing.T) {
	for _, reply := range []string{
		"You've used 80% of your weekly limit so far.",
		"You've hit your weekly goal for the sprint, nice work!",
		"You've reached your goal; the limit was raised in the config.",
		"You've hit your session limit recovery plan is in the doc.",
	} {
		if IsQuotaExhaustion(reply) {
			t.Errorf("reply %q counted as exhaustion", reply)
		}
	}
	wantNoLine(t, "⏺ You've used 80% of your weekly limit so far.\n\n❯ \n  gpt-6-sol medium · ~/p · 5h 40% left · weekly 80% left\n")
	if !IsQuotaLimit("You've reached your usage limit.") {
		t.Error("usage limit banner not quota limit")
	}
}

func TestAFableLimitIsQuotaLimitNotAConnectionError(t *testing.T) {
	if IsQuotaLimit("API Error: Connection lost mid-response. The response above may be incomplete.") {
		t.Error("connection loss counted")
	}
}

func TestMuse503RetryLoopIsParsedButNotAFinalAPIError(t *testing.T) {
	screen := fixture(t, "muse-claude-503-retry-attempt-23.txt")
	wantNoLine(t, screen)
	var row string
	for _, l := range strings.Split(screen, "\n") {
		if r, ok := RetryStatusRow(strings.TrimRight(l, "\r")); ok {
			row = r
		}
	}
	got, ok := ParseUpstreamRetry("✻ " + row)
	if !ok || got.Status != 503 || got.Attempt != 23 || got.Max != 300 || !got.Sustained() {
		t.Fatalf("ParseUpstreamRetry = %+v, %v", got, ok)
	}
	if got.Row != "503 Facebook | Error · retrying in 15s · attempt 23/300" {
		t.Errorf("Row = %q", got.Row)
	}
}

func TestUpstreamRetrySustainedNeedsA5xxAndEnoughAttempts(t *testing.T) {
	cases := []struct {
		line      string
		status    int
		attempt   int
		sustained bool
	}{
		{"✻ 503 Facebook | Error · retrying in 15s · attempt 2/300", 503, 2, false},
		{"✻ 503 Facebook | Error · retrying in 15s · attempt 3/300", 503, 3, true},
		{"✻ 529 Overloaded · retrying in 4s · attempt 4/300", 529, 4, true},
		{"✻ 429 Too many requests · retrying in 4s · attempt 40/300", 429, 40, false},
	}
	for _, c := range cases {
		got, ok := ParseUpstreamRetry(c.line)
		if !ok || got.Status != c.status || got.Attempt != c.attempt || got.Sustained() != c.sustained {
			t.Errorf("%q => %+v, %v", c.line, got, ok)
		}
	}
	for _, no := range []string{
		"  ✻ 503 Facebook | Error · retrying in 15s · attempt 23/300",
		"503 Facebook | Error · retrying in 15s · attempt 23/300",
		"✻ API error · Retrying in 3s · attempt 5/10",
		"⏺ API Error: 503 Facebook | Error",
	} {
		if got, ok := ParseUpstreamRetry(no); ok {
			t.Errorf("%q parsed as %+v", no, got)
		}
	}
}
