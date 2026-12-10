package quota

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

var _ KickProbes = AgyDeps{}

const agyUsageJSON = `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.98,"reset_time":"2026-10-11T15:39:29Z"},{"id":"gemini-5h","window":"five_hour","remaining_fraction":0.23,"reset_time":"2026-10-05T15:00:00Z"}]}]}}}`

func agyScreen(body string, rc int) string {
	return AgyPaneBegin + "\n" + body + "\n" + AgyPaneDone + strconv.Itoa(rc) + "\n"
}

func TestTheAgyPaneOutputParsersReadTheLastCompleteRunAndSpotTheLoginWall(t *testing.T) {
	two := AgyPaneBegin + "\nold\n" + AgyPaneBegin + "\n{\"a\":1}\n" + AgyPaneDone + "0\n"
	if r, ok := AgyPaneDoneOf(two); !ok || r.RC != 0 || r.Text != `{"a":1}` {
		t.Fatal(r, ok)
	}
	if _, ok := AgyPaneDoneOf(AgyPaneBegin + "\nstill running"); ok {
		t.Fatal("沒有 DONE＝還沒結束")
	}
	if r, ok := AgyPaneDoneOf(AgyPaneDone + "1\n"); !ok || r.RC != 1 || r.Text != "" {
		t.Fatal(r)
	}
	if r, _ := AgyPaneDoneOf(AgyPaneBegin + "\nx\n" + AgyPaneDone + "zz\n"); r.RC != 1 {
		t.Fatal("結束碼讀不懂當失敗")
	}
	if !AgyAuthRequired("Authentication required. Please visit the URL to log in") || !AgyAuthRequired("AUTHENTICATION REQUIRED") || AgyAuthRequired(`{"status":"SUCCESS"}`) {
		t.Fatal("auth_required")
	}
	if l, ok := AgyJSONLine("warning: x\n  {\"a\":1}  \ntrailer"); !ok || l != `{"a":1}` {
		t.Fatal(l)
	}
	if _, ok := AgyJSONLine("no json here"); ok {
		t.Fatal("json_line")
	}
	if AgyAuthRequired(AgyAfterBegin("Authentication required\n" + AgyPaneBegin + "\nok\n")) {
		t.Fatal("after_begin")
	}
}

func TestTheAgyFailureRecordDoesNotTouchOtherHostsOrOtherTools(t *testing.T) {
	p := NewAgyProbeErrors()
	fresh := func() map[string]any { return map[string]any{"agy": map[string]any{}, "claude": map[string]any{}} }
	if _, ok := p.ToolsJSON("h", fresh())["agy"].(map[string]any)["quota_error"]; ok {
		t.Fatal("沒有失敗記錄")
	}
	if !p.Set("h", &AgyProbeError{Reason: "timeout", Message: "m", At: "t"}) || p.Set("h", &AgyProbeError{Reason: "timeout", Message: "m", At: "later"}) {
		t.Fatal("同樣的原因不重複推")
	}
	v := p.ToolsJSON("h", fresh())
	if v["agy"].(map[string]any)["quota_error"].(map[string]any)["reason"] != "timeout" {
		t.Fatal(v)
	}
	if _, ok := v["claude"].(map[string]any)["quota_error"]; ok {
		t.Fatal("claude untouched")
	}
	if _, ok := p.ToolsJSON("other", fresh())["agy"].(map[string]any)["quota_error"]; ok {
		t.Fatal("other host")
	}
	if !p.Set("h", nil) || p.Set("h", nil) {
		t.Fatal("clear")
	}
}

func failOf(t *testing.T, err error) ProbeFail {
	t.Helper()
	var pf ProbeFail
	if !errors.As(err, &pf) {
		t.Fatalf("not a ProbeFail: %v", err)
	}
	return pf
}

