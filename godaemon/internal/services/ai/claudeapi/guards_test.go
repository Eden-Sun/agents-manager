package claudeapi

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func TestNegativeTokenCountsAreBookedAsZero(t *testing.T) {
	row := newRow("u", "claude-haiku-5-5", 1, "", usage(-5, 3), "end_turn")
	if row.InputTokens != 0 || row.OutputTokens != 3 {
		t.Fatal(row)
	}
}

func TestSnapshotForFiltersUsesByProviderAndHonoursTheLimit(t *testing.T) {
	l := &Ledger{}
	l.Record(newRow("translate", "gpt-6-luna", 1, "", usage(1, 1), ""))
	l.Record(newRow("review", "claude-opus-5-5", 1, "", usage(1, 1), ""))
	l.Record(newRow("review", "claude-opus-5-5", 1, "", usage(1, 1), ""))
	openai := l.SnapshotFor(10, ProviderOpenAI)
	if uses := openai["by_use"].(map[string]any); len(uses) != 1 || uses["translate"] == nil {
		t.Fatal(uses)
	}
	if uses := l.SnapshotFor(10, ProviderAnthropic)["by_use"].(map[string]any); len(uses) != 1 || uses["review"] == nil {
		t.Fatal(uses)
	}
	if rows := l.Snapshot(2)["rows"].([]any); len(rows) != 2 {
		t.Fatal(len(rows))
	}
	if rows := l.SnapshotFor(1, ProviderAnthropic)["rows"].([]any); len(rows) != 1 {
		t.Fatal(len(rows))
	}
}

func TestAPIBotOnlyOpenAIModelsAreStillOpenAI(t *testing.T) {
	if ProviderOfModel(" gpt-6.2-sol ") != ProviderOpenAI || ProviderOfModel("gpt-6-luna") != ProviderOpenAI || ProviderOfModel("claude-opus-5-5") != ProviderAnthropic {
		t.Fatal("provider")
	}
}

func TestOpenAIRoutingNeedsTheUseTheGroupTheSwitchTheKeyAndAClient(t *testing.T) {
	bg := context.Background()
	base := Plan{Enabled: true, MasterEnabled: true, Group: "translate", Model: "gpt-6-luna", Effort: "low", KeyFile: "key", TimeoutMS: 1000, OpenAIEnabled: true, OpenAIKeyFile: "okey"}
	cases := map[string]struct {
		use   string
		edit  func(*Plan, *API)
		want  Kind
		calls int
	}{
		"群組不允許":     {"message_translate", func(p *Plan, _ *API) { p.Group = "changelog_analysis" }, KindBadConfig, 0},
		"用途不允許":     {"changelog_review", func(*Plan, *API) {}, KindBadConfig, 0},
		"OpenAI 沒開": {"message_translate", func(p *Plan, _ *API) { p.OpenAIEnabled = false }, KindOpenAINotConfigured, 0},
		"沒有 key":    {"message_translate", func(p *Plan, _ *API) { p.OpenAIKeyFile = "absent" }, KindOpenAINotConfigured, 0},
		"沒接 client": {"message_translate", func(_ *Plan, a *API) { a.OpenAI = nil }, KindOpenAINotConfigured, 0},
		"都齊了":       {"message_translate", func(*Plan, *API) {}, "", 1},
	}
	for name, c := range cases {
		plan := base
		api, claude := newAPI(t, fakeSettings{})
		openai := &fakeMessages{t: t, steps: []step{{out: Outcome{Text: "譯", Model: "gpt-6-luna", Usage: usage(1, 1)}}}}
		api.OpenAI = openai
		c.edit(&plan, api)
		api.Settings = fakeSettings{c.use: plan}
		if _, err := api.Complete(bg, useReq(c.use), Options{}); kindOf(err) != c.want || len(openai.seen) != c.calls || len(claude.seen) != 0 {
			t.Fatal(name, err, len(openai.seen))
		}
	}
}

