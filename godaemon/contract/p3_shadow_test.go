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
	name    string
	covers  string
	needs   []string
	waitsOn []string
	driver  func() shadow.Driver
}

var turnWiring = []string{"W0 #2517", "W1A #2518", "W1B #2519", "W1C #2520", "W7 #2527", "W8 #2526"}

func withWiring(extra ...string) []string {
	return append(slices.Clone(turnWiring), extra...)
}

var shadowScenarios = []shadowScenario{
	{
		name:   "p2-http",
		covers: "P2 已接手路由的使用者操作（草稿、已讀、偏好、lineage、ledger、outbox、model-mode）：HTTP 回應、DB 終態、WS 事件",
		needs:  []string{"http", "ws_out"},
		driver: func() shadow.Driver { return shadow.NewP2HTTPDriver(shadow.P2HTTPDriverOptions{}) },
	},
	{
		name:    "claude-turn",
		covers:  "claude 完整回合：POST prompt→送字→UserPromptSubmit／Stop hook→transcript 匯入→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: turnWiring,
	},
	{
		name:    "codex-turn",
		covers:  "codex 完整回合：送字→codex hook→rollout 掃描取回覆→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: turnWiring,
	},
	{
		name:    "agy-turn",
		covers:  "agy 完整回合：插入確認→送出→session tail 匯入→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: turnWiring,
	},
	{
		name:    "grok-turn",
		covers:  "grok 完整回合：送字→grok history 匯入→回 idle",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: turnWiring,
	},
	{
		name:    "hookless-fallback",
		covers:  "hook 未到時 poller 以畫面與 transcript 補捉回合完成（late proof、observed status）",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "herdr_event", "transcript_snap", "ws_out"},
		waitsOn: turnWiring,
	},
	{
		name:    "interrupt",
		covers:  "使用者中斷進行中回合：送 Esc→interrupt grace→回合結算為 interrupted",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "ws_out"},
		waitsOn: turnWiring,
	},
	{
		name:    "compact",
		covers:  "/compact：slash 送出→compacting 狀態→完成後 compacted_since 更新",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: turnWiring,
	},
	{
		name:    "keep-warm",
		covers:  "primary keep-warm：58 分視窗到期送保溫回合、收據 claim、回音不計入",
		needs:   []string{"herdr_read", "herdr_write_intent", "transcript_snap", "ws_out"},
		waitsOn: withWiring("W2 #2521"),
	},
	{
		name:    "supervisor-tick",
		covers:  "supervisor controller tick：健康探針、idle sleep 判定、inbox 派送",
		needs:   []string{"http", "herdr_read", "ws_out"},
		waitsOn: withWiring("W2 #2521", "W3 #2522"),
	},
	{
		name:    "apibot-sse-tool-turn",
		covers:  "api_bot 回合：上游 SSE 串流含 tool_use→工具執行→第二輪回覆→帳本與 timeline",
		needs:   []string{"http", "ws_out"},
		waitsOn: []string{"W0 #2517", "W4 #2523", "W7 #2527", "W8 #2526", "rec-gap: golden_record 沒有錄上游 LLM 的請求與 SSE 回應，需新增 trace kind 才能餵 ReplayLLM／APIHTTP"},
	},
	{
		name:    "share-sse",
		covers:  "分享入口：訪客送訊息、可見性過濾、GET /s/{token}/api/events 的 message／status 幀",
		needs:   []string{"http", "ws_out", "sse_out"},
		waitsOn: []string{"W0 #2517", "W5 #2524", "W8 #2526", "rec-gap: Rust 錄製端 chore/2528-recorder-sse（分享入口掛 golden middleware、SSE 逐塊記成 sse_out）尚未合併"},
	},
	{
		name:    "schedule-trigger",
		covers:  "排程到期觸發：poller 物化→送出回合→歷史列",
		needs:   []string{"http", "herdr_read", "herdr_write_intent", "ws_out"},
		waitsOn: withWiring("P3-5f #2459"),
	},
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
		if (len(s.waitsOn) == 0) != (s.driver != nil) {
			t.Errorf("%s: a runnable scenario needs a driver and a pending one must not have one (waits on %v)", s.name, s.waitsOn)
		}
	}
}

type scenarioResult struct {
	Name      string         `json:"name"`
	Status    string         `json:"status"`
	WaitsOn   []string       `json:"waits_on,omitempty"`
	Missing   []string       `json:"missing_trace_kinds,omitempty"`
	Kinds     map[string]int `json:"trace_kinds,omitempty"`
	Report    *shadow.Report `json:"report,omitempty"`
	ErrorText string         `json:"error,omitempty"`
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
	rep, err := shadow.Run(ctx, shadow.RunOptions{BundleDir: dir, Driver: s.driver(), RedactContent: true})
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