func TestALocalAgyProbeIsClassifiedLikeRust(t *testing.T) {
	if !failOf(t, second(AgyReadLocalRun("local", true, "Authentication required\nPlease visit the URL to log in\n", "", 40))).Auth {
		t.Fatal("login wall then hung")
	}
	if !failOf(t, second(AgyReadLocalRun("local", true, "", "Authentication required", 40))).Auth {
		t.Fatal("stderr 也看")
	}
	pf := failOf(t, second(AgyReadLocalRun("local", true, "starting…", "", 40)))
	if pf.Reason != "timeout" || !strings.Contains(pf.Message, "did not finish within 40s") || !strings.Contains(pf.Message, "starting") {
		t.Fatal(pf)
	}
	if got, err := AgyReadLocalRun("local", true, agyUsageJSON, "", 40); err != nil || len(got) != 1 || got[0].Quota.SevenDay == nil {
		t.Fatal("逾時前已印出完整的額度，照讀", err)
	}
	if _, err := AgyReadLocalRun("local", false, agyUsageJSON, "Authentication required (refreshing)", 40); err != nil {
		t.Fatal(err)
	}
	if !failOf(t, second(AgyReadLocalRun("local", false, "", "Authentication required", 40))).Auth {
		t.Fatal("finished: stderr login wall")
	}
	if pf := failOf(t, second(AgyReadLocalRun("local", false, "", "dial tcp: connection refused", 40))); pf.Reason != "unreadable" {
		t.Fatal(pf)
	}
	if pf := failOf(t, second(AgyReadUsage("h", nil, "Eligibility check failed: https://accounts.example/x?code=1 now"))); pf.Reason != "verify" || strings.Contains(pf.Message, "https://") || !strings.Contains(pf.Message, "<URL>") {
		t.Fatal(pf)
	}
}

func second[T any](_ T, err error) error { return err }

