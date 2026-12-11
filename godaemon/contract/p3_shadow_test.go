package contract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

const (
	shadowBundlesEnv = "AM_P3_SHADOW_BUNDLES"
	shadowReportEnv  = "AM_P3_SHADOW_REPORT"
	shadowRequireEnv = "AM_P3_SHADOW_REQUIRE"
)

var traceKinds = []string{"http", "herdr_read", "herdr_write_intent", "herdr_event", "transcript_snap", "ws_out", "sse_out"}

var waitShape = regexp.MustCompile(`^(W[0-9][A-Z]? #[0-9]+|P3-[0-9a-z-]+ #[0-9]+|rec-gap: .+)$`)

type shadowScenario struct {
	name       string
	layer      string
	covers     string
	needs      []string
	waitsOn    []string
	driver     func() shadow.Driver
	replayedBy string
}

var layers = []string{"http", "hook", "screen", "background", "share", "apibot"}

const cliLoginGap = "rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號"

const hookFixture = "../internal/lifecycle/hookproc/testdata/shadow/hooks"

const hookReplay = "internal/lifecycle/hookproc TestShadowReplayOfRecordedHooks"

var turnWiring = []string{"W0 #2517", "W1A #2518", "W1B #2519", "W1C #2520", "W7 #2527", "W8 #2526"}

func withWiring(extra ...string) []string {
	return append(slices.Clone(turnWiring), extra...)
}

func screenWait() []string {
	return withWiring(cliLoginGap)
}

