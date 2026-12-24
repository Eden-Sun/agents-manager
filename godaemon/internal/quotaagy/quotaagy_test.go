package quotaagy

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func js(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type m = map[string]any
type a = []any

func real(t *testing.T) string {
	return js(t, m{"conversation_id": "", "status": "SUCCESS", "command": m{"data": m{"groups": a{
		m{"name": "Gemini Models", "buckets": a{
			m{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.98, "reset_time": "2026-10-11T15:39:29Z"},
			m{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 0.23, "reset_time": "2026-10-05T15:00:00Z"},
		}},
		m{"name": "Claude and GPT models", "buckets": a{
			m{"id": "claude-gpt-weekly", "window": "weekly", "remaining_fraction": 1.0, "reset_time": "2026-10-11T15:56:55Z"},
			m{"id": "claude-gpt-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 0.67, "reset_time": "2026-10-05T15:30:00Z"},
		}},
	}}}})
}

func near(x, y float64) bool { return math.Abs(x-y) < 1e-9 }

func strp(s string) *string { return &s }

func eqStr(t *testing.T, got *string, want *string, what string) {
	t.Helper()
	if (got == nil) != (want == nil) || (got != nil && *got != *want) {
		g, w := "<nil>", "<nil>"
		if got != nil {
			g = *got
		}
		if want != nil {
			w = *want
		}
		t.Fatalf("%s: %q want %q", what, g, w)
	}
}

func keys(rows []Row) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Key)
	}
	return out
}

func mustOther(t *testing.T, f *ProbeFail) *ProbeFail {
	t.Helper()
	if f == nil || f.AuthRequired {
		t.Fatalf("want Other, got %+v", f)
	}
	return f
}

func mustAuth(t *testing.T, f *ProbeFail, what string) {
	t.Helper()
	if f == nil || !f.AuthRequired {
		t.Fatalf("%s: want AuthRequired, got %+v", what, f)
	}
}

func TestALocalProbeThatPrintedTheLoginWallAndHungIsAuthRequired(t *testing.T) {
	_, f := ReadLocalRun("local", true, "Authentication required\nPlease visit the URL to log in\n", "", 40)
	mustAuth(t, f, "stdout")
	_, f = ReadLocalRun("local", true, "", "Authentication required", 40)
	mustAuth(t, f, "stderr 也看")
	_, f = ReadLocalRun("local", true, "starting…", "", 40)
	o := mustOther(t, f)
	if o.Reason != "timeout" || !strings.Contains(o.Message, "did not finish within 40s") || !strings.Contains(o.Message, "starting") {
		t.Fatal(o)
	}
	_, f = ReadLocalRun("local", true, "", "", 40)
	if mustOther(t, f).Reason != "timeout" {
		t.Fatal(f)
	}
}

func TestALocalProbeThatPrintedItsUsageAndThenHungStillReadsIt(t *testing.T) {
	got, f := ReadLocalRun("local", true, real(t), "", 40)
	if f != nil {
		t.Fatal("逾時前已印出完整的額度，照讀", f)
	}
	if strings.Join(keys(got), ",") != "agy" || got[0].Quota.SevenDay == nil {
		t.Fatal("週窗照常填入")
	}
}

func TestAFinishedLocalProbeReadsUsageFromStdoutAndOnlyStderrCanAddTheLoginWall(t *testing.T) {
	if _, f := ReadLocalRun("local", false, real(t), "", 40); f != nil {
		t.Fatal(f)
	}
	_, f := ReadLocalRun("local", false, "", "Authentication required", 40)
	mustAuth(t, f, "stderr")
	if _, f := ReadLocalRun("local", false, real(t), "Authentication required (refreshing)", 40); f != nil {
		t.Fatal(f)
	}
	_, f = ReadLocalRun("local", false, "", "dial tcp: connection refused", 40)
	if mustOther(t, f).Reason != "unreadable" {
		t.Fatal(f)
	}
}

func TestTheRealOutputKeepsBothGeminiWindowsAndTheClaudeGPTPoolApart(t *testing.T) {
	got := ParseUsage(real(t))
	if strings.Join(keys(got), ",") != "agy" {
		t.Fatal(keys(got))
	}
	g := got[0].Quota
	if !near(g.SevenDay.UsedPct, 2) {
		t.Fatal("98% remaining = 2% used")
	}
	eqStr(t, g.SevenDay.ResetsAt, strp("2026-10-11T15:39:29.000Z"), "week reset")
	if !near(g.FiveHour.UsedPct, 77) {
		t.Fatal("remaining_fraction .23 = 77% used")
	}
	eqStr(t, g.FiveHour.ResetsAt, strp("2026-10-05T15:00:00.000Z"), "5h reset")
	if g.Fable != nil || g.Source != "agy-usage" {
		t.Fatal(g.Source)
	}
	if g.ClaudeGPTFiveHour == nil || !near(g.ClaudeGPTFiveHour.UsedPct, 33) {
		t.Fatal("Claude/GPT 5h 另存；remaining .67 = 33% used")
	}
	eqStr(t, g.ClaudeGPTFiveHour.ResetsAt, strp("2026-10-05T15:30:00.000Z"), "c5")
	if g.ClaudeGPTWeekly == nil || !near(g.ClaudeGPTWeekly.UsedPct, 0) {
		t.Fatal("Claude/GPT 週另存；remaining 1.0 = 0% used")
	}
	eqStr(t, g.ClaudeGPTWeekly.ResetsAt, strp("2026-10-11T15:56:55.000Z"), "cw")
	if g.FiveHour.UsedPct <= 76 {
		t.Fatal("Claude/GPT 組不蓋 Gemini 的 5h")
	}
}