func TestKickFlagsAllComeBeforeThePromptFlag(t *testing.T) {
	m := "gemini-3.8-flash-low"
	for _, cmd := range []string{AgyKickScript(nil, nil, &m), AgyPaneKickCommand(nil, nil, &m)} {
		tail, _, _ := strings.Cut(cmd, " </dev/null")
		if !strings.HasSuffix(tail, "--disable-slash-commands --print-timeout 60s --effort low --model 'gemini-3.8-flash-low' -p hi") || strings.Count(tail, " -p ") != 1 {
			t.Fatal(tail)
		}
	}
	if !strings.Contains(AgyKickScript(nil, nil, nil), "--effort low -p hi </dev/null") {
		t.Fatal("no model")
	}
}

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestTheAgyScriptRunsAFakeAgyInATempDirThatIsGoneAfterwardsAndFallsBack(t *testing.T) {
	dir := t.TempDir()
	fake, seen := filepath.Join(dir, "agy"), filepath.Join(dir, "seen.txt")
	writeExec(t, fake, "#!/bin/sh\npwd >> "+seen+"\necho \"$AGY_CLI_DISABLE_AUTO_UPDATE $*\" >> "+seen+"\nif [ \"$1\" = usage ] && [ -n \"$FALLBACK\" ]; then echo 'unknown command: usage' >&2; exit 2; fi\nprintf '%s\\n' '"+agyUsageJSON+"'\n")
	out, err := exec.Command("/bin/sh", "-c", AgyProbeScript(&fake, nil)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := qm.ParseAgyUsage(string(out)); !ok {
		t.Fatal(string(out))
	}
	lines := strings.Split(strings.TrimSpace(readFile(t, seen)), "\n")
	if strings.HasPrefix(lines[0], dir) || exists(lines[0]) || lines[1] != "true usage --output-format json" {
		t.Fatal(lines)
	}
	_ = os.Remove(seen)
	out, err = exec.Command("/bin/sh", "-c", "FALLBACK=1; export FALLBACK; "+AgyProbeScript(&fake, nil)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := AgyJSONLine(string(out)); !ok || l == "" {
		t.Fatal(string(out))
	}
	lines = strings.Split(strings.TrimSpace(readFile(t, seen)), "\n")
	if len(lines) != 4 || lines[1] != "true usage --output-format json" || lines[3] != "true -p /usage --output-format json" {
		t.Fatal(lines)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestTheAgyPaneCommandRunsInAThrowawayDirAndPrintsTheMarkers(t *testing.T) {
	dir := t.TempDir()
	fake, seen := filepath.Join(dir, "agy"), filepath.Join(dir, "seen.txt")
	writeExec(t, fake, "#!/bin/sh\npwd > "+seen+"\necho \"$AGY_CLI_DISABLE_AUTO_UPDATE $*\" >> "+seen+"\nprintf '%s\\n' '"+agyUsageJSON+"'\nexit 3\n")
	out, _ := exec.Command("/bin/sh", "-c", AgyPaneProbeCommand(&fake, map[string]string{"HOME": dir, "bad name": "x"})).Output()
	r, ok := AgyPaneDoneOf(string(out))
	if !ok || r.RC != 3 {
		t.Fatal(string(out))
	}
	if _, err := AgyReadUsage("h", &r.RC, r.Text); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(readFile(t, seen)), "\n")
	if strings.HasPrefix(lines[0], dir) || exists(lines[0]) || lines[1] != "true usage --output-format json" {
		t.Fatal(lines)
	}
	cmd := AgyPaneProbeCommand(nil, nil)
	if strings.Contains(cmd, AgyPaneBegin) || strings.Contains(cmd, AgyPaneDone) {
		t.Fatal("回顯的指令不能長得像標記")
	}
}

type agyStore struct {
	mu  sync.Mutex
	set map[string]qm.Quota
}

func (s *agyStore) SetFenced(host, base string, q qm.Quota, _ *qm.Fence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set[qm.QuotaKey(host, base)] = q
	return nil
}

func (s *agyStore) Get(k string) (qm.Quota, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.set[k]
	return q, ok
}

func (s *agyStore) Forget(k string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.set, k)
}

type agyFixture struct {
	d          *AgyDeps
	h          *fakeMarkedHerdr
	store      *agyStore
	tools      toolsMap
	gen        uint64
	emitted    int
	detects    int
	detectErrs []error
	idLogins   []string
	token      *bool
	local      bool
	localRun   hosts.LocalRun
}

func newAgyFixture(t *testing.T, loggedIn *bool) *agyFixture {
	t.Helper()
	path := "/Users/me/.local/bin/agy"
	f := &agyFixture{h: newFakeMarked(), store: &agyStore{set: map[string]qm.Quota{}}, gen: 1}
	f.tools = toolsMap{"m4p": {Tools: map[string]tools.ToolInfo{"agy": {Installed: true, Path: &path, LoggedIn: loggedIn}}, Identities: map[string]tools.IdentityInfo{}}}
	current := func(fence ports.HostFence) bool { return fence.Generation == f.gen }
	f.d = &AgyDeps{
		Fence: func(_ context.Context, h string) (*ports.HostFence, error) {
			return &ports.HostFence{HostID: ports.HostID(h), Generation: f.gen}, nil
		},
		IsCurrent: func(_ context.Context, fence ports.HostFence) bool { return current(fence) },
		RunIfCurrent: func(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
			if !current(fence) {
				return false, nil
			}
			return true, fn(ctx)
		},
		IsLocal: func(ports.HostFence) bool { return f.local },
		Tools:   f.tools,
		Detect: func(_ context.Context, h string) error {
			f.detects++
			if len(f.detectErrs) > 0 {
				e := f.detectErrs[0]
				f.detectErrs = f.detectErrs[1:]
				return e
			}
			return nil
		},
		Home: func(context.Context, ports.HostFence) (string, error) { return "/Users/me", nil },
		Client: func(context.Context, ports.HostFence) (MarkedClient, error) {
			return MarkedClient{Herdr: f.h, Host: "m4p", Session: "agents-manager"}, nil
		},
		Label: func(context.Context, string) string { return AgyProbeLabel },
		Pane:  fakeClockPane(),
		LocalSh: func(string, time.Duration) (hosts.LocalRun, error) {
			return f.localRun, nil
		},
		Identities:         func(context.Context, string) []tools.Identity { return nil },
		KindDisabled:       func(context.Context, string) bool { return false },
		DisabledIdentities: func(context.Context, string) []string { return nil },
		Store:              f.store,
		SetLoggedInQuiet: func(_ context.Context, h string, _ ports.HostFence, li bool) bool {
			ht := f.tools[h]
			t := ht.Tools["agy"]
			if t.LoggedIn != nil && *t.LoggedIn == li {
				return false
			}
			v := li
			t.LoggedIn = &v
			ht.Tools["agy"] = t
			return true
		},
		RecordIdentityLogin: func(_ context.Context, _, name string, _ ports.HostFence, _ bool) bool {
			f.idLogins = append(f.idLogins, name)
			return true
		},
		EmitHostChanged: func(context.Context, ports.HostFence) { f.emitted++ },
		TokenPresent:    func(context.Context, ports.HostFence) *bool { return f.token },
		Recheck:         func(context.Context, string, string) {},
		Errors:          NewAgyProbeErrors(),
		Backoff:         NewFencedCooldowns(nil),
		AuthDenied:      NewFencedCooldowns(nil),
		Locks:           NewHostProbeLocks(),
		Sleep:           func(context.Context, time.Duration) error { return nil },
		Now:             func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) },
	}
	return f
}

func (f *agyFixture) flag() *bool { return f.tools["m4p"].Tools["agy"].LoggedIn }

