package claudeapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type step struct {
	out    Outcome
	failed *Usage
	err    *Error
}

type fakeMessages struct {
	t     *testing.T
	seen  []Request
	steps []step
}

func (f *fakeMessages) Send(_ context.Context, r Request) (Outcome, *Usage, *Error) {
	f.seen = append(f.seen, r)
	if len(f.steps) == 0 {
		f.t.Fatal("unexpected extra call")
	}
	s := f.steps[0]
	f.steps = f.steps[1:]
	return s.out, s.failed, s.err
}

func usage(in, out int64) *Usage { return &Usage{InputTokens: &in, OutputTokens: &out} }

func okStep(text string, in, out int64) step {
	return step{out: Outcome{Text: text, Model: "claude-sonnet-5-5", StopReason: "end_turn", Usage: usage(in, out)}}
}

type fakeSettings map[string]Plan

func (s fakeSettings) Use(_ context.Context, use string) (Plan, bool) {
	p, ok := s[use]
	return p, ok
}

type fakeKeys map[string]string

func (k fakeKeys) ReadKey(_ context.Context, path string) (string, error) {
	if v, ok := k[path]; ok {
		return v, nil
	}
	return "", errors.New("key file unreadable: missing")
}

func reviewPlan() Plan {
	return Plan{Enabled: true, MasterEnabled: true, Group: "changelog_analysis", Model: "claude-opus-5-5", Effort: "low", MaxPerHour: 30, KeyFile: "key", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 60000}
}

func newAPI(t *testing.T, settings fakeSettings, steps ...step) (*API, *fakeMessages) {
	fake := &fakeMessages{t: t, steps: steps}
	return &API{Settings: settings, Keys: fakeKeys{"key": "sk-ant-test-0001", "okey": "sk-openai-test"}, Claude: fake, Clock: portstest.NewFakeClock(1_700_000_000_000), Ledger: &Ledger{}}, fake
}

func useReq(use string) UseRequest {
	sys := "sys"
	return UseRequest{UseCase: use, System: &sys, Prompt: "hello", MaxTokens: 300}
}

func kindOf(e *Error) Kind {
	if e == nil {
		return ""
	}
	return e.Kind
}

func TestACallNeedsBothSwitchesAndAKeyAndIsRecorded(t *testing.T) {
	settings := fakeSettings{"changelog_review": Plan{}}
	api, fake := newAPI(t, settings, okStep("hi", 100, 20))
	bg := context.Background()
	if _, err := api.Complete(bg, useReq("changelog_review"), Options{}); kindOf(err) != KindDisabled {
		t.Fatal("預設全關", err)
	}
	if _, err := api.Complete(bg, useReq("nope"), Options{}); kindOf(err) != KindDisabled {
		t.Fatal(err)
	}
	p := reviewPlan()
	p.Enabled = false
	settings["changelog_review"] = p
	if _, err := api.Complete(bg, useReq("changelog_review"), Options{}); kindOf(err) != KindDisabled {
		t.Fatal("用途沒開", err)
	}
	p = reviewPlan()
	p.MasterEnabled = false
	settings["changelog_review"] = p
	if _, err := api.Complete(bg, useReq("changelog_review"), Options{}); kindOf(err) != KindDisabled {
		t.Fatal("總開關沒開", err)
	}
	p = reviewPlan()
	p.KeyFile = "absent"
	settings["changelog_review"] = p
	if _, err := api.Complete(bg, useReq("changelog_review"), Options{}); kindOf(err) != KindNoKey || len(fake.seen) != 0 {
		t.Fatal("沒 key 不送", err)
	}
	if snap := api.Ledger.Snapshot(10); snap["totals"].(map[string]any)["calls"] != uint64(0) {
		t.Fatal("沒送出的不記帳本", snap)
	}
	settings["changelog_review"] = reviewPlan()
	reply, err := api.Complete(bg, useReq("changelog_review"), Options{})
	if err != nil || reply.Text != "hi" || reply.Model != "claude-sonnet-5-5" {
		t.Fatal(reply, err)
	}
	seen := fake.seen[0]
	if seen.Model != "claude-opus-5-5" || seen.Effort != "low" || *seen.System != "sys" || seen.Key != "sk-ant-test-0001" {
		t.Fatal(seen)
	}
	body, _ := seen.Body()
	if strings.Contains(string(body), "temperature") || strings.Contains(string(body), "tools") {
		t.Fatal(string(body))
	}
	snap := api.Ledger.Snapshot(10)
	raw, _ := serdejson.MarshalSortedString(snap)
	row := snap["rows"].([]any)[0].(map[string]any)
	totals := snap["totals"].(map[string]any)
	if totals["calls"] != uint64(1) || totals["input_tokens"] != uint64(100) || row["use"] != "changelog_review" || row["ok"] != true || strings.Contains(raw, "sk-ant") {
		t.Fatal(raw)
	}
}

