package msgtranslate

import (
	"context"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	src504 = "The 504 comes from GitHub, not AG Man's own server. The check for new codex versions asks GitHub for the latest 100 codex releases."
	good   = "504 錯誤來自 GitHub，而不是 AG Man 自己的伺服器。"
)

var (
	bg           = context.Background()
	continuation = regexp.MustCompile(`\\\n\s*`)
)

type liveClock struct {
	*portstest.FakeClock
	offset time.Duration
}

func (c *liveClock) Now() time.Time { return time.Now().Add(c.offset) }

type call struct {
	req claudeapi.UseRequest
	opt claudeapi.Options
}

type fakeAPI struct {
	mu      sync.Mutex
	calls   []call
	replies []string
	err     func(call) *claudeapi.Error
	gate    chan struct{}
}

func (f *fakeAPI) Complete(_ context.Context, req claudeapi.UseRequest, opt claudeapi.Options) (claudeapi.Reply, *claudeapi.Error) {
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := call{req, opt}
	f.calls = append(f.calls, c)
	if f.err != nil {
		if e := f.err(c); e != nil {
			return claudeapi.Reply{}, e
		}
	}
	text := "  你好 `code`  "
	if len(f.replies) > 0 {
		text, f.replies = f.replies[0], f.replies[1:]
	}
	model := opt.Model
	if model == "" {
		model = "claude-haiku-5-5"
	}
	in, out := int64(10), int64(5)
	return claudeapi.Reply{Text: text, Model: model, StopReason: "end_turn", Usage: &claudeapi.Usage{InputTokens: &in, OutputTokens: &out}}, nil
}

func (f *fakeAPI) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type rig struct {
	*Service
	t     *testing.T
	clock *liveClock
	api   *fakeAPI
	use   UseInfo
	jev   []float64
	jevN  int
	sent  []map[string]any
}

func newRig(t *testing.T, replies ...string) *rig {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	r := &rig{t: t, api: &fakeAPI{replies: replies}, use: UseInfo{Effort: "low", Provider: claudeapi.ProviderAnthropic, RetryModel: "claude-sonnet-5-5"}}
	r.clock = &liveClock{FakeClock: portstest.NewFakeClock(ports.UnixMillis(time.Now().UnixMilli()))}
	r.Service = &Service{
		API: r.api, Store: store, Files: localfs.New(), Clock: r.clock, DataDir: t.TempDir(),
		Use:     func(context.Context) UseInfo { return r.use },
		MinProb: func(context.Context) float64 { return 0.5 },
		Jev: func(context.Context, string, string, string) *float64 {
			if r.jevN >= len(r.jev) {
				return nil
			}
			p := r.jev[r.jevN]
			r.jevN++
			return &p
		},
		Inbox: func(_ context.Context, key, manager string, payload map[string]any) error {
			r.sent = append(r.sent, map[string]any{"key": key, "manager": manager, "payload": payload})
			return nil
		},
	}
	return r
}