func TestCompleteSpendsOnlyOnSuccess(t *testing.T) {
	dir := t.TempDir()
	api, _ := newAPI(t, fakeSettings{"changelog_review": reviewPlan()}, okStep("hi", 1_000_000, 0), step{out: Outcome{StopReason: "end_turn", Usage: usage(2_000_000, 0)}})
	api.Spend = &SpendLog{Files: localfs.New(), Clock: api.Clock, Path: SpendPath(dir)}
	bg := context.Background()
	if _, err := api.Complete(bg, useReq("changelog_review"), Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Complete(bg, useReq("changelog_review"), Options{}); kindOf(err) != KindBadResponse {
		t.Fatal(err)
	}
	since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
	want, _ := CostMicroUSD("claude-sonnet-5-5", *usage(1_000_000, 0))
	if got := ReadSpendSince(bg, localfs.New(), dir, since); len(got) != 1 || got[0].MicroUSD != want {
		t.Fatal(got)
	}
}

func TestUnusableRepliesNameTheStopReason(t *testing.T) {
	if _, err := usable(Outcome{}, "m"); err == nil || !strings.HasSuffix(err.Detail, "(stop_reason none)") {
		t.Fatal(err)
	}
	if _, err := usable(Outcome{StopReason: "max_tokens"}, "m"); err == nil || !strings.HasSuffix(err.Detail, "(stop_reason max_tokens)") {
		t.Fatal(err)
	}
}

func TestSendRejectsARequestThatCannotBeEncoded(t *testing.T) {
	_, _, err := Client{}.Send(context.Background(), Request{Model: "m", Format: make(chan int)})
	if kindOf(err) != KindBadConfig {
		t.Fatal(err)
	}
}

func TestSpendAppendReportsEveryFailure(t *testing.T) {
	bg := context.Background()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	clock := newAPIClock()
	if err := (&SpendLog{Files: localfs.New(), Clock: clock, Path: filepath.Join(dir, "x.jsonl")}).Append(bg, map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("編不出 JSON")
	}
	if err := (&SpendLog{Files: localfs.New(), Clock: clock, Path: filepath.Join(file, "x.jsonl")}).Append(bg, map[string]any{"at": "x"}); err == nil {
		t.Fatal("目錄建不起來")
	}
	if err := (&SpendLog{Files: localfs.New(), Clock: clock, Path: dir}).Append(bg, map[string]any{"at": "x"}); err == nil {
		t.Fatal("路徑是目錄")
	}
}

func TestSpendLinesAndTheSinceBoundary(t *testing.T) {
	for in, want := range map[string][]string{"a\nb": {"a", "b"}, "a\n": {"a"}, "a\r\nb\r\n": {"a", "b"}, "": nil, "\n": {""}} {
		if got := lines(in); !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Fatalf("%q → %q", in, got)
		}
	}
	for _, bad := range []string{`{"at":"bad","microusd":1}`, `{"at":3,"microusd":1}`, `{"at":"2026-11-03T00:00:00Z"}`, `{"at":"2026-11-03T00:00:00Z","microusd":1.5}`, `[1]`} {
		if _, _, _, ok := spendLine(bad); ok {
			t.Fatal(bad)
		}
	}
	dir := t.TempDir()
	bg := context.Background()
	log := &SpendLog{Files: localfs.New(), Clock: newAPIClock(), Path: SpendPath(dir)}
	if err := log.Append(bg, map[string]any{"at": "2026-11-03T00:00:00.000Z", "microusd": 4}); err != nil {
		t.Fatal(err)
	}
	since, _ := rstime.ParseRFC3339("2026-11-03T00:00:00Z")
	if got := ReadSpendSince(bg, localfs.New(), dir, since); len(got) != 1 {
		t.Fatal("剛好等於起點的算進去", got)
	}
}

func newAPIClock() *portstest.FakeClock { return portstest.NewFakeClock(1_700_000_000_000) }