func quotaJSON(t *testing.T, q quota.Quota) map[string]any {
	t.Helper()
	b, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnUnopenedClaudeGPTWindowHasNoResetTime(t *testing.T) {
	v := js(t, m{"command": m{"data": m{"groups": a{m{"name": "Claude and GPT models", "buckets": a{
		m{"id": "claude-gpt-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 1.0, "reset_time": "1970-01-01T00:00:00Z"},
		m{"id": "claude-gpt-weekly", "window": "weekly", "remaining_fraction": 1.0, "reset_time": "2026-12-10T17:17:58Z"},
	}}}}}})
	got := ParseUsage(v)
	if len(got) == 0 {
		t.Fatal("parsed")
	}
	g := got[0].Quota
	if g.ClaudeGPTFiveHour == nil {
		t.Fatal("5h 桶在")
	}
	eqStr(t, g.ClaudeGPTFiveHour.ResetsAt, nil, "epoch 0")
	if !near(g.ClaudeGPTFiveHour.UsedPct, 0) {
		t.Fatal(g.ClaudeGPTFiveHour.UsedPct)
	}
	eqStr(t, g.ClaudeGPTWeekly.ResetsAt, strp("2026-12-10T17:17:58.000Z"), "week")
	j := quotaJSON(t, g)
	if _, ok := j["claude_gpt_five_hour"]; !ok {
		t.Fatal(j)
	}
	if _, ok := j["argon_weekly"]; ok {
		t.Fatal(j)
	}
}

func TestLegacyTabRowsFillTheGeminiWeekAndTheClaudeGPTWeek(t *testing.T) {
	v := js(t, m{"response": "Gemini Models\tWeekly Limit Remaining\t97%\t2026-12-12T23:43:15Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t2026-12-10T17:17:58Z\n"})
	got := ParseUsage(v)
	if len(got) == 0 {
		t.Fatal("legacy parsed")
	}
	g := got[0].Quota
	if !near(g.SevenDay.UsedPct, 3) || !near(g.ClaudeGPTWeekly.UsedPct, 0) || g.ClaudeGPTFiveHour != nil {
		t.Fatal(g)
	}
}

func withArgon(t *testing.T) string {
	return js(t, m{"command": m{"data": m{"groups": a{
		m{"name": "Gemini Models", "buckets": a{
			m{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.85, "reset_time": "2026-11-27T08:11:25Z"},
			m{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 0.5, "reset_time": "2026-11-21T10:00:00Z"},
		}},
		m{"name": "Claude and GPT models", "buckets": a{
			m{"id": "3p-weekly", "window": "weekly", "remaining_fraction": 0.9, "reset_time": "2026-11-27T08:00:00Z"},
			m{"id": "3p-5h", "window": "five_hour", "remaining_fraction": 0.7, "reset_time": "2026-11-21T10:00:00Z"},
		}},
		m{"name": "Gemini 4 Argon", "buckets": a{
			m{"id": "gemini-argon-wtu-weekly", "window": "weekly", "remaining_fraction": 0.875, "reset_time": "2026-11-27T08:02:23Z"},
		}},
	}}}})
}

func TestArgonWeeklyIsKeptApartAndNeverOverwritesGeminiWeekly(t *testing.T) {
	got := ParseUsage(withArgon(t))
	if strings.Join(keys(got), ",") != "agy" {
		t.Fatal(keys(got))
	}
	g := got[0].Quota
	if !near(g.SevenDay.UsedPct, 15) {
		t.Fatal("gemini-weekly 剩 85% → 用 15%")
	}
	eqStr(t, g.SevenDay.ResetsAt, strp("2026-11-27T08:11:25.000Z"), "week")
	if !near(g.FiveHour.UsedPct, 50) {
		t.Fatal(g.FiveHour.UsedPct)
	}
	if g.ArgonWeekly == nil || !near(g.ArgonWeekly.UsedPct, 12.5) {
		t.Fatal("Argon 另存到 argon_weekly；剩 87.5% → 用 12.5%")
	}
	eqStr(t, g.ArgonWeekly.ResetsAt, strp("2026-11-27T08:02:23.000Z"), "argon")
	if g.Fable != nil {
		t.Fatal("fable")
	}
}

func TestNoArgonGroupMeansNoArgonKeyAndAnArgonFiveHourBucketIsIgnored(t *testing.T) {
	plain := js(t, m{"command": m{"data": m{"groups": a{m{"name": "Gemini Models", "buckets": a{m{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.5}}}}}}})
	got := ParseUsage(plain)
	if got[0].Quota.ArgonWeekly != nil {
		t.Fatal("argon")
	}
	if _, ok := quotaJSON(t, got[0].Quota)["argon_weekly"]; ok {
		t.Fatal("沒有就不序列化")
	}
	argon5h := js(t, m{"command": m{"data": m{"groups": a{m{"name": "Gemini 4 Argon", "buckets": a{m{"id": "gemini-argon-5h", "window": "five_hour", "remaining_fraction": 0.5}}}}}}})
	if ParseUsage(argon5h) != nil {
		t.Fatal("Argon 沒有 5 小時限制，只有 5h 桶就什麼都不讀")
	}
}

func TestThePlainTextTableReadsAllFourRowsAndEpochZeroIsNoneInItsUTCForm(t *testing.T) {
	text := "Gemini Models          Weekly Limit Remaining     97%   2026-12-12 23:43 UTC\n" +
		"Gemini Models          Five Hour Limit Remaining  94%   2026-12-06 04:43 UTC\n" +
		"Claude and GPT models  Weekly Limit Remaining    100%   2026-12-10 17:17 UTC\n" +
		"Claude and GPT models  Five Hour Limit Remaining 100%   1970-01-01 00:00 UTC\n"
	got := ParseUsage(text)
	if strings.Join(keys(got), ",") != "agy" {
		t.Fatal("plain text table parsed", keys(got))
	}
	g := got[0].Quota
	if !near(g.SevenDay.UsedPct, 3) {
		t.Fatal(g.SevenDay.UsedPct)
	}
	eqStr(t, g.SevenDay.ResetsAt, strp("2026-12-12T23:43:00.000Z"), "week")
	if !near(g.FiveHour.UsedPct, 6) {
		t.Fatal(g.FiveHour.UsedPct)
	}
	eqStr(t, g.FiveHour.ResetsAt, strp("2026-12-06T04:43:00.000Z"), "5h")
	if !near(g.ClaudeGPTWeekly.UsedPct, 0) {
		t.Fatal("cw")
	}
	eqStr(t, g.ClaudeGPTWeekly.ResetsAt, strp("2026-12-10T17:17:00.000Z"), "cw")
	if !near(g.ClaudeGPTFiveHour.UsedPct, 0) {
		t.Fatal("c5")
	}
	eqStr(t, g.ClaudeGPTFiveHour.ResetsAt, nil, "1970-01-01 00:00 UTC 是尚未開窗，不是重置時刻")
	if _, ok := quotaJSON(t, g)["claude_gpt_five_hour"]; !ok {
		t.Fatal("尚未開窗的 5h 仍序列化成一格，網頁顯示「尚未開始」")
	}
}

func TestEpochZeroInEveryTextSpellingIsNoneAndASecondsFormIsRead(t *testing.T) {
	seconds := "Claude and GPT models  Weekly Limit Remaining 40%   2026-12-10 17:17:58 UTC\n" +
		"Claude and GPT models  Five Hour Limit Remaining 60%   1970-01-01 00:00:00 UTC\n"
	got := ParseUsage(seconds)
	if len(got) == 0 {
		t.Fatal("seconds form parsed")
	}
	g := got[0].Quota
	eqStr(t, g.ClaudeGPTWeekly.ResetsAt, strp("2026-12-10T17:17:58.000Z"), "seconds")
	eqStr(t, g.ClaudeGPTFiveHour.ResetsAt, nil, "epoch seconds")
	tab := js(t, m{"response": "Gemini Models\tFive Hour Limit Remaining\t50%\t1970-01-01T00:00:00Z\n"})
	eqStr(t, ParseUsage(tab)[0].Quota.FiveHour.ResetsAt, nil, "tab")
	jsonText := js(t, m{"command": m{"data": m{"groups": a{m{"name": "Claude and GPT models", "buckets": a{m{"id": "claude-gpt-5h", "window": "five_hour", "remaining_fraction": 1.0, "reset_time": "1970-01-01 00:00 UTC"}}}}}}})
	eqStr(t, ParseUsage(jsonText)[0].Quota.ClaudeGPTFiveHour.ResetsAt, nil, "json text")
	bad := ParseUsage("Claude and GPT models  Weekly Limit Remaining 40%   2026-13-45 99:99 UTC\n")
	if len(bad) == 0 {
		t.Fatal("百分比還讀得到")
	}
	eqStr(t, bad[0].Quota.ClaudeGPTWeekly.ResetsAt, nil, "讀不懂的時間不編一個")
	if !near(bad[0].Quota.ClaudeGPTWeekly.UsedPct, 60) {
		t.Fatal(bad[0].Quota.ClaudeGPTWeekly.UsedPct)
	}
}

func TestTheLegacyResponseFormatStillPopulatesItsWeeklyWindow(t *testing.T) {
	legacy := js(t, m{"response": "Gemini Models\tWeekly Limit Remaining\t98%\t2026-10-11T15:39:29Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t2026-10-11T15:56:55Z\n"})
	got := ParseUsage(legacy)
	if len(got) != 1 {
		t.Fatal("legacy Claude/GPT row is ignored", len(got))
	}
	if got[0].Quota.SevenDay.UsedPct != 2.0 || got[0].Quota.FiveHour != nil {
		t.Fatal(got[0].Quota)
	}
}

func TestAFormatChangeIsNoneNeverAMadeUpNumber(t *testing.T) {
	for _, bad := range []string{
		"",
		"not json",
		`{"response": 5}`,
		`{"status":"SUCCESS"}`,
		`{"response": "nothing useful here\n"}`,
		`{"response": "Gemini Models\tWeekly Limit Remaining\tunknown\t2026-10-11T15:39:29Z"}`,
		`{"response": "Gemini Models\tDaily Limit Remaining\t90%\t2026-10-11T15:39:29Z"}`,
		`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"five_hour","remaining_fraction":1.4}]}]}}}`,
		`{"command":{"data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"claude-gpt-monthly","window":"monthly","remaining_fraction":0.5}]}]}}}`,
		`{"response": "Some Other Models\tWeekly Limit Remaining\t90%\t2026-10-11T15:39:29Z"}`,
	} {
		if ParseUsage(bad) != nil {
			t.Fatalf("%q", bad)
		}
	}
}

func TestExtraColumnsAMissingResetAndOutOfRangePercentagesAreTolerated(t *testing.T) {
	r := js(t, m{"response": "Gemini Models\tWeekly Limit Remaining\t120%\nClaude and GPT models\tWeekly Limit Remaining\t40%\tnote\t2026-10-11T00:00:00+00:00\n"})
	got := ParseUsage(r)
	g := got[0].Quota.SevenDay
	if g.UsedPct != 0.0 || g.ResetsAt != nil {
		t.Fatal("超過 100% 夾進範圍、沒有重置時間就是 None")
	}
	if len(got) != 1 {
		t.Fatal("Claude/GPT weekly row is ignored")
	}
	one := js(t, m{"response": "Gemini Models\tWeekly Limit Remaining\t50%\t2026-10-11T00:00:00Z"})
	if len(ParseUsage(one)) != 1 {
		t.Fatal("one")
	}
}

func TestTheProbeRunsInAThrowawayDirWithoutUpdatesOrStdinAndCleansUp(t *testing.T) {
	s := ProbeScript(strp("/home/u/.local/bin/agy"))
	if !strings.Contains(s, "mktemp -d") || !strings.Contains(s, `rm -rf "$d"`) {
		t.Fatal(s)
	}
	if !strings.Contains(s, "AGY_CLI_DISABLE_AUTO_UPDATE=true") || !strings.Contains(s, "'/home/u/.local/bin/agy' usage --output-format json </dev/null") {
		t.Fatal(s)
	}
	if !strings.Contains(s, "'/home/u/.local/bin/agy' -p /usage --output-format json </dev/null") {
		t.Fatal(s)
	}
	if !strings.Contains(ProbeScript(strp("/tmp/a b/agy")), "'/tmp/a b/agy'") {
		t.Fatal("路徑要 quote")
	}
	n := ProbeScript(nil)
	if !strings.Contains(n, " agy usage") && !strings.Contains(n, "'agy' usage") && !strings.Contains(n, "agy usage") {
		t.Fatal(n)
	}
}

func writeExec(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runSh(t *testing.T, script string) (string, int) {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", script).Output()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func TestTheScriptRunsAFakeAgyInATempDirThatIsGoneAfterwards(t *testing.T) {
	dir := t.TempDir()
	fake, seen := filepath.Join(dir, "agy"), filepath.Join(dir, "seen.txt")
	writeExec(t, fake, "#!/bin/sh\npwd > "+seen+"\necho \"$AGY_CLI_DISABLE_AUTO_UPDATE $*\" >> "+seen+"\nprintf '%s' '"+real(t)+"'\n")
	out, code := runSh(t, ProbeScript(&fake))
	if code != 0 || ParseUsage(out) == nil {
		t.Fatal(code, out)
	}
	b, _ := os.ReadFile(seen)
	lines := rustLines(string(b))
	if _, err := os.Stat(lines[0]); strings.HasPrefix(lines[0], dir) || err == nil {
		t.Fatal("拋棄式 cwd 用完刪掉：", lines[0])
	}
	if lines[1] != "true usage --output-format json" {
		t.Fatal(lines[1])
	}
}

func TestTheScriptFallsBackToPrintUsageWhenUsageSubcommandIsUnsupported(t *testing.T) {
	dir := t.TempDir()
	fake, calls := filepath.Join(dir, "agy"), filepath.Join(dir, "calls.txt")
	writeExec(t, fake, "#!/bin/sh\necho \"$*\" >> "+calls+"\nif [ \"$1\" = usage ]; then echo 'unknown command: usage' >&2; exit 2; fi\nprintf '%s\\n' '"+real(t)+"'\n")
	out, code := runSh(t, ProbeScript(&fake))
	if code != 0 {
		t.Fatal(code)
	}
	l, ok := JSONLine(out)
	if !ok || ParseUsage(l) == nil {
		t.Fatal("JSON line", out)
	}
	b, _ := os.ReadFile(calls)
	if got := strings.Join(rustLines(string(b)), "|"); got != "usage --output-format json|-p /usage --output-format json" {
		t.Fatal(got)
	}
}

func TestAnIdentityProbePutsItsHomeInFrontOfAgyAndTheDefaultIsUnchanged(t *testing.T) {
	env := map[string]string{"HOME": "/home/u/.agy-ag1"}
	s := ProbeScriptWithEnv(strp("/home/u/.local/bin/agy"), env)
	if !strings.Contains(s, "AGY_CLI_DISABLE_AUTO_UPDATE=true HOME='/home/u/.agy-ag1' '/home/u/.local/bin/agy' usage") ||
		!strings.Contains(s, "AGY_CLI_DISABLE_AUTO_UPDATE=true HOME='/home/u/.agy-ag1' '/home/u/.local/bin/agy' -p /usage") {
		t.Fatal(s)
	}
	if ProbeScript(strp("/a/agy")) != ProbeScriptWithEnv(strp("/a/agy"), map[string]string{}) {
		t.Fatal("default")
	}
	p := PaneProbeCommandWithEnv(strp("/a/agy"), env)
	if !strings.Contains(p, "HOME='/home/u/.agy-ag1' '/a/agy' usage") || !strings.Contains(p, "HOME='/home/u/.agy-ag1' '/a/agy' -p /usage") {
		t.Fatal(p)
	}
	if PaneProbeCommand(strp("/a/agy")) != PaneProbeCommandWithEnv(strp("/a/agy"), map[string]string{}) {
		t.Fatal("pane default")
	}
	if EnvAssignments(map[string]string{"A;rm": "x"}) != "" {
		t.Fatal("bad env name")
	}
}

func TestTheIdentityProbeRunsAgyWithTheIdentityHome(t *testing.T) {
	dir := t.TempDir()
	fake, seen := filepath.Join(dir, "agy"), filepath.Join(dir, "home.txt")
	writeExec(t, fake, "#!/bin/sh\necho \"$HOME\" > "+seen+"\nprintf '%s' '"+real(t)+"'\n")
	home := filepath.Join(dir, "ag1-home")
	out, code := runSh(t, ProbeScriptWithEnv(&fake, map[string]string{"HOME": home}))
	if code != 0 || ParseUsage(out) == nil {
		t.Fatal(code, out)
	}
	b, _ := os.ReadFile(seen)
	if strings.TrimSpace(string(b)) != home {
		t.Fatal(string(b))
	}
}

const verifyOut = "error: Eligibility check failed: Your current account is not eligible for Antigravity. Verify your account to continue.\n\nAlternatively, try signing in with another personal Google account.\n\nPlease verify your account in your browser to continue:\nhttps://accounts.example.test/signin?rapt=SECRET123"

func TestAnAccountThatMustVerifyIsAVerifyFailureOnEveryPathAndNeverCarriesTheURL(t *testing.T) {
	one := 1
	var fails []*ProbeFail
	for _, f := range []func() ([]Row, *ProbeFail){
		func() ([]Row, *ProbeFail) { return ReadUsage("local", &one, verifyOut) },
		func() ([]Row, *ProbeFail) { return ReadUsage("local", nil, verifyOut) },
		func() ([]Row, *ProbeFail) { return ReadLocalRun("local", false, verifyOut, "", 40) },
		func() ([]Row, *ProbeFail) { return ReadLocalRun("local", false, "", verifyOut, 40) },
		func() ([]Row, *ProbeFail) { return ReadLocalRun("local", true, verifyOut, "", 40) },
		func() ([]Row, *ProbeFail) { return ReadLocalRun("local", true, "", verifyOut, 40) },
	} {
		_, fail := f()
		fails = append(fails, fail)
	}
	for _, f := range fails {
		o := mustOther(t, f)
		if o.Reason != "verify" || strings.Contains(o.Message, "http") || strings.Contains(o.Message, "SECRET123") {
			t.Fatal(o)
		}
	}
}

func TestVerifyingIsNotALogout(t *testing.T) {
	one := 1
	if _, f := ReadUsage("local", &one, verifyOut); f != nil && f.AuthRequired {
		t.Fatal(f)
	}
	if _, f := ReadLocalRun("local", true, verifyOut, "", 40); f != nil && f.AuthRequired {
		t.Fatal(f)
	}
}

func TestAPaneThatTimedOutOnTheVerifyScreenIsAVerifyFailure(t *testing.T) {
	if mustOther(t, ProbeTimeoutFailure("local", 40, verifyOut)).Reason != "verify" {
		t.Fatal("verify")
	}
	if mustOther(t, ProbeTimeoutFailure("local", 40, "still starting up")).Reason != "timeout" {
		t.Fatal("timeout")
	}
}

func TestEveryProbeMessageHasItsURLsReplacedBeforeTheTailIsTaken(t *testing.T) {
	three := 3
	_, f := ReadUsage("local", &three, strings.Repeat("padding ", 60)+"https://example.test/x?token=TOKEN123")
	o := mustOther(t, f)
	if strings.Contains(o.Message, "http") || strings.Contains(o.Message, "TOKEN123") {
		t.Fatal(o.Message)
	}
	if Other("pane", "ssh failed: see https://host.example/err?k=KEY").Message != "ssh failed: see <URL>" {
		t.Fatal("redact")
	}
}

func TestThePaneOutputParsersReadTheLastCompleteRunAndSpotTheLoginWall(t *testing.T) {
	two := PaneBegin + "\nold\n" + PaneBegin + "\n{\"a\":1}\n" + PaneDone + "0\n"
	if rc, body, ok := PaneDoneOut(two); !ok || rc != 0 || body != `{"a":1}` {
		t.Fatal(rc, body, ok)
	}
	if _, _, ok := PaneDoneOut(PaneBegin + "\nstill running"); ok {
		t.Fatal("沒有 DONE＝還沒結束")
	}
	if rc, body, ok := PaneDoneOut(PaneDone + "1\n"); !ok || rc != 1 || body != "" {
		t.Fatal("mktemp 失敗：只有 DONE")
	}
	if rc, _, ok := PaneDoneOut(PaneBegin + "\nx\n" + PaneDone + "zz\n"); !ok || rc != 1 {
		t.Fatal("結束碼讀不懂當失敗")
	}
	if !AuthRequired("Authentication required. Please visit the URL to log in") || !AuthRequired("AUTHENTICATION REQUIRED") || AuthRequired(`{"status":"SUCCESS"}`) {
		t.Fatal("auth")
	}
	if l, ok := JSONLine("warning: x\n  {\"a\":1}  \ntrailer"); !ok || l != `{"a":1}` {
		t.Fatal(l)
	}
	if _, ok := JSONLine("no json here"); ok {
		t.Fatal("no json")
	}
	if AuthRequired(AfterBegin("Authentication required\n" + PaneBegin + "\nok\n")) {
		t.Fatal("after begin")
	}
}

func usageJSON(t *testing.T) string {
	return js(t, m{"status": "SUCCESS", "command": m{"data": m{"groups": a{m{"name": "Gemini Models", "buckets": a{
		m{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.98, "reset_time": "2026-10-11T15:39:29Z"},
		m{"id": "gemini-5h", "window": "five_hour", "remaining_fraction": 0.23, "reset_time": "2026-10-05T15:00:00Z"},
	}}}}}})
}

func TestThePaneCommandRunsInAThrowawayDirAndPrintsTheMarkers(t *testing.T) {
	dir := t.TempDir()
	fake, seen := filepath.Join(dir, "agy"), filepath.Join(dir, "seen.txt")
	writeExec(t, fake, "#!/bin/sh\npwd > "+seen+"\necho \"$AGY_CLI_DISABLE_AUTO_UPDATE $*\" >> "+seen+"\nprintf '%s\\n' '"+usageJSON(t)+"'\nexit 3\n")
	text, _ := runSh(t, PaneProbeCommand(&fake))
	rc, body, ok := PaneDoneOut(text)
	if !ok || rc != 3 {
		t.Fatal("agy 的結束碼傳得出來", text)
	}
	if _, f := ReadUsage("h", &rc, body); f != nil {
		t.Fatal("JSON 那行照樣讀得到", f)
	}
	b, _ := os.ReadFile(seen)
	lines := rustLines(string(b))
	if _, err := os.Stat(lines[0]); strings.HasPrefix(lines[0], dir) || err == nil {
		t.Fatal("拋棄式 cwd 用完刪掉：", lines[0])
	}
	if lines[1] != "true usage --output-format json" {
		t.Fatal(lines[1])
	}
	if c := PaneProbeCommand(nil); strings.Contains(c, PaneBegin) || strings.Contains(c, PaneDone) {
		t.Fatal("回顯的指令不能長得像標記")
	}
}

func TestTheFailureRecordDoesNotTouchOtherHostsOrOtherTools(t *testing.T) {
	info := map[string]tools.ToolInfo{"agy": {}, "claude": {}}
	plain := js(t, info)
	p := NewProbeErrors()
	host := "agy-json-x"
	if js(t, p.ToolsJSON(host, info)) != plain {
		t.Fatal("沒有失敗記錄：跟原本的序列化一模一樣")
	}
	if !p.Set(host, &ProbeError{Reason: "timeout", Message: "m", At: "t"}) {
		t.Fatal("set")
	}
	if p.Set(host, &ProbeError{Reason: "timeout", Message: "m", At: "later"}) {
		t.Fatal("同樣的原因不重複推")
	}
	v := p.ToolsJSON(host, info)
	if v["agy"].(map[string]any)["quota_error"].(map[string]any)["reason"] != "timeout" {
		t.Fatal(v)
	}
	if strings.Contains(js(t, v["claude"]), "quota_error") {
		t.Fatal("claude")
	}
	if js(t, p.ToolsJSON("other-host", info)) != plain {
		t.Fatal("other host")
	}
	if !p.Set(host, nil) || js(t, p.ToolsJSON(host, info)) != plain {
		t.Fatal("cleared")
	}
}

func TestAgyPollMatchesCodexPanePoll(t *testing.T) {
	if AgyPoll.Seconds() != 60 {
		t.Fatal(AgyPoll)
	}
	if ProbeTimeout.Seconds() < 10 {
		t.Fatal(ProbeTimeout)
	}
}

func agy1514Fixture(t *testing.T, credits any) string {
	data := m{"groups": a{
		m{"name": "Gemini Models", "buckets": a{
			m{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.8, "reset_time": "2026-11-28T09:04:47Z"},
			m{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 0.6, "reset_time": "2026-11-21T19:04:47Z"},
		}},
		m{"name": "Claude and GPT models", "buckets": a{
			m{"id": "3p-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 1.0, "reset_time": "2026-11-28T16:30:57Z"},
			m{"id": "3p-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 1.0, "reset_time": "2026-11-21T21:30:57Z"},
		}},
	}}
	root := m{"conversation_id": "", "status": "SUCCESS", "command": m{"name": "usage", "data": data}}
	if credits != nil {
		data["credits"] = credits
		root["credits"] = credits
	}
	return js(t, root)
}

func TestAgy1514UsageWithAndWithoutCredits(t *testing.T) {
	for _, credits := range []any{0, 100, nil} {
		raw := agy1514Fixture(t, credits)
		parsed := ParseUsage(raw)
		if len(parsed) != 1 || parsed[0].Key != "agy" || parsed[0].Quota.LimitHit != nil {
			t.Fatal(credits, parsed)
		}
		q := parsed[0].Quota
		if q.FiveHour == nil || math.Abs(q.FiveHour.UsedPct-40) >= 1e-6 {
			t.Fatal("five hour window")
		}
		eqStr(t, q.FiveHour.ResetsAt, strp("2026-11-21T19:04:47.000Z"), "5h")
		if q.SevenDay == nil || math.Abs(q.SevenDay.UsedPct-20) >= 1e-6 {
			t.Fatal("seven day window")
		}
		eqStr(t, q.SevenDay.ResetsAt, strp("2026-11-28T09:04:47.000Z"), "7d")
		zero := 0
		res, f := ReadUsage("local", &zero, raw)
		if f != nil || len(res) != 1 || res[0].Quota.LimitHit != nil ||
			math.Abs(res[0].Quota.FiveHour.UsedPct-40) >= 1e-6 || math.Abs(res[0].Quota.SevenDay.UsedPct-20) >= 1e-6 {
			t.Fatal("read usage ok", f)
		}
	}
}

func TestKickFlagsAllComeBeforeThePromptFlag(t *testing.T) {
	model := "gemini-3.8-flash-low"
	for _, cmd := range []string{KickScriptWithEnv(nil, nil, &model), PaneKickCommand(nil, nil, &model)} {
		tail := strings.SplitN(cmd, " </dev/null", 2)[0]
		if !strings.HasSuffix(tail, "--disable-slash-commands --print-timeout 60s --effort low --model 'gemini-3.8-flash-low' -p hi") {
			t.Fatal(tail)
		}
		if strings.Count(tail, " -p ") != 1 {
			t.Fatal("-p 只出現一次：", tail)
		}
	}
	if n := KickScriptWithEnv(nil, nil, nil); !strings.Contains(n, "--effort low -p hi </dev/null") {
		t.Fatal(n)
	}
}

func TestKickOutcomeAndModelsSignIn(t *testing.T) {
	mustAuth(t, KickOutcome(false, false, "Error: Please sign in to view available models."), "sign in")
	mustAuth(t, KickOutcome(true, true, "Authentication required"), "auth first")
	if mustOther(t, KickOutcome(true, true, "x")).Reason != "timeout" || mustOther(t, KickOutcome(false, false, "boom\nend")).Reason != "kick" {
		t.Fatal("kick")
	}
	if got := mustOther(t, KickOutcome(false, false, "quota request rejected: model unavailable")).Message; !strings.Contains(got, "quota request rejected: model unavailable") {
		t.Fatalf("the failure text must keep the output: %q", got)
	}
	if KickOutcome(false, true, "ok") != nil {
		t.Fatal("ok")
	}
	if Tail("abcdef", 3) != "def" || Tail("ab", 3) != "ab" {
		t.Fatal("tail")
	}
}

func readAGYRow(t *testing.T, text string) quota.Quota {
	t.Helper()
	rows, fail := ReadLocalRun("local", false, text, "", 40)
	if fail != nil || len(rows) != 1 || rows[0].Key != "agy" || rows[0].Quota.Source != "agy-usage" || rows[0].Quota.LimitHit != nil {
		t.Fatalf("expected one successful agy reading: %+v, %+v", rows, fail)
	}
	return rows[0].Quota
}

func TestAGYUnknownBuckets(t *testing.T) {
	for _, bucket := range []string{
		`{"id":"gemini-weekly","reset_time":"2026-12-19T09:04:47Z"}`,
		`{"id":"gemini-5h","remaining_fraction":null}`,
		`{"id":"claude-5h","remaining_amount":0}`,
		`{"id":"gemini-argon-wtu-weekly","remaining_amount":120}`,
	} {
		q := readAGYRow(t, `{"command":{"data":{"groups":[{"buckets":[`+bucket+`]}]}}}`)
		body := quotaJSON(t, q)
		for _, k := range []string{"five_hour", "seven_day", "limit_hit"} {
			if v, ok := body[k]; !ok || v != nil {
				t.Fatal(bucket, body)
			}
		}
		for _, k := range []string{"argon_weekly", "claude_gpt_five_hour", "claude_gpt_weekly"} {
			if _, ok := body[k]; ok {
				t.Fatal(bucket, body)
			}
		}
		if q.Exhausted(quota.FiveHour, time.Now()) || q.Exhausted(quota.SevenDay, time.Now()) {
			t.Fatal("unknown quota blocked dispatch")
		}
	}
}

func TestAGYMixedBuckets(t *testing.T) {
	q := readAGYRow(t, `{"command":{"data":{"groups":[{"buckets":[
		{"id":"gemini-weekly","remaining_fraction":0.8,"reset_time":"2026-12-19T09:04:47Z"},
		{"id":"gemini-5h"},{"id":"claude-weekly","remaining_amount":120},
		{"id":"claude-5h","remaining_fraction":0.5},{"id":"claude-5h","remaining_fraction":null}
	]}]}}}`)
	if q.SevenDay == nil || !near(q.SevenDay.UsedPct, 20) || q.FiveHour != nil || q.ClaudeGPTWeekly != nil || q.ClaudeGPTFiveHour == nil || q.ClaudeGPTFiveHour.UsedPct != 50 {
		t.Fatal(q)
	}
	eqStr(t, q.SevenDay.ResetsAt, strp("2026-12-19T09:04:47.000Z"), "weekly reset")
}

func TestAGYUnknownText(t *testing.T) {
	for _, text := range []string{
		"Gemini Models  Weekly Limit Remaining  Quota info unavailable  2026-12-19 23:43 UTC",
		"Claude and GPT models  Five Hour Limit Remaining  1,200 remaining",
		"Gemini Models  Five Hour Limit Remaining  0 REMAINING",
		js(t, m{"response": "Gemini Models\tWeekly Limit Remaining\tquota info unavailable"}),
	} {
		q := readAGYRow(t, text)
		if q.FiveHour != nil || q.SevenDay != nil || q.ClaudeGPTFiveHour != nil || q.ClaudeGPTWeekly != nil {
			t.Fatal(text, q)
		}
	}
	for _, bad := range []string{"info unavailable", "remaining", "-1 remaining", "quota info unavailable"} {
		label := "Weekly"
		if bad == "quota info unavailable" {
			label = "Monthly"
		}
		if ParseUsage("Gemini Models  "+label+"  "+bad) != nil {
			t.Fatal(bad)
		}
	}
	q := readAGYRow(t, "Gemini Models  Weekly  quota info unavailable\nGemini Models  Weekly  97%\nClaude and GPT  Five Hour  1,200 remaining")
	if q.SevenDay == nil || q.SevenDay.UsedPct != 3 || q.ClaudeGPTFiveHour != nil {
		t.Fatal(q)
	}
}

func TestAGYZeroRemaining(t *testing.T) {
	for _, text := range []string{
		`{"command":{"data":{"groups":[{"buckets":[{"id":"gemini-5h","remaining_fraction":0}]}]}}}`,
		"Gemini Models  Five Hour Limit Remaining  0%",
	} {
		q := readAGYRow(t, text)
		if q.FiveHour == nil || q.FiveHour.UsedPct != 100 || !q.Exhausted(quota.FiveHour, time.Now()) {
			t.Fatal(text, q)
		}
	}
}