func TestFailuresAreClassifiedRecordedAndNeverRetried(t *testing.T) {
	p := reviewPlan()
	p.Model, p.MaxPerHour = "claude-haiku-5-5", 4
	seven := uint64(7)
	api, fake := newAPI(t, fakeSettings{"changelog_review": p},
		step{err: &Error{Kind: KindAuth, Status: 401}},
		step{err: &Error{Kind: KindRateLimited, RetryAfterSecs: &seven}},
		step{err: &Error{Kind: KindServer, Status: 529}},
		step{err: &Error{Kind: KindTimeout}})
	var kinds []Kind
	var errs []*Error
	for i := 0; i < 4; i++ {
		_, err := api.Complete(context.Background(), useReq("changelog_review"), Options{})
		kinds, errs = append(kinds, kindOf(err)), append(errs, err)
	}
	if !reflect.DeepEqual(kinds, []Kind{KindAuth, KindRateLimited, KindServer, KindTimeout}) || *errs[1].RetryAfterSecs != 7 {
		t.Fatal(kinds)
	}
	if len(fake.seen) != 4 || fake.seen[0].Model != "claude-haiku-5-5" {
		t.Fatal("一個失敗只送一次", len(fake.seen))
	}
	if _, err := api.Complete(context.Background(), useReq("changelog_review"), Options{}); kindOf(err) != KindBudget || len(fake.seen) != 4 {
		t.Fatal(err)
	}
	snap := api.Ledger.Snapshot(10)
	totals := snap["totals"].(map[string]any)
	if totals["calls"] != uint64(4) || totals["errors"] != uint64(4) || snap["rows"].([]any)[0].(map[string]any)["error_kind"] != "timeout" {
		t.Fatal(snap)
	}
}

func TestAFailedCallBooksTheUsageTheErrorBodyCarried(t *testing.T) {
	api, _ := newAPI(t, fakeSettings{"changelog_review": reviewPlan()},
		step{err: &Error{Kind: KindServer, Status: 529}, failed: usage(900, 3)},
		step{out: Outcome{Text: "  ", Model: "claude-opus-5-5", StopReason: "max_tokens", Usage: usage(50, 7)}})
	for i := 0; i < 2; i++ {
		if _, err := api.Complete(context.Background(), useReq("changelog_review"), Options{}); err == nil {
			t.Fatal("want an error")
		}
	}
	snap := api.Ledger.Snapshot(10)
	totals := snap["totals"].(map[string]any)
	if totals["input_tokens"] != uint64(950) || totals["output_tokens"] != uint64(10) || totals["errors"] != uint64(2) {
		t.Fatal("失敗也照 body 的 usage 記帳", snap)
	}
}

func TestTheHTTPClientReadsUsageFromAFailedBody(t *testing.T) {
	cases := []struct {
		status int
		header http.Header
		kind   Kind
	}{{529, nil, KindServer}, {429, http.Header{"Retry-After": {"7"}}, KindRateLimited}, {400, nil, KindRejected}}
	for _, c := range cases {
		fake := fakeReply(c.status, c.header, `{"type":"error","error":{"type":"overloaded_error","message":"busy"},"usage":{"input_tokens":41,"output_tokens":2}}`)
		_, failed, err := clientWith(fake).Send(context.Background(), request())
		if kindOf(err) != c.kind || failed == nil || *failed.InputTokens != 41 || *failed.OutputTokens != 2 {
			t.Fatal(c.status, err, failed)
		}
	}
	_, failed, err := clientWith(fakeReply(500, nil, `<html>`)).Send(context.Background(), request())
	if kindOf(err) != KindServer || failed != nil {
		t.Fatal(err, failed)
	}
	out, failed, err := clientWith(fakeReply(200, nil, okBody)).Send(context.Background(), request())
	if err != nil || failed != nil || out.Text != "hi" {
		t.Fatal(out, failed, err)
	}
}