var shadowScenarios = []shadowScenario{
	{
		name:   "p2-http",
		layer:  "http",
		covers: "P2 已接手路由的使用者操作（草稿、已讀、偏好、lineage、ledger、outbox、model-mode）：HTTP 回應、DB 終態、WS 事件",
		needs:  []string{"http", "ws_out"},
		driver: func() shadow.Driver { return shadow.NewP2HTTPDriver(shadow.P2HTTPDriverOptions{}) },
	},
	{
		name:       "claude-hooks",
		layer:      "hook",
		covers:     "claude hook 序列：SessionStart→UserPromptSubmit→PostToolUse→Stop（含重複 Stop、stop_hook_active）、Notification、PreCompact／PostCompact／SessionStart(compact)、SubagentStop、Interrupt、StopFailure(rate_limit)",
		needs:      []string{"http", "ws_out"},
		replayedBy: hookReplay,
	},
	{
		name:       "codex-hooks",
		layer:      "hook",
		covers:     "codex hook 序列：UserPromptSubmit→Stop、stop_hook_active 的 Stop、legacy agent-turn-complete notify",
		needs:      []string{"http", "ws_out"},
		replayedBy: hookReplay,
	},
	{
		name:       "agy-hooks",
		layer:      "hook",
		covers:     "agy hook 序列：SessionStart、PreInvocation→PostInvocation 回合",
		needs:      []string{"http", "ws_out"},
		replayedBy: hookReplay,
	},
	{
		name:       "grok-hooks",
		layer:      "hook",
		covers:     "grok hook 序列：回合開始與結束",
		needs:      []string{"http", "ws_out"},
		replayedBy: hookReplay,
	},
	{
		name:    "claude-turn",
		layer:   "screen",
		covers:  "claude 畫面層完整回合：POST prompt→送字進 pane→hook→transcript 匯入→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: screenWait(),
	},
	{
		name:    "codex-turn",
		layer:   "screen",
		covers:  "codex 畫面層完整回合：送字→codex hook→rollout 掃描取回覆→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: screenWait(),
	},
	{
		name:    "agy-turn",
		layer:   "screen",
		covers:  "agy 畫面層完整回合：插入確認→送出→session tail 匯入→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: screenWait(),
	},
	{
		name:    "grok-turn",
		layer:   "screen",
		covers:  "grok 畫面層完整回合：送字→grok history 匯入→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: screenWait(),
	},
	{
		name:    "hookless-fallback",
		layer:   "screen",
		covers:  "hook 未到時 poller 以畫面與 transcript 補捉回合完成（late proof、observed status）；沒有 hook 可注入，只能錄畫面層",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "herdr_event", "transcript_snap", "ws_out"},
		waitsOn: screenWait(),
	},
	{
		name:    "interrupt",
		layer:   "screen",
		covers:  "畫面層中斷：送 Esc→interrupt grace→回合結算為 interrupted（Interrupt hook 本身在 claude-hooks）",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "ws_out"},
		waitsOn: screenWait(),
	},
	{
		name:    "compact",
		layer:   "screen",
		covers:  "畫面層 /compact：slash 送出→compacting 狀態→完成後 compacted_since 更新（Pre/PostCompact hook 在 claude-hooks）",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: screenWait(),
	},
	{
		name:    "keep-warm",
		layer:   "background",
		covers:  "primary keep-warm：58 分視窗到期送保溫回合、收據 claim、回音不計入",
		needs:   []string{"herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: withWiring("W2 #2521", cliLoginGap),
	},
	{
		name:    "supervisor-tick",
		layer:   "background",
		covers:  "supervisor controller tick：派工到沒在跑的 bot→queued／busy_rounds、assignment_stalled 與 assignment_undelivered incident、inbox",
		needs:   []string{"http", "herdr_read", "ws_out"},
		waitsOn: withWiring("W2 #2521", "W3 #2522"),
	},
	{
		name:    "apibot-sse-tool-turn",
		layer:   "apibot",
		covers:  "api_bot 回合：上游 SSE 串流含 tool_use→工具執行→第二輪回覆→帳本與 timeline",
		needs:   []string{"http", "ws_out"},
		waitsOn: []string{"W0 #2517", "W4 #2523", "W7 #2527", "W8 #2526", "rec-gap: golden_record 沒有錄上游 LLM 的請求與 SSE 回應，需新增 trace kind 才能餵 ReplayLLM／APIHTTP"},
	},
	{
		name:    "share-sse",
		layer:   "share",
		covers:  "分享入口：訪客送訊息、可見性過濾、GET /s/{token}/api/events 的 message／status 幀",
		needs:   []string{"http", "ws_out", "sse_out"},
		waitsOn: []string{"W0 #2517", "W5 #2524", "W8 #2526", "rec-gap: Rust 錄製端 chore/2528-recorder-sse（分享入口掛 golden middleware、SSE 逐塊記成 sse_out）尚未合併"},
	},
	{
		name:    "queued-send-now",
		layer:   "screen",
		covers:  "回合進行中再送訊息→queued；send-now 插隊（claude steer／codex steer）→補充記為 supplement、佇列送達與 owed_delivery 收尾",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "herdr_event", "ws_out"},
		waitsOn: withWiring("P3-4n #2502", cliLoginGap),
	},
	{
		name:    "child-agent-done",
		layer:   "screen",
		covers:  "parent 經 herdr 開子 agent→子回合完成→child_done 通知 parent、parent_lock、子 pane 收掉後 runs 終態",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "herdr_event", "ws_out"},
		waitsOn: withWiring("W1E #2530", "rec-gap: Go 未移植 expect_result 建單、child_done::parent_lock（#2544 表列，負責單 #2542）", cliLoginGap),
	},
	{
		name:    "expect-result-request",
		layer:   "http",
		covers:  "bot 以 --expect-result 向同專案 bot 發請求→bot_requests 建單→對方回合結束回填結果→請求結果通知送回發起方",
		needs:   []string{"http", "herdr_write_intent", "ws_out"},
		waitsOn: withWiring("rec-gap: Go 未移植 expect_result 建單、child_done::parent_lock（#2544 表列，負責單 #2542）"),
	},
	{
		name:    "limit-hit-fallback",
		layer:   "screen",
		covers:  "回合撞 5h／7d 額度（StopFailure 或畫面 banner）→quota_cache.limit_hit、bot 標 limit_hit、try_fallback 換帳號重送、成功回合清掉早於它的撞限",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "herdr_event", "ws_out"},
		waitsOn: withWiring("rec-gap: Go 未移植 try_fallback 與 quota 撞限清除（#2544 表列，負責單 #2539、#2540）", cliLoginGap),
	},
	{
		name:    "login-needed",
		layer:   "screen",
		covers:  "CLI 跳登入提示→login_prompt 偵測、bot 標 login_needed 與通知；登入後清除並恢復送出",
		needs:   []string{"herdr_read", "herdr_event", "ws_out"},
		waitsOn: withWiring("W1E #2530", cliLoginGap),
	},
	{
		name:    "bot-restart-recover",
		layer:   "background",
		covers:  "daemon 重啟時進行中回合的復原：herdr 重連、pane 仍在則接回 run、消失則回合結算，bot_status 投影重送",
		needs:   []string{"http", "herdr_read", "herdr_event", "ws_out"},
		waitsOn: withWiring("rec-gap: Go 未移植 bot_status 投影與 herdr 重連復原（#2544 表列，負責單 #2537）", cliLoginGap),
	},
	{
		name:    "rewind",
		layer:   "screen",
		covers:  "使用者 rewind 到某則訊息→CLI 回捲、之後的訊息與回合標 rewound、transcript baseline 重設",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: withWiring("rec-gap: Go 未移植 Views／Relocator（#2544 表列，負責單 #2541）", cliLoginGap),
	},
	{
		name:    "schedule-trigger",
		layer:   "background",
		covers:  "排程到期觸發：poller 物化→送出回合→歷史列",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "ws_out"},
		waitsOn: withWiring("P3-5f #2459"),
	},
}