func TestARemoteAgyProbeRunsInAPaneAndStoresBothGeminiWindows(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = agyScreen(agyUsageJSON, 0)
	ok, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	q, has := f.store.Get("m4p/agy")
	if !has || q.FiveHour == nil || q.SevenDay == nil {
		t.Fatal(q)
	}
	if _, local := f.store.Get("agy"); local {
		t.Fatal("遠端的讀數不能落在本機那格")
	}
	if len(f.h.creates) != 1 || f.h.creates[0]["cwd"] != "/Users/me" || len(f.h.labels()) != 0 {
		t.Fatal(f.h.creates, f.h.labels())
	}
	if f.flag() == nil || !*f.flag() {
		t.Fatal("flag stays logged in")
	}
	if _, has := f.d.Errors.Get("m4p"); has {
		t.Fatal("no error")
	}
}

func TestAuthenticationRequiredInTheAgyPaneMarksLoggedOutAtOnce(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = AgyPaneBegin + "\nAuthentication required. Please visit the URL to log in\nhttps://accounts.example/x\n"
	_, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Fatal(err)
	}
	if f.flag() == nil || *f.flag() || f.emitted != 1 || len(f.h.labels()) != 0 {
		t.Fatal(f.flag(), f.emitted, f.h.labels())
	}
	if _, has := f.d.Errors.Get("m4p"); has {
		t.Fatal("未登入由旗標表達，不另記額度錯誤")
	}
	yesTok := true
	f.token = &yesTok
	before := len(f.h.creates)
	f.d.LoginWatchOnce(context.Background(), "m4p")
	if len(f.h.creates) != before {
		t.Fatal("登入偵測冷卻期內不再開 pane")
	}
}