func TestCompleteAtLeastAppliesTheLargerTimeoutButNeverShrinksTheConfiguredOne(t *testing.T) {
	api, fake := newAPI(t, fakeSettings{"changelog_review": reviewPlan()}, okStep("a", 1, 1), okStep("b", 1, 1), okStep("c", 1, 1))
	for _, min := range []uint64{0, 560000, 1} {
		if _, err := api.Complete(context.Background(), useReq("changelog_review"), Options{MinTimeoutMS: min}); err != nil {
			t.Fatal(err)
		}
	}
	got := []time.Duration{fake.seen[0].Timeout, fake.seen[1].Timeout, fake.seen[2].Timeout}
	if !reflect.DeepEqual(got, []time.Duration{time.Minute, 560 * time.Second, time.Minute}) {
		t.Fatal(got)
	}
}

func TestEmptyOrRefusedRepliesAreErrorsNotSuccesses(t *testing.T) {
	api, _ := newAPI(t, fakeSettings{"changelog_review": reviewPlan()}, okStep("   ", 5, 1), step{out: Outcome{StopReason: "refusal"}})
	for i := 0; i < 2; i++ {
		if _, err := api.Complete(context.Background(), useReq("changelog_review"), Options{}); kindOf(err) != KindBadResponse {
			t.Fatal(err)
		}
	}
}