func TestP3HookLayerScenariosMatchTheRecordedFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(hookFixture, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var e struct {
			Kind string `json:"kind"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if p, ok := strings.CutPrefix(e.Path, "/hook/"); ok && e.Kind == "http" {
			providers[p]++
		}
	}
	for _, s := range shadowScenarios {
		if s.layer != "hook" {
			continue
		}
		provider := strings.TrimSuffix(s.name, "-hooks")
		if providers[provider] == 0 {
			t.Errorf("%s is marked replayed by %s but the fixture has no POST /hook/%s", s.name, s.replayedBy, provider)
		}
		delete(providers, provider)
	}
	for p := range providers {
		t.Errorf("the fixture records POST /hook/%s but no hook-layer scenario lists it", p)
	}
}

func TestP3ShadowScenarioTableIsComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range shadowScenarios {
		if seen[s.name] {
			t.Errorf("scenario %s is listed twice", s.name)
		}
		seen[s.name] = true
		if strings.TrimSpace(s.covers) == "" || len(s.needs) == 0 {
			t.Errorf("%s: say what it covers and which trace kinds the recording must carry", s.name)
		}
		for _, k := range s.needs {
			if !slices.Contains(traceKinds, k) {
				t.Errorf("%s needs unknown trace kind %q (golden_record writes %v)", s.name, k, traceKinds)
			}
		}
		for _, w := range s.waitsOn {
			if !waitShape.MatchString(w) {
				t.Errorf("%s waits on %q; use \"W1A #2518\", \"P3-xx #n\" or \"rec-gap: <what is not recorded>\"", s.name, w)
			}
		}
		if !slices.Contains(layers, s.layer) {
			t.Errorf("%s: layer %q is not one of %v", s.name, s.layer, layers)
		}
		runnable := s.driver != nil || s.replayedBy != ""
		if s.driver != nil && s.replayedBy != "" {
			t.Errorf("%s: replayed here or elsewhere, not both", s.name)
		}
		if (len(s.waitsOn) == 0) != runnable {
			t.Errorf("%s: a runnable scenario needs a driver (or replayedBy) and a pending one must not have one (waits on %v)", s.name, s.waitsOn)
		}
		if s.layer == "screen" && !slices.Contains(s.waitsOn, cliLoginGap) && !runnable {
			t.Errorf("%s: a screen-layer scenario waits on %q until a real CLI can be recorded", s.name, cliLoginGap)
		}
		if s.layer == "hook" && s.driver == nil && s.replayedBy != hookReplay {
			t.Errorf("%s: hook-layer scenarios are replayed by %s until its driver moves into internal/shadow", s.name, hookReplay)
		}
	}
}

type scenarioResult struct {
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	WaitsOn    []string       `json:"waits_on,omitempty"`
	ReplayedBy string         `json:"replayed_by,omitempty"`
	Missing    []string       `json:"missing_trace_kinds,omitempty"`
	Kinds      map[string]int `json:"trace_kinds,omitempty"`
	Report     *shadow.Report `json:"report,omitempty"`
	ErrorText  string         `json:"error,omitempty"`
}

func bundleKinds(b *shadow.Bundle) map[string]int {
	out := map[string]int{}
	for _, e := range b.Trace {
		out[e.Kind]++
	}
	return out
}

func replayScenario(ctx context.Context, root string, s shadowScenario) scenarioResult {
	res := scenarioResult{Name: s.name, WaitsOn: s.waitsOn}
	if s.replayedBy != "" {
		res.Status, res.ReplayedBy = "replayed_elsewhere", s.replayedBy
		return res
	}
	dir := filepath.Join(root, s.name)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		res.Status = "no_bundle"
		return res
	}
	b, err := shadow.LoadBundle(dir)
	if err != nil {
		res.Status, res.ErrorText = "bad_bundle", err.Error()
		return res
	}
	res.Kinds = bundleKinds(b)
	for _, k := range s.needs {
		if res.Kinds[k] == 0 {
			res.Missing = append(res.Missing, k)
		}
	}
	if len(res.Missing) > 0 {
		res.Status = "incomplete_bundle"
		return res
	}
	if len(s.waitsOn) > 0 {
		res.Status = "pending"
		return res
	}
	rep, err := shadow.Run(ctx, shadow.RunOptions{BundleDir: dir, Driver: s.driver(), RedactContent: true, RemapULIDRefs: true})
	if err != nil {
		res.Status, res.ErrorText = "replay_error", err.Error()
		return res
	}
	res.Report = &rep
	res.Status = "zero_diff"
	if !rep.ZeroDiff {
		res.Status = "diff"
	}
	return res
}

type shadowSummary struct {
	Scenarios []scenarioResult `json:"scenarios"`
	Replayed  int              `json:"replayed"`
	Units     int              `json:"total_units"`
	DiffUnits int              `json:"diff_units"`
	DiffRate  float64          `json:"diff_rate"`
}

func summarize(results []scenarioResult) shadowSummary {
	sum := shadowSummary{Scenarios: results}
	for _, r := range results {
		if r.Report == nil {
			continue
		}
		sum.Replayed++
		sum.Units += r.Report.TotalUnits
		sum.DiffUnits += r.Report.DiffUnits
	}
	if sum.Units > 0 {
		sum.DiffRate = float64(sum.DiffUnits) / float64(sum.Units)
	}
	return sum
}

func guardBundleRoot(root string) error {
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		return err
	}
	for _, forbidden := range []string{repo, os.Getenv("AM_OUTBOX")} {
		if forbidden == "" {
			continue
		}
		if rel, err := filepath.Rel(forbidden, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("%s=%s is inside %s; bundles carry DB snapshots and must live outside the repo and the outbox", shadowBundlesEnv, abs, forbidden)
		}
	}
	return nil
}

func TestP3ShadowScenarios(t *testing.T) {
	root := os.Getenv(shadowBundlesEnv)
	if root == "" {
		t.Skipf("%s unset; record bundles as described in docs/GO-DAEMON.md (P3 影子回放套件)", shadowBundlesEnv)
	}
	if err := guardBundleRoot(root); err != nil {
		t.Fatal(err)
	}
	require := os.Getenv(shadowRequireEnv) == "1"
	var results []scenarioResult
	for _, s := range shadowScenarios {
		res := replayScenario(context.Background(), root, s)
		results = append(results, res)
		t.Run(s.name, func(t *testing.T) {
			switch res.Status {
			case "zero_diff":
				t.Log(shadow.FormatSummary(*res.Report))
			case "diff":
				t.Errorf("Go differs from the Rust recording:\n%s", shadow.FormatSummary(*res.Report))
			case "pending":
				t.Skipf("bundle is complete; replay waits on %s", strings.Join(res.WaitsOn, ", "))
			case "replayed_elsewhere":
				t.Skipf("the recording is a repo fixture (%s) replayed by %s", hookFixture, res.ReplayedBy)
			case "no_bundle":
				if require && len(s.waitsOn) == 0 {
					t.Fatalf("no bundle under %s", filepath.Join(root, s.name))
				}
				t.Skipf("no bundle recorded yet (needs %s)", strings.Join(s.needs, ", "))
			case "incomplete_bundle":
				t.Errorf("bundle lacks trace kinds %v (has %v); re-record with AM_GOLDEN_TRACE=1", res.Missing, res.Kinds)
			default:
				t.Errorf("%s: %s", res.Status, res.ErrorText)
			}
		})
	}
	sum := summarize(results)
	counts := map[string]int{}
	for _, r := range results {
		counts[r.Status]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	t.Logf("scenarios %d (%s); replayed %d; diff_rate %.4f%% (%d/%d)", len(results), strings.Join(parts, ", "), sum.Replayed, sum.DiffRate*100, sum.DiffUnits, sum.Units)
	if out := os.Getenv(shadowReportEnv); out != "" {
		if err := guardBundleRoot(out); err != nil {
			t.Fatal(err)
		}
		raw, err := json.MarshalIndent(sum, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