func (r *rig) exec(q string, args ...any) {
	r.t.Helper()
	if err := r.Store.Write(bg, func(c db.CoreConn) error {
		_, err := c.ExecContext(bg, q, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) seedMessage(id, role, content string) {
	r.exec("INSERT OR IGNORE INTO projects (id, path, label, host, created_at) VALUES ('P1','/srv/p1','p1','local','t')")
	r.exec("INSERT OR IGNORE INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('B1','P1','b1','claude','tok','t')")
	r.exec("INSERT OR IGNORE INTO conversations (id, bot_id, created_at) VALUES ('C1','B1','t')")
	r.exec("INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,'C1',?,?,'hook','t')", id, role, content)
}

func (r *rig) path(id, content string) string { return CachePath(r.DataDir, CacheKey(id, content)) }

func (r *rig) models() []string {
	var out []string
	for _, c := range r.api.calls {
		m := c.opt.Model
		if m == "" {
			m = "claude-haiku-5-5"
		}
		out = append(out, m)
	}
	return out
}

func (r *rig) age(path string) {
	old := time.Now().Add(-120 * time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		r.t.Fatal(err)
	}
}

func rejected(e *apierr.Error, reason string) bool {
	return IsQualityRejection(e) && e.Body["reason"] == reason
}

func TestPromptKeepsCodeNamesAndTargetsZhTW(t *testing.T) {
	r := BuildRequest("Run `cargo test` in /tmp")
	sys := *r.System
	for _, want := range []string{"Translate the English parts", "Keep existing Traditional Chinese text", "do not rewrite", "Never output Japanese", "version numbers", "Convert Simplified Chinese", "Company names", "CTBC, MIA02, UAT, PR"} {
		if !strings.Contains(sys, want) {
			t.Fatal(want)
		}
	}
	for _, want := range []string{"<source>\nRun `cargo test` in /tmp\n</source>", "原文中已經是中文（繁體）的段落、引用、名稱請原樣保留", "不要改寫或重譯", "簡體段落請轉成台灣繁體", "版本號", "指令", "產品名稱與縮寫照原文保留"} {
		if !strings.Contains(r.Prompt, want) {
			t.Fatal(want)
		}
	}
	if r.UseCase != "message_translate" || r.MaxTokens != 8000 || r.Format != nil {
		t.Fatal(r)
	}
}

func TestPromptsAndConstantsMatchRust(t *testing.T) {
	raw, err := os.ReadFile("../../../daemon/src/message_translate.rs")
	if err != nil {
		t.Fatal(err)
	}
	flat := func(s string) string {
		return strings.Join(strings.Fields(strings.ReplaceAll(continuation.ReplaceAllString(s, ""), `\"`, `"`)), " ")
	}
	rust := flat(string(raw))
	for name, want := range map[string]string{
		"SYSTEM": system, "prompt": strings.TrimSuffix(promptHead, "\n<source>\n"), "retry japanese": retryJapanese, "retry structure": retryStructure, "retry echo": retryEcho,
		"PQ_SYSTEM": pqSystem, "meta sql": messageMetaSQL, "row sql": messageRowSQL, "report sql": reportMessageSQL, "manager sql": projectManagerSQL,
		"prompt version": `const PROMPT_VERSION: &str = "` + promptVersion + `";`, "pq version": `const PQ_PROMPT_VERSION: &str = "` + pqPromptVersion + `";`,
		"max chars": "const MAX_CHARS: usize = 20_000;", "max out": "const MAX_OUT_TOKENS: u32 = 8_000;", "pq chars": "const PQ_MAX_CHARS: usize = 12_000;",
		"pq questions": "const PQ_MAX_QUESTIONS: usize = 8;", "pq out": "const PQ_MAX_OUT_TOKENS: u32 = 6_000;", "report window": "const REPORT_WINDOW_SECS: i64 = 600;",
		"redo": "const REDO_COOLDOWN: std::time::Duration = std::time::Duration::from_secs(60);", "fallback": `const RETRY_FALLBACK_MODEL: &str = "` + retryFallbackModel + `";`,
	} {
		if !strings.Contains(rust, flat(want)) {
			t.Errorf("%s 與 Rust 不一致", name)
		}
	}
	if MaxChars != 20000 || maxOutTokens != 8000 || PQMaxChars != 12000 || PQMaxQuestions != 8 || pqMaxOutTokens != 6000 || reportWindow != 600*time.Second || redoCooldown != time.Minute {
		t.Fatal("常數")
	}
}

func TestMixedMessagesAreNotUntranslated(t *testing.T) {
	source := "Please review the deployment plan for the API service before Friday, the team needs it.\n這是引用：OK。"
	if got := LocalReason(source, "請在週五前檢視 API 服務的部署計畫，團隊需要它。\n這是引用：OK。"); got != "" {
		t.Fatal(got)
	}
	if got := LocalReason(source, source); got == "" {
		t.Fatal("英文原樣留下要被擋")
	}
	if got := LocalReason("The user said thanks.", "ユーザーはありがとうと言いました。"); got != "japanese_output" {
		t.Fatal(got)
	}
}

func TestCleanReplyStripsSourceTags(t *testing.T) {
	for in, want := range map[string]string{
		"<source>\n你好\n</source>": "你好", "  你好  ": "你好", "前言 <source>你好</source> 後記": "你好", "你好</source>": "你好", "<source>你好": "你好",
	} {
		if got := CleanReply(in); got != want {
			t.Fatalf("%q → %q", in, got)
		}
	}
}

func TestProseStatsCountsOnlyProseLettersAndCJK(t *testing.T) {
	latin, cjk := ProseStats("Hello 世界 `code here` https://example.com/abc\n```\nfenced words\n```\nテスト ok")
	if latin != 7 || cjk != 5 {
		t.Fatal(latin, cjk)
	}
}

func TestNextEffortClimbsOneTierAndStaysAtMax(t *testing.T) {
	for in, want := range map[string]string{"low": "medium", "medium": "high", "high": "xhigh", "xhigh": "max", "max": "max", "": "xhigh", "bogus": "xhigh", " low ": "medium"} {
		if got := NextEffort(in); got != want {
			t.Fatal(in, got)
		}
	}
	for in, want := range map[string]string{"none": "low", "low": "medium", "max": "max", "": "high", "bogus": "high"} {
		if got := NextEffortFor(claudeapi.ProviderOpenAI, in); got != want {
			t.Fatal(in, got)
		}
	}
	if NextEffortFor(claudeapi.ProviderAnthropic, "low") != "medium" {
		t.Fatal("anthropic 走自己的清單")
	}
}

func TestMarkdownTableRepairOnlyTouchesSeparatorRows(t *testing.T) {
	broken := "| a | b | c |\n|---|:--:|\n| 1 | 2 | 3 |"
	if got := RepairMarkdownTables(broken); got != "| a | b | c |\n|---|:--:|---|\n| 1 | 2 | 3 |" {
		t.Fatal(got)
	}
	wide := "  | a | b |\r\n  |---|---|---|---|\r\n| 1 | 2 |"
	if got := RepairMarkdownTables(wide); got != "  | a | b |\r\n  |---|---|\r\n| 1 | 2 |" {
		t.Fatalf("%q", got)
	}
	fenced := "```\n| a | b | c |\n|---|\n```"
	if RepairMarkdownTables(fenced) != fenced {
		t.Fatal("程式碼區塊內不處理")
	}
	fine := "| a | b |\n|---|---|\n| 1 | 2 |\n\n# title\n|---|"
	if RepairMarkdownTables(fine) != fine {
		t.Fatal("欄數相同不動")
	}
	nine := "| " + strings.Repeat("h | ", 9) + "\n|" + strings.Repeat("---|", 7) + "\n| " + strings.Repeat("c | ", 9)
	if got := RepairMarkdownTables(nine); strings.Count(strings.Split(got, "\n")[1], "---") != 9 {
		t.Fatal(got)
	}
}

func TestEchoThenGoodCachesTheGoodResult(t *testing.T) {
	r := newRig(t, src504, good)
	r.use.RetryModel = ""
	a, err := r.Translate(bg, "m_retry", src504)
	if err != nil || r.api.n() != 2 || a["cached"] != false || a["translation"] != good {
		t.Fatal(a, err)
	}
	first, second := r.api.calls[0], r.api.calls[1]
	if strings.Contains(first.req.Prompt, "IMPORTANT") || !strings.HasPrefix(second.req.Prompt, retryEcho+"\n") || second.opt.Effort != "medium" || first.opt.Effort != "" {
		t.Fatal("重試的請求直說上次原樣回傳", second.opt)
	}
	b, err := r.Translate(bg, "m_retry", src504)
	if err != nil || b["cached"] != true || b["translation"] != good || r.api.n() != 2 {
		t.Fatal(b, err)
	}
}

func TestEchoTwiceFailsWritesAMarkerAndForceSkipsIt(t *testing.T) {
	r := newRig(t, src504, src504)
	_, err := r.Translate(bg, "m_fail", src504)
	if r.api.n() != 2 || !rejected(err, "untranslated") || err.Body["translation"] != src504 || err.Status != 422 {
		t.Fatal(err)
	}
	detail := err.Body["detail"].(RejectDetail)
	if detail.Check != "untranslated" || !detail.Identical || detail.Attempts != 2 || !reflect.DeepEqual(detail.Models, []string{"claude-haiku-5-5", "claude-sonnet-5-5"}) {
		t.Fatal(detail)
	}
	path := r.path("m_fail", src504)
	marker, ok := r.loadRejection(bg, path)
	if !ok || *marker.Rejected != "untranslated" || *marker.RejectedTranslation != src504 || marker.RejectDetail.Attempts != 2 {
		t.Fatal("寫入負面標記", marker)
	}
	if _, ok := r.load(bg, path); ok {
		t.Fatal("標記不是譯文")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	if _, err := r.Translate(bg, "m_fail", src504); !rejected(err, "untranslated") || r.api.n() != 2 {
		t.Fatal("命中負面標記不調用 API", err)
	}
	_, _ = r.TranslateWith(bg, "m_fail", src504, true)
	if r.api.n() != 3 || r.models()[2] != "claude-sonnet-5-5" {
		t.Fatal("force 略過標記，首次就用升級模型", r.models())
	}
}

func TestAnInvalidCachedTranslationIsReplacedByARejectionMarker(t *testing.T) {
	r := newRig(t, src504, src504)
	path := r.path("m_bad_cache", src504)
	if err := r.save(bg, path, CacheEntry{PromptVersion: promptVersion, Translation: src504}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.load(bg, path); ok {
		t.Fatal("英文譯文不算命中")
	}
	if _, err := r.Translate(bg, "m_bad_cache", src504); !IsQualityRejection(err) {
		t.Fatal(err)
	}
	if m, ok := r.loadRejection(bg, path); !ok || *m.Rejected != "untranslated" {
		t.Fatal("無效舊譯文被負面標記取代")
	}
	if _, err := r.Translate(bg, "m_bad_cache", src504); err == nil || r.api.n() != 2 {
		t.Fatal("第二次開啟命中負面標記")
	}
}

func TestCachedKanaEnglishAndLowFidelityEntriesAreMisses(t *testing.T) {
	r := newRig(t)
	path := r.path("k", "x")
	entry := func(head string) CacheEntry {
		return CacheEntry{PromptVersion: promptVersion, Translation: "使用者引用了「ありがとう」這句話，意思是謝謝。", SourceHead: &head}
	}
	_ = r.save(bg, path, entry("The user quoted 「ありがとう」, meaning thanks."))
	if _, ok := r.load(bg, path); !ok {
		t.Fatal("原文有假名：譯文保留假名仍是命中")
	}
	_ = r.save(bg, path, entry("The user said thanks."))
	if _, ok := r.load(bg, path); ok {
		t.Fatal("原文沒有假名：譯文出現假名不算命中")
	}
	low := "low_fidelity"
	_ = r.save(bg, path, CacheEntry{PromptVersion: promptVersion, Rejected: &low})
	if _, ok := r.loadRejection(bg, path); ok {
		t.Fatal("舊的 low_fidelity 標記不擋")
	}
	r.api.replies = []string{good}
	p := r.path("m_old", src504)
	_ = r.save(bg, p, CacheEntry{PromptVersion: promptVersion, Rejected: &low})
	if out, err := r.Translate(bg, "m_old", src504); err != nil || out["translation"] != good || r.api.n() != 1 {
		t.Fatal("舊標記被忽略並重翻", out, err)
	}
}

func TestRedoOverwritesTheCacheAndKeepsTheOldOneOnFailure(t *testing.T) {
	r := newRig(t, "不該被用到")
	path := r.path("m_redo", src504)
	_ = r.save(bg, path, CacheEntry{Translation: "舊譯文", Model: "old", PromptVersion: promptVersion})
	same, err := r.TranslateRedo(bg, "m_redo", src504)
	if err != nil || same["translation"] != "舊譯文" || r.api.n() != 0 {
		t.Fatal("60 秒內重按不打 API", same, err)
	}
	r.age(path)
	r.api.replies = []string{src504, src504}
	if _, err := r.TranslateRedo(bg, "m_redo", src504); !IsQualityRejection(err) || r.api.n() != 2 {
		t.Fatal(err, r.api.n())
	}
	if hit, ok := r.load(bg, path); !ok || hit.Translation != "舊譯文" {
		t.Fatal("失敗保留舊譯文，不寫負面標記覆蓋")
	}
	r.age(path)
	fresh := "新的 GitHub 504 來源說明，不是 AG Man 自己的伺服器。"
	r.api.replies = []string{fresh}
	ok, err := r.TranslateRedo(bg, "m_redo", src504)
	if err != nil || ok["cached"] != false || r.api.n() != 3 {
		t.Fatal(ok, err)
	}
	if hit, _ := r.load(bg, path); hit.Translation != fresh {
		t.Fatal(hit.Translation)
	}
}

func TestJapaneseOutputRetriesNamesTheFailureAndRejectsAfterTwo(t *testing.T) {
	jp := "サーバーは 504 を返しました。"
	r := newRig(t, jp, good)
	out, err := r.Translate(bg, "m_jp", src504)
	if err != nil || out["translation"] != good || !strings.HasPrefix(r.api.calls[1].req.Prompt, retryJapanese) {
		t.Fatal(out, err)
	}
	r2 := newRig(t, jp, jp)
	if _, err := r2.Translate(bg, "m_jp2", src504); !rejected(err, "japanese_output") {
		t.Fatal(err)
	}
}

func TestBrokenMarkdownStructureRetriesAndRejectsAfterTwoFailures(t *testing.T) {
	source := "Here is the comparison table for the two deployment options we discussed.\n\n| Option | Cost |\n|---|---|\n| Alpha | Low |\n"
	broken := "以下是我們討論的兩個部署選項的比較表。\n\nAlpha 成本低"
	r := newRig(t, broken, broken)
	_, err := r.Translate(bg, "m_md", source)
	if !rejected(err, "markdown_structure") || !strings.HasPrefix(r.api.calls[1].req.Prompt, retryStructure) {
		t.Fatal(err)
	}
}

func TestARejectedFirstReplyRetriesOnceAtTheNextEffort(t *testing.T) {
	r := newRig(t, src504, good)
	r.use = UseInfo{Effort: "low", Provider: claudeapi.ProviderAnthropic}
	out, err := r.Translate(bg, "m_eff", src504)
	if err != nil || out["effort"] != "medium" || r.api.calls[1].opt.Effort != "medium" || !reflect.DeepEqual(r.models(), []string{"claude-haiku-5-5", "claude-haiku-5-5"}) {
		t.Fatal("不升級時同模型、effort 往上一階", out, err)
	}
	hit, _ := r.load(bg, r.path("m_eff", src504))
	if *hit.Effort != "medium" || len(hit.AttemptLog) != 2 || *hit.AttemptLog[0].Reason != "untranslated" || hit.AttemptLog[0].Text == nil || !hit.AttemptLog[1].SameAsFinal || hit.AttemptLog[1].Text != nil {
		t.Fatal(hit.AttemptLog)
	}
	top := newRig(t, src504, good)
	top.use = UseInfo{Effort: "max", Provider: claudeapi.ProviderAnthropic}
	if _, err := top.Translate(bg, "m_top", src504); err != nil || top.api.calls[1].opt.Effort != "max" {
		t.Fatal("已經最高就停在 max", err)
	}
	oa := newRig(t, src504, good)
	oa.use = UseInfo{Effort: "low", Provider: claudeapi.ProviderOpenAI}
	if _, err := oa.Translate(bg, "m_oa", src504); err != nil || oa.api.calls[1].opt.Effort != "medium" {
		t.Fatal(err)
	}
}

func TestUntranslatedRetryUpgradesToTheRetryModelAtTheConfiguredEffort(t *testing.T) {
	r := newRig(t, src504, good)
	out, err := r.Translate(bg, "m_up", src504)
	if err != nil || !reflect.DeepEqual(r.models(), []string{"claude-haiku-5-5", "claude-sonnet-5-5"}) || r.api.calls[1].opt.Effort != "" || out["model"] != "claude-sonnet-5-5" || out["translation"] != good {
		t.Fatal("升級重試的 effort 照設定，不額外提高", out, err)
	}
	if _, has := out["effort"]; has {
		t.Fatal(out)
	}
	hot := newRig(t, src504, good)
	hot.use.RetryModel = "claude-opus-5-5"
	if _, err := hot.Translate(bg, "m_hot", src504); err != nil || hot.models()[1] != "claude-opus-5-5" {
		t.Fatal("每次呼叫都重讀設定", hot.models())
	}
	forced := newRig(t, good)
	if out, err := forced.TranslateWith(bg, "m_force", src504, true); err != nil || !reflect.DeepEqual(forced.models(), []string{"claude-sonnet-5-5"}) || out["translation"] != good {
		t.Fatal(forced.models(), err)
	}
}

func TestAQualityRetryFallsBackToSonnetWhenOpenAIIsOff(t *testing.T) {
	r := newRig(t, src504, good)
	r.use.RetryModel = "gpt-6-luna"
	r.api.err = func(c call) *claudeapi.Error {
		if c.opt.Model == "gpt-6-luna" {
			return &claudeapi.Error{Kind: claudeapi.KindOpenAINotConfigured, Detail: "[openai_api] enabled 沒有開"}
		}
		return nil
	}
	out, err := r.Translate(bg, "m_fb", src504)
	if err != nil || !reflect.DeepEqual(r.models(), []string{"claude-haiku-5-5", "gpt-6-luna", "claude-sonnet-5-5"}) || out["model"] != "claude-sonnet-5-5" {
		t.Fatal(r.models(), err)
	}
}

func TestUpstreamErrorsMapToNamedResponsesAndSendNothingMore(t *testing.T) {
	cases := []struct {
		kind   claudeapi.Kind
		status int
		reason string
	}{
		{claudeapi.KindDisabled, 409, "claude_api_not_configured"}, {claudeapi.KindNoKey, 409, "claude_api_not_configured"},
		{claudeapi.KindOpenAINotConfigured, 409, "openai_not_configured"}, {claudeapi.KindServer, 502, ""}, {claudeapi.KindBudget, 502, ""},
	}
	for _, c := range cases {
		r := newRig(t)
		r.use.RetryModel = ""
		r.api.err = func(call) *claudeapi.Error { return &claudeapi.Error{Kind: c.kind, Status: 529, Detail: "x"} }
		_, err := r.Translate(bg, "m_err", src504)
		if err == nil || err.Status != c.status || (c.reason != "" && err.Body["reason"] != c.reason) || r.api.n() != 1 {
			t.Fatal(c.kind, err)
		}
		if c.status == 502 && !strings.HasPrefix(err.Body["message"].(string), "translate_failed: ") {
			t.Fatal(err.Body)
		}
		if _, statErr := os.Stat(r.path("m_err", src504)); statErr == nil {
			t.Fatal("失敗不寫快取")
		}
	}
}

func TestJevScoresPickTheBetterAttemptAndLowScoresAreShownAsLowConfidence(t *testing.T) {
	content := "The server returned 504 Gateway Timeout."
	r := newRig(t, "伺服器回傳了 504 閘道超時。", "伺服器回應 504 Gateway Timeout（閘道逾時）。")
	r.use.RetryModel = ""
	r.jev = []float64{0.2, 0.9}
	res, err := r.Translate(bg, "m_jev", content)
	if err != nil || r.api.n() != 2 || r.jevN != 2 || res["translation"] != "伺服器回應 504 Gateway Timeout（閘道逾時）。" || res["low_confidence"] != false {
		t.Fatal(res, err)
	}
	if hit, _ := r.load(bg, r.path("m_jev", content)); hit.JevProb == nil || *hit.JevProb != 0.9 {
		t.Fatal(hit.JevProb)
	}
	low := newRig(t, "伺服器回傳了 504。", "伺服器逾時。")
	low.jev = []float64{0.2, 0.3}
	res, err = low.Translate(bg, "m_low", content)
	if err != nil || res["translation"] != "伺服器逾時。" || res["low_confidence"] != true || res["jev_prob"] != 0.3 || low.api.calls[1].opt.Effort != "medium" {
		t.Fatal("取分數較高的那次；低分不升級模型", res, err)
	}
	hit, _ := low.load(bg, low.path("m_low", content))
	if _, marked := low.loadRejection(bg, low.path("m_low", content)); !hit.LowConfidence || marked {
		t.Fatal("低分仍存快取、不寫負面標記")
	}
	again, _ := low.Translate(bg, "m_low", content)
	if again["cached"] != true || again["low_confidence"] != true || low.api.n() != 2 {
		t.Fatal(again)
	}
	none := newRig(t, "伺服器回傳了 504 閘道超時。")
	if res, err := none.Translate(bg, "m_nojev", content); err != nil || none.api.n() != 1 || res["jev_prob"] != nil || res["low_confidence"] != false {
		t.Fatal("Jev 不可用視為通過", res, err)
	}
}

func TestTheSecondCallHitsTheCacheAndTheStoredEntryMatchesSerde(t *testing.T) {
	r := newRig(t)
	r.seedMessage("m1", "assistant", "hello there")
	a, err := r.Translate(bg, "m1", "hello there")
	usage := a["usage"].(map[string]any)
	if err != nil || a["translation"] != "你好 `code`" || a["cached"] != false || a["cost_usd"] != 4e-06 || usage["input_tokens"] != int64(10) || usage["cache_read_input_tokens"] != nil {
		t.Fatal(a, err)
	}
	b, _ := r.Translate(bg, "m1", "hello there")
	if b["cached"] != true || b["cost_usd"] != 4e-06 || r.api.n() != 1 {
		t.Fatal(b)
	}
	if _, has := b["usage"]; has {
		t.Fatal("命中快取不帶 usage")
	}
	raw, _ := os.ReadFile(r.path("m1", "hello there"))
	got := string(raw)
	want := `{"translation":"你好 ` + "`code`" + `","model":"claude-haiku-5-5","prompt_version":"4","cost_usd":4e-6,"attempt_log":[{"model":"claude-haiku-5-5","cost_usd":4e-6,"same_as_final":true,"checks":{"japanese_output":false,"markdown_structure":false,"partially_untranslated":false,"untranslated":false}}],"message_id":"m1","bot_id":"B1","project_id":"P1","source_head":"hello there","translated_at":"`
	if !strings.HasPrefix(got, want) || strings.Contains(got, "low_confidence") || strings.Contains(got, "rejected") {
		t.Fatal(got)
	}
	if CacheKey("m1", "a") == CacheKey("m2", "a") || CacheKey("m1", "a") == CacheKey("m1", "b") {
		t.Fatal("快取鍵依 id 與內容")
	}
}

func TestSaveKeepsExistingRetrosWhenTheEntryHasNone(t *testing.T) {
	r := newRig(t)
	path := r.path("m_retro", "x")
	retro := Retro{At: "2026-11-20T00:00:00.000Z", MessageID: "m", BotID: "b", ProjectID: "p", Model: "x", PromptVersion: "4", Attempts: []AttemptLog{}, LocalChecks: map[string]any{}, Source: "s", Translation: "t"}
	_ = r.save(bg, path, CacheEntry{Translation: "舊", Model: "m", PromptVersion: promptVersion, Retros: []Retro{retro}})
	_ = r.save(bg, path, CacheEntry{Translation: "新", Model: "m", PromptVersion: promptVersion})
	if got, ok := r.readEntry(bg, path); !ok || got.Translation != "新" || len(got.Retros) != 1 || got.Retros[0].At != retro.At {
		t.Fatal(got)
	}
}

func TestAttemptLogsStoreFailedTextTruncatedAndSkipTheFinal(t *testing.T) {
	long := strings.Repeat("字", recordTextMaxRune+10)
	logs := attemptLogs([]attempt{{translation: long, model: "a", reason: "untranslated"}, {translation: "好", model: "b"}}, 1, "source")
	if logs[0].Text == nil || len([]rune(*logs[0].Text)) != recordTextMaxRune || !logs[0].TextTruncated || logs[0].SameAsFinal || logs[0].HasText || logs[0].Checks == nil {
		t.Fatal(logs[0])
	}
	if logs[1].Text != nil || logs[1].TextTruncated || !logs[1].SameAsFinal || logs[1].Reason != nil {
		t.Fatal(logs[1])
	}
}

type fakeZH struct{}

func (fakeZH) LocalApplies(text string) bool { return strings.Contains(text, "简体") }
func (fakeZH) ToTraditional(text string) string {
	return strings.ReplaceAll(text, "简体", "簡體")
}
func (fakeZH) Model() string { return "opencc-s2twp" }

func TestSimplifiedChineseIsConvertedLocallyWithoutAnAPICall(t *testing.T) {
	r := newRig(t)
	r.ZH = fakeZH{}
	r.seedMessage("m_zh", "assistant", "这是简体")
	out, err := r.Translate(bg, "m_zh", "这是简体")
	if err != nil || out["translation"] != "这是簡體" || out["model"] != "opencc-s2twp" || out["cached"] != false || out["cost_usd"] != 0.0 || r.api.n() != 0 {
		t.Fatal(out, err)
	}
	hit, ok := r.load(bg, r.path("m_zh", "这是简体"))
	if !ok || *hit.CostUSD != 0 || *hit.BotID != "B1" || !hit.AttemptLog[0].SameAsFinal {
		t.Fatal(hit)
	}
	again, _ := r.Translate(bg, "m_zh", "这是简体")
	if again["cached"] != true || r.api.n() != 0 {
		t.Fatal(again)
	}
}

func TestTheRouteIsUserOnlyAndRejectsNonAssistantUnknownEmptyAndLongMessages(t *testing.T) {
	r := newRig(t, good)
	r.seedMessage("m_user", "user", "hi")
	r.seedMessage("m_empty", "assistant", "  ")
	r.seedMessage("m_long", "assistant", strings.Repeat("a", MaxChars+1))
	r.seedMessage("m_ok", "assistant", src504)
	for _, c := range []struct {
		id     string
		user   bool
		status int
	}{{"m_ok", false, 403}, {"nope", true, 404}, {"m_user", true, 400}, {"m_empty", true, 400}, {"m_long", true, 422}} {
		_, err := r.PostTranslate(bg, c.user, c.id, false, false)
		if err == nil || err.Status != c.status || r.api.n() != 0 {
			t.Fatal(c.id, err)
		}
	}
	if _, err := r.PostTranslate(bg, true, "m_long", false, false); err.Body["error"] != "message_too_long" || err.Body["max_chars"] != MaxChars {
		t.Fatal(err.Body)
	}
	out, err := r.PostTranslate(bg, true, "m_ok", false, false)
	if err != nil || out["translation"] != good {
		t.Fatal(out, err)
	}
	r.api.replies = []string{"不該被用到"}
	if out, err := r.PostTranslate(bg, true, "m_ok", false, true); err != nil || out["cached"] != true || r.api.n() != 1 {
		t.Fatal("retranslate 走重翻：60 秒內沿用", out, err)
	}
}

func TestTheSameMessageInFlightMakesOneUpstreamCall(t *testing.T) {
	r := newRig(t, good)
	r.api.gate = make(chan struct{})
	results := make(chan map[string]any, 4)
	for i := 0; i < 4; i++ {
		go func() {
			out, _ := r.Translate(bg, "m_flight", src504)
			results <- out
		}()
	}
	close(r.api.gate)
	cached := 0
	for i := 0; i < 4; i++ {
		out := <-results
		if out["translation"] != good {
			t.Fatal(out)
		}
		if out["cached"] == true {
			cached++
		}
	}
	if r.api.n() != 1 || cached != 3 || len(r.flights) != 0 {
		t.Fatal("後到的等先到的，拿快取", r.api.n(), cached, len(r.flights))
	}
}

func TestTheReportGoesToTheProjectsManagerOncePerTenMinutesAndOnlyForUsers(t *testing.T) {
	r := newRig(t)
	content := strings.Repeat(src504, 3)
	r.seedMessage("m_rep", "assistant", content)
	r.seedMessage("m_plain", "assistant", "plain reply")
	r.seedMessage("m_user", "user", "hi")
	path := r.path("m_rep", content)
	_ = r.markRejected(bg, path, "untranslated", content, content, []string{"claude-haiku-5-5", "claude-sonnet-5-5"}, nil, nil, nil, nil)
	if _, err := r.PostTranslateReport(bg, true, "m_rep"); err == nil || err.Status != 409 || err.Body["reason"] != "no_manager" {
		t.Fatal(err)
	}
	r.exec("UPDATE bots SET role='manager' WHERE id='B1'")
	first, err := r.PostTranslateReport(bg, true, "m_rep")
	if err != nil || first["sent"] != true || first["manager_bot_id"] != "B1" || first["kind"] != "translate_report" || len(r.sent) != 1 {
		t.Fatal(first, err)
	}
	payload := r.sent[0]["payload"].(map[string]any)
	if !strings.HasPrefix(r.sent[0]["key"].(string), "translate-report:m_rep:") || r.sent[0]["manager"] != "B1" || payload["reason"] != "untranslated" || len([]rune(payload["source_head"].(string))) != 200 ||
		!strings.Contains(payload["summary"].(string), "譯文與原文相同：true，嘗試 2 次，模型 claude-haiku-5-5 → claude-sonnet-5-5") {
		t.Fatal(r.sent[0])
	}
	again, err := r.PostTranslateReport(bg, true, "m_rep")
	if err != nil || again["sent"] != false || again["reason"] != "duplicate" || len(r.sent) != 1 {
		t.Fatal("10 分鐘內只送一次", again, err)
	}
	r.clock.offset = 11 * time.Minute
	if later, err := r.PostTranslateReport(bg, true, "m_rep"); err != nil || later["sent"] != true || len(r.sent) != 2 {
		t.Fatal(later, err)
	}
	for id, status := range map[string]int{"m_plain": 409, "m_user": 400, "nope": 404} {
		if _, err := r.PostTranslateReport(bg, true, id); err == nil || err.Status != status {
			t.Fatal(id, err)
		}
	}
	if _, err := r.PostTranslateReport(bg, false, "m_rep"); err == nil || err.Status != 403 {
		t.Fatal("bot 呼叫回 403", err)
	}
}