func TestTheLegacyTranslateUseIgnoresTheMasterSwitch(t *testing.T) {
	p := Plan{Enabled: true, Legacy: true, Group: "translate", Model: "claude-sonnet-5-5", Effort: "low", KeyFile: "key", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 60000}
	api, _ := newAPI(t, fakeSettings{"changelog_translate": p}, okStep("{}", 1, 1))
	if _, err := api.Complete(context.Background(), useReq("changelog_translate"), Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestAZeroHourlyLimitIsUnlimitedAndTheHourWindowSlides(t *testing.T) {
	api, _ := newAPI(t, fakeSettings{})
	for i := 0; i < 300; i++ {
		if !api.reserve("message_translate", 0) {
			t.Fatal(i)
		}
	}
	first, second, third := api.reserve("schedule_outcome", 2), api.reserve("schedule_outcome", 2), api.reserve("schedule_outcome", 2)
	if !first || !second || third {
		t.Fatal("第三次被擋")
	}
	api.Clock.(*portstest.FakeClock).Advance(time.Hour)
	if !api.reserve("schedule_outcome", 2) {
		t.Fatal("滿一小時名額回來")
	}
}

func TestOverridesBadEffortsAndOpenAIRouting(t *testing.T) {
	translate := Plan{Enabled: true, MasterEnabled: true, Group: "translate", Model: "claude-haiku-5-5", Effort: "bogus", KeyFile: "key", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 1000, OpenAIKeyFile: "okey"}
	settings := fakeSettings{"message_translate": translate, "changelog_review": reviewPlan()}
	api, fake := newAPI(t, settings, okStep("a", 1, 1), okStep("b", 1, 1))
	bg := context.Background()
	if _, err := api.Complete(bg, useReq("message_translate"), Options{}); err != nil || fake.seen[0].Effort != "low" {
		t.Fatal("不認得的 effort 退成 low", err)
	}
	if _, err := api.Complete(bg, useReq("message_translate"), Options{Model: "claude-sonnet-5-5", Effort: "high"}); err != nil || fake.seen[1].Model != "claude-sonnet-5-5" || fake.seen[1].Effort != "high" {
		t.Fatal(err, fake.seen[1])
	}
	if _, err := api.Complete(bg, useReq("changelog_review"), Options{Model: "gpt-6-luna"}); kindOf(err) != KindBadConfig {
		t.Fatal("不允許的用途不能走 OpenAI", err)
	}
	if _, err := api.Complete(bg, useReq("message_translate"), Options{Model: "gpt-6-luna"}); kindOf(err) != KindOpenAINotConfigured {
		t.Fatal(err)
	}
	translate.OpenAIEnabled = true
	settings["message_translate"] = translate
	openai := &fakeMessages{t: t, steps: []step{{out: Outcome{Text: "譯", Model: "gpt-6-luna", Usage: usage(3, 4)}}}}
	api.OpenAI, api.OpenAIEndpoint = openai, "https://openai.example/v1/responses"
	reply, err := api.Complete(bg, useReq("message_translate"), Options{Model: "gpt-6-luna", Effort: "none"})
	if err != nil || reply.Text != "譯" || openai.seen[0].Key != "sk-openai-test" || openai.seen[0].Effort != "none" || openai.seen[0].Endpoint != api.OpenAIEndpoint || len(fake.seen) != 2 {
		t.Fatal("不會改走 Claude", err, openai.seen)
	}
	only := api.Ledger.SnapshotFor(10, ProviderOpenAI)
	if only["totals"].(map[string]any)["calls"] != uint64(1) || len(only["rows"].([]any)) != 1 || only["provider"] != "openai" || len(only["by_use"].(map[string]any)) != 1 {
		t.Fatal(only)
	}
	translate.GroupProblem = "translate: bad effort `bogus`"
	settings["message_translate"] = translate
	if _, err := api.Complete(bg, useReq("message_translate"), Options{}); kindOf(err) != KindBadConfig {
		t.Fatal(err)
	}
}

func TestTheLedgerKeepsTheNewestRowsAndRunningTotals(t *testing.T) {
	l := &Ledger{}
	for i := 0; i < LedgerCap+5; i++ {
		l.Record(newRow("schedule_outcome", "claude-haiku-5-5", 1, "", usage(1, 1), "end_turn"))
	}
	snap := l.Snapshot(1000)
	if len(snap["rows"].([]any)) != LedgerCap || snap["totals"].(map[string]any)["calls"] != uint64(LedgerCap+5) || snap["since"] != "daemon_start" || snap["provider"] != nil {
		t.Fatal(len(snap["rows"].([]any)))
	}
	raw, _ := serdejson.MarshalSortedString(l.Snapshot(1)["rows"].([]any)[0])
	if !strings.Contains(raw, `"error_kind":null`) || !strings.Contains(raw, `"stop_reason":"end_turn"`) || !strings.Contains(raw, `"ok":true`) {
		t.Fatal(raw)
	}
}

func TestRecordedBooksTheCallersClassificationAndOnlySpendsOnSuccess(t *testing.T) {
	dir := t.TempDir()
	api, _ := newAPI(t, fakeSettings{})
	api.Spend = &SpendLog{Files: localfs.New(), Clock: api.Clock, Path: SpendPath(dir)}
	bg := context.Background()
	req := Request{Model: "claude-haiku-5-5"}
	good := &fakeMessages{t: t, steps: []step{
		{out: Outcome{Text: "x", StopReason: "end_turn", Usage: usage(1_000_000, 0)}},
		{out: Outcome{Text: "x", StopReason: "max_tokens", Usage: usage(2_000_000, 0)}},
		{err: &Error{Kind: KindServer, Status: 500}, failed: usage(9, 0)},
	}}
	classify := func(o Outcome) Kind {
		if o.StopReason == "max_tokens" {
			return KindBadResponse
		}
		return ""
	}
	for i := 0; i < 3; i++ {
		api.Recorded(bg, good, req, "changelog_translate", classify)
	}
	totals := api.Ledger.Snapshot(10)["totals"].(map[string]any)
	if totals["ok"] != uint64(1) || totals["errors"] != uint64(2) || totals["input_tokens"] != uint64(3_000_009) {
		t.Fatal(totals)
	}
	since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
	got := ReadSpendSince(bg, localfs.New(), dir, since)
	if len(got) != 1 || got[0].MicroUSD != 100_000 {
		t.Fatal("只有成功的一筆落檔", got)
	}
	raw, _ := os.ReadFile(SpendPath(dir))
	if !strings.HasPrefix(string(raw), `{"at":"`) || !strings.Contains(string(raw), `","microusd":100000,"model":"claude-haiku-5-5","provider":"anthropic","use_case":"changelog_translate"}`+"\n") {
		t.Fatal(string(raw))
	}
	if st, _ := os.Stat(SpendPath(dir)); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
}

func TestMicroUSDPricingAndBadSpendLinesAreSkipped(t *testing.T) {
	m := int64(1_000_000)
	u := Usage{InputTokens: &m, OutputTokens: &m, CacheCreationInputTokens: &m, CacheReadInputTokens: &m}
	for model, want := range map[string]int64{"claude-haiku-5-5": 735_000, "claude-opus-5-5": 29_200_000, "claude-fable-5-1": 72_750_000} {
		if got, ok := CostMicroUSD(model, u); !ok || got != want {
			t.Fatal(model, got)
		}
	}
	if _, ok := CostMicroUSD("gpt-x", u); ok {
		t.Fatal("不認得的模型不猜")
	}
	dir := t.TempDir()
	bg := context.Background()
	log := &SpendLog{Files: localfs.New(), Clock: portstest.NewFakeClock(1_700_000_000_000), Path: SpendPath(dir)}
	for _, line := range []map[string]any{
		{"at": "2026-11-03T00:00:00.000Z", "use_case": "x", "model": "m", "microusd": 5},
		{"at": "2026-11-01T00:00:00.000Z", "use_case": "x", "model": "m", "microusd": 7},
		{"at": "2026-11-04T00:00:00.000Z", "use_case": "x", "model": "gpt-6-luna", "provider": "openai", "microusd": 11},
	} {
		if err := log.Append(bg, line); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(log.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("not json\n{\"at\":\"bad\",\"microusd\":1}\n{\"at\":\"2026-11-03T00:00:00Z\"}\n")
	_ = f.Close()
	since, _ := rstime.ParseRFC3339("2026-11-02T00:00:00Z")
	got := ReadSpendSince(bg, localfs.New(), dir, since)
	if len(got) != 1 || got[0].MicroUSD != 5 || got[0].At != "2026-11-03T00:00:00.000Z" {
		t.Fatal(got)
	}
	if o := ReadProviderSpendSince(bg, localfs.New(), dir, since, ProviderOpenAI); len(o) != 1 || o[0].MicroUSD != 11 {
		t.Fatal("OpenAI 的花費不算進 Claude", o)
	}
	if len(ReadSpendSince(bg, localfs.New(), filepath.Join(dir, "nope"), since)) != 0 {
		t.Fatal("檔不存在是空的")
	}
}

func TestAnOversizedSpendFileIsTrimmedToTheLastNinetyDays(t *testing.T) {
	dir := t.TempDir()
	clock := portstest.NewFakeClock(1_794_000_000_000)
	log := &SpendLog{Files: localfs.New(), Clock: clock, Path: SpendPath(dir)}
	if err := os.MkdirAll(filepath.Dir(log.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"at":"2020-01-01T00:00:00.000Z","microusd":1}` + "\n"
	recent := `{"at":"` + clock.Now().UTC().Add(-24*time.Hour).Format("2006-01-02T15:04:05.000Z") + `","microusd":2}` + "\n"
	if err := os.WriteFile(log.Path, []byte(strings.Repeat(old, SpendTrimBytes/len(old)+1)+recent+"garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(context.Background(), map[string]any{"at": "2026-11-03T00:00:00.000Z", "microusd": 3}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(log.Path)
	if string(raw) != recent+`{"at":"2026-11-03T00:00:00.000Z","microusd":3}`+"\n" {
		t.Fatal(len(raw), string(raw[:min(len(raw), 200)]))
	}
}

func TestABadEndpointIsRefusedBeforeTheHourlySlotIsSpent(t *testing.T) {
	p := reviewPlan()
	p.MaxPerHour, p.Endpoint = 1, "http://gateway.example.test/v1/messages"
	api, _ := newAPI(t, fakeSettings{"changelog_review": p})
	wire := fakeReply(200, nil, okBody)
	api.Claude = Client{API: anthropic.Client{HTTP: wire}}
	if _, err := api.Complete(context.Background(), useReq("changelog_review"), Options{}); kindOf(err) != KindBadConfig {
		t.Fatalf("error = %+v; want bad_config", err)
	}
	p.Endpoint = "https://gateway.example.test/v1/messages"
	api.Settings = fakeSettings{"changelog_review": p}
	if _, err := api.Complete(context.Background(), useReq("changelog_review"), Options{}); err != nil {
		t.Fatalf("a refused endpoint must not use the hourly slot: %+v", err)
	}
	if n := len(wire.Seen()); n != 1 {
		t.Fatalf("sent %d requests; want only the https one", n)
	}
}