func TestAnAgyProbeThatTimesOutKeepsLoggedInAndReportsWhyUntilItRecovers(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = AgyPaneBegin + "\n"
	_, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err == nil || !strings.Contains(err.Error(), "did not finish") || f.flag() == nil || !*f.flag() {
		t.Fatal(err)
	}
	e, has := f.d.Errors.Get("m4p")
	if !has || e.Reason != "timeout" || !strings.Contains(e.Message, "m4p") || e.At == "" || f.emitted != 1 {
		t.Fatal(e, f.emitted)
	}
	f.h.screen = agyScreen(agyUsageJSON, 0)
	if ok, err := f.d.RefreshAgy(context.Background(), "m4p"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, has := f.d.Errors.Get("m4p"); has || f.emitted != 2 {
		t.Fatal("成功後清掉並推出去", f.emitted)
	}
}

func TestAnUnreadableOrFailingAgyNamesItsReason(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = agyScreen(`{"status":"SUCCESS"}`, 0)
	_, _ = f.d.RefreshAgy(context.Background(), "m4p")
	if e, _ := f.d.Errors.Get("m4p"); e.Reason != "unreadable" {
		t.Fatal(e)
	}
	f.h.screen = AgyPaneBegin + "\nagy: command not found\n" + AgyPaneDone + "127\n"
	_, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err == nil || !strings.Contains(err.Error(), "exited with 127") {
		t.Fatal(err)
	}
	if e, _ := f.d.Errors.Get("m4p"); e.Reason != "exit" || f.flag() == nil || !*f.flag() {
		t.Fatal(e)
	}
}

func TestAgyBackoffIsBoundToTheHostGeneration(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	ctx := context.Background()
	a := ports.HostFence{HostID: "m4p", Generation: 1}
	f.gen = 2
	b := ports.HostFence{HostID: "m4p", Generation: 2}
	f.d.noteFailure(ctx, "m4p", a)
	if f.d.Backoff.Active("m4p/agy", b) {
		t.Fatal("A 的世代已經不是權威，不寫冷卻")
	}
	f.h.screen = AgyPaneBegin + "\n"
	if _, err := f.d.RefreshIfDue(ctx, "m4p"); err == nil {
		t.Fatal("B 沒有被冷卻：有去探測")
	}
	if !f.d.Backoff.Active("m4p/agy", b) {
		t.Fatal("真正的失敗記冷卻")
	}
	f.d.clearBackoff(ctx, "m4p", a)
	if !f.d.Backoff.Active("m4p/agy", b) {
		t.Fatal("A 的清除不動 B 的冷卻")
	}
	creates := len(f.h.creates)
	if got, err := f.d.RefreshIfDue(ctx, "m4p"); got != nil || err != nil || len(f.h.creates) != creates {
		t.Fatal("冷卻中：這一輪跳過")
	}
	f.gen = 3
	if f.d.Backoff.Active("m4p/agy", ports.HostFence{HostID: "m4p", Generation: 3}) {
		t.Fatal("舊世代的冷卻不屬於重連後的新世代")
	}
}

func TestASupersededAgyDetectionRetriesBrieflyThenReusesOrGivesUpWithoutBackoff(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	delete(f.tools, "m4p")
	path := "/Users/me/.local/bin/agy"
	calls := 0
	f.d.Detect = func(context.Context, string) error {
		calls++
		if calls == 3 {
			f.tools["m4p"] = tools.HostTools{Tools: map[string]tools.ToolInfo{"agy": {Installed: true, Path: &path, LoggedIn: &yes}}}
		}
		return tools.ErrSuperseded
	}
	f.h.screen = agyScreen(agyUsageJSON, 0)
	if ok, err := f.d.RefreshAgy(context.Background(), "m4p"); !ok || err != nil || calls != 3 {
		t.Fatal("並行偵測發布後應沿用快取", ok, err, calls)
	}
	delete(f.tools, "m4p")
	calls = -100
	_, fail := f.d.refreshWithFence(context.Background(), "m4p", ports.HostFence{HostID: "m4p", Generation: f.gen})
	if fail == nil || !fail.Superseded || AgyStartsBackoff(fail.Superseded) {
		t.Fatal("換代不是失敗，不冷卻", fail)
	}
}

func TestAgyIdentityProbesUseTheirOwnHomeAndAuthRequiredSkipsTheCooldown(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	no := false
	f.tools["m4p"].Identities["ag3"] = tools.IdentityInfo{Name: "ag3", Kind: "agy", LoggedIn: &no}
	f.store.set["m4p/agy:ag3"] = qm.Quota{}
	f.d.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{
			{Name: "ag0", Kind: "agy", Env: map[string]string{}},
			{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "~/agy-ag1"}},
			{Name: "ag3", Kind: "agy", Env: map[string]string{"HOME": "~/agy-ag3"}},
		}
	}
	f.h.screen = agyScreen(agyUsageJSON, 0)
	f.d.RefreshIdentities(context.Background(), "m4p")
	if _, ok := f.store.Get("m4p/agy:ag1"); !ok || len(f.h.creates) != 1 {
		t.Fatal("ag1 探一次，ag0 共用預設帳號不另探", f.h.creates)
	}
	if _, ok := f.store.Get("m4p/agy:ag3"); ok {
		t.Fatal("未登入的身份清掉舊讀數")
	}
	f.h.screen = AgyPaneBegin + "\nAuthentication required\n"
	f.d.RefreshIdentities(context.Background(), "m4p")
	if strings.Join(f.idLogins, ",") != "ag1" || f.d.Backoff.Active("m4p#agy:ag1", ports.HostFence{HostID: "m4p", Generation: 1}) {
		t.Fatal("明確未登入只翻旗標、不進冷卻", f.idLogins)
	}
	f.h.screen = AgyPaneBegin + "\n"
	f.d.RefreshIdentities(context.Background(), "m4p")
	if !f.d.Backoff.Active("m4p#agy:ag1", ports.HostFence{HostID: "m4p", Generation: 1}) {
		t.Fatal("其他失敗冷卻 15 分鐘")
	}
	n := len(f.h.creates)
	f.d.OnIdentityLoggedIn(context.Background(), "m4p", "ag1")
	if len(f.h.creates) != n+1 {
		t.Fatal("剛登入：清冷卻並立刻探")
	}
}

func TestALocalAgyHostUsesTheShellScriptNotAPane(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.local = true
	f.localRun = hosts.LocalRun{Stdout: []byte(agyUsageJSON)}
	if ok, err := f.d.RefreshAgy(context.Background(), "m4p"); !ok || err != nil || len(f.h.creates) != 0 {
		t.Fatal(ok, err)
	}
	delete(f.tools["m4p"].Tools, "agy")
	if ok, err := f.d.RefreshAgy(context.Background(), "m4p"); ok || err != nil {
		t.Fatal("沒裝 agy：Ok(false)，不報錯", ok, err)
	}
}

func TestTheAgyIdentityPollerRechecksOnlyOwnHomeAgyIdentities(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	var got []string
	f.d.Recheck = func(_ context.Context, _, name string) { got = append(got, name) }
	f.d.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "x"}}, {Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "y"}}, {Name: "ag0", Kind: "agy", Env: map[string]string{}}}
	}
	f.d.RecheckIdentities(context.Background(), []string{"m4p"})
	if strings.Join(got, ",") != "ag1" || AgyIdentityRecheck != 10*time.Minute || qm.AgyPoll != qm.CodexPanePoll {
		t.Fatal(got)
	}
}
