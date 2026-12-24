package quota

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type recordingPane struct {
	*fakeProbePane
	creates []map[string]any
}

func (c *recordingPane) WorkspaceCreate(ctx context.Context, cwd, label string, env map[string]string) (string, string, error) {
	c.creates = append(c.creates, map[string]any{"cwd": cwd, "label": label, "env": env})
	return c.fakeProbePane.WorkspaceCreate(ctx, cwd, label, env)
}

func TestAClaudeProbeSplitsTheFinishedScreenAndHandsBackTheScreenOnATimeout(t *testing.T) {
	ctx := context.Background()
	m, c := markedEnv()
	c.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\nTotal cost: $0\n" + qm.ClaudeUsageDone + "0\n"
	auth, usage, usageExit, timedOut, err := RunClaudeProbePane(ctx, m, c, "/tmp", "am-quota-claude-zz92la", nil, "true", 5*time.Second)
	if err != nil || timedOut != nil || usageExit != 0 || !strings.Contains(auth, "loggedIn") || !strings.Contains(usage, "Total cost") || len(c.labels()) != 0 {
		t.Fatalf("%q %q %d %v %v %v", auth, usage, usageExit, timedOut, err, c.labels())
	}
	m, c = markedEnv()
	c.screen = "$ "
	if _, _, _, timedOut, err := RunClaudeProbePane(ctx, m, c, "/tmp", "l", nil, "true", 800*time.Millisecond); err != nil || timedOut == nil || *timedOut != "$ " || len(c.labels()) != 0 {
		t.Fatalf("%v %v %v", timedOut, err, c.labels())
	}
}

func TestACommandThatAlreadyPrintedItsBeginMarkerIsNeverRetyped(t *testing.T) {
	m, c := markedEnv()
	c.screen = "$ true\n" + qm.ClaudeAuthBegin + "\n"
	_, _, _, timedOut, err := RunClaudeProbePane(context.Background(), m, c, "/tmp", "l", nil, "true", 30*time.Second)
	if err != nil || timedOut == nil {
		t.Fatal("still waiting for the done marker when the probe times out", timedOut, err)
	}
	if c.calls["pane.send_text"] != 1 || c.calls["pane.send_keys"] != 1 {
		t.Fatalf("the command is running; typing it again would run it twice: %v", c.calls)
	}
	if len(c.labels()) != 0 {
		t.Fatal(c.labels())
	}
}

func TestADisabledIdentityIsOnlySkippedWhileNothingIsRunningOnIt(t *testing.T) {
	off := []string{"cc2"}
	idle := map[string]struct{}{}
	busy := map[string]struct{}{"cc2": {}}
	if !SkipDisabled(off, idle, "cc2") || SkipDisabled(off, busy, "cc2") || SkipDisabled(off, idle, "cc1") || SkipDisabled(nil, idle, "cc2") {
		t.Fatal("skip_disabled")
	}
}

func TestTheDefaultAccountIsSkippedOnlyWhenEverythingOnItIsDisabledAndIdle(t *testing.T) {
	off := []string{"cc0"}
	idle := map[string]struct{}{}
	busy := map[string]struct{}{"cc0": {}}
	names := []string{"cc0"}
	if !SkipDisabledDefault(off, idle, names, false) {
		t.Fatal("all disabled and idle")
	}
	if SkipDisabledDefault(off, busy, names, false) || SkipDisabledDefault(off, idle, names, true) || SkipDisabledDefault(nil, idle, names, false) || SkipDisabledDefault(off, idle, nil, false) || SkipDisabledDefault(off, idle, []string{"cc0", "main"}, false) {
		t.Fatal("skip_disabled_default")
	}
}

func ident(name string, env map[string]string) tools.Identity {
	if env == nil {
		env = map[string]string{}
	}
	return tools.Identity{Name: name, Kind: "claude", Env: env}
}

func targetKeys(ts []ClaudeTarget) string {
	var k []string
	for _, t := range ts {
		k = append(k, t.Key)
	}
	return strings.Join(k, ",")
}

func TestTheDefaultAccountTargetBacksOffLikeAnyOther(t *testing.T) {
	in := ClaudePlanInput{
		Host:           "local",
		Home:           "/home/me",
		Identities:     []tools.Identity{ident("cc0", nil), ident("cc1", map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"})},
		Live:           map[string]struct{}{"cc0": {}, "cc1": {}},
		StatuslineKeys: map[string]struct{}{"claude": {}, "claude:cc1": {}},
	}
	never := func(string, bool, bool) bool { return false }
	if got := targetKeys(PlanClaudeTargets(in, never)); got != "claude,claude:cc1" {
		t.Fatal(got)
	}
	if got := targetKeys(PlanClaudeTargets(in, func(k string, _, _ bool) bool { return k == "claude" })); got != "claude:cc1" {
		t.Fatal("預設帳號剛失敗：這一輪不開 pane", got)
	}
	bare := PlanClaudeTargets(in, never)[0]
	if strings.Join(bare.Names, ",") != "cc0" || !bare.Evidence.HasLiveRun || !bare.Evidence.ReportedStatusline {
		t.Fatalf("%+v", bare)
	}
	if PlanClaudeTargets(in, never)[1].Env["CLAUDE_CONFIG_DIR"] != "/home/me/.claude-cc1" {
		t.Fatal("env expands HOME")
	}
}

func TestAnIdentityWithEnvButNoConfigDirIsAskedAboutItsLoginWithItsOwnEnv(t *testing.T) {
	in := ClaudePlanInput{Host: "local", Home: "/h", Identities: []tools.Identity{ident("cc0", nil), ident("api", map[string]string{"ANTHROPIC_API_KEY": "sk-test"})}}
	ts := PlanClaudeTargets(in, func(string, bool, bool) bool { return false })
	if len(ts) != 2 || ts[0].Key != "claude" || strings.Join(ts[0].Names, ",") != "cc0" || ts[0].LoginOnly {
		t.Fatalf("%+v", ts)
	}
	if ts[1].Key != "claude:api" || !ts[1].LoginOnly || ts[1].Env["ANTHROPIC_API_KEY"] != "sk-test" {
		t.Fatalf("%+v", ts[1])
	}
	cmd := ClaudeProbeCommand("/bin/claude", ts[1].Env, false)
	if !strings.Contains(cmd, "auth status --json") || strings.Contains(cmd, "/usage") {
		t.Fatal(cmd)
	}
}

func TestAForcedProbeTargetsWhereThatAccountsQuotaIsStored(t *testing.T) {
	in := ClaudePlanInput{Host: "local", Home: "/h", UnnamedRunning: true, Identities: []tools.Identity{
		ident("cc0", nil), ident("cc1", map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"}), ident("api", map[string]string{"ANTHROPIC_API_KEY": "sk-test"}),
	}}
	pick := func(account *string) string {
		t, ok := ForcedClaudeTarget(PlanClaudeTargets(in, func(string, bool, bool) bool { return false }), account)
		if !ok {
			return "none"
		}
		return fmt.Sprintf("%s/%v/%d", t.Key, t.LoginOnly, len(t.Env))
	}
	s := func(v string) *string { return &v }
	for _, c := range []struct {
		acc  *string
		want string
	}{{nil, "claude/false/0"}, {s("cc0"), "claude/false/0"}, {s("cc1"), "claude:cc1/false/1"}, {s("api"), "claude/false/0"}, {s("cc9"), "none"}} {
		if got := pick(c.acc); got != c.want {
			t.Errorf("%v: %s want %s", c.acc, got, c.want)
		}
	}
}

func TestTheProbeCommandCarriesTheIdentityEnvAndSkipsMCPStartupWait(t *testing.T) {
	cmd := ClaudeProbeCommand("/opt/homebrew/bin/claude", map[string]string{"CLAUDE_CONFIG_DIR": "/home/u/.claude-cc1", "bad name": "x"}, true)
	for _, want := range []string{"CLAUDE_CONFIG_DIR='/home/u/.claude-cc1'", "auth status --json", "-p '/usage'"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("%s missing: %s", want, cmd)
		}
	}
	if strings.Contains(cmd, "bad name") || strings.Contains(cmd, qm.ClaudeAuthBegin) || strings.Contains(cmd, qm.ClaudeAuthEnd) || strings.Contains(cmd, qm.ClaudeUsageDone) {
		t.Fatal(cmd)
	}
	if n := strings.Count(ClaudeProbeCommand("/bin/claude", nil, true), "CLAUDE_CODE_MCP_STARTUP_WAIT_MS=0"); n != 3 {
		t.Fatal(n)
	}
	if n := strings.Count(ClaudeProbeCommand("/bin/claude", nil, false), "CLAUDE_CODE_MCP_STARTUP_WAIT_MS=0"); n != 1 {
		t.Fatal(n)
	}
	if n := strings.Count(ClaudeProbeCommand("/bin/claude", nil, true), "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1"); n != 3 {
		t.Fatal(n)
	}
	if n := strings.Count(ClaudeProbeCommand("/bin/claude", nil, false), "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1"); n != 1 {
		t.Fatal(n)
	}
	want := `printf '\nAM_AUTH_%s\n' BEGIN; CLAUDE_CODE_MCP_STARTUP_WAIT_MS=0 CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1 CLAUDE_CODE_RESTORE_CONFIG_FROM_BACKUP=1 '/bin/claude' auth status --json </dev/null 2>&1; printf '\nAM_AUTH_%s\n' END; rc=0; printf '\nAM_USAGE_%s=%s\n' DONE "$rc"`
	if got := ClaudeProbeCommand("/bin/claude", nil, false); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestTheEchoedCommandDoesNotLookLikeTheMarkers(t *testing.T) {
	cmd := ClaudeProbeCommand("/bin/claude", nil, true)
	screen := "u@host ~ % " + cmd + "\n\n" + qm.ClaudeAuthBegin + "\n{\"loggedIn\":true,\"email\":\"a@b.c\"}\n\n" + qm.ClaudeAuthEnd + "\nCurrent week (Fable): 23% used\n" + qm.ClaudeUsageDone + "0\n"
	auth, usage, ok := qm.SplitClaudeProbeOutput(screen)
	if !ok || !strings.Contains(auth, `"loggedIn":true`) || !strings.Contains(usage, "Current week (Fable)") || strings.Contains(usage, "loggedIn") {
		t.Fatalf("%q %q", auth, usage)
	}
	if _, email, _ := tools.ReadLoginAnswer("claude", auth); email == nil || *email != "a@b.c" {
		t.Fatal(email)
	}
}

func TestClaudeProbeBackoffAndUsageBookkeeping(t *testing.T) {
	t0 := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	now := t0
	s := NewClaudeProbeState(func() time.Time { return now })
	if !ShouldProbeIdentity(ProbeEvidence{CLISaysLoggedOut: true, HasLiveRun: true}) || !ShouldProbeIdentity(ProbeEvidence{CLISaysLoggedOut: true, ReportedStatusline: true}) || !ShouldProbeIdentity(ProbeEvidence{CLISaysLoggedOut: true}) || ShouldProbeIdentity(ProbeEvidence{CoolingDown: true}) {
		t.Fatal("should_probe_identity")
	}
	s.Park("test/claude:a", true)
	if !s.CoolingDownAt("test/claude:a", false, false, t0.Add(10*time.Minute)) || s.CoolingDownAt("test/claude:a", false, true, t0.Add(10*time.Minute)) {
		t.Fatal("沒證據等滿 30 分鐘；失敗後開始有 bot 在用就不用等滿 30 分鐘")
	}
	s.Park("test/claude:b", false)
	if !s.CoolingDownAt("test/claude:b", true, true, t0.Add(59*time.Second)) || s.CoolingDownAt("test/claude:b", true, true, t0.Add(time.Minute)) {
		t.Fatal("first failure retries after 1 minute, not 5")
	}
	s.Park("k", false)
	s.Unpark("k")
	if s.CoolingDown("k", false, false) {
		t.Fatal("unpark")
	}
	if SkipUsageProbe(true, false) || !SkipUsageProbe(true, true) || SkipUsageProbe(false, true) {
		t.Fatal("skip_usage_probe")
	}
	if s.UsageFresh("u") {
		t.Fatal("never asked")
	}
	s.MarkUsageSeen("u")
	if !s.UsageFresh("u") || s.UsageFreshAt("u", now.Add(ClaudeUsageRefresh)) {
		t.Fatal("usage_fresh")
	}
	s.Park("h-1/claude", true)
	s.UnparkIdentity("h-1", "cc0", true)
	if s.CoolingDown("h-1/claude", false, false) {
		t.Fatal("共用預設帳號的身份重驗成功要收掉裸 key 的退避")
	}
}

func TestForgettingAHostDropsOnlyItsBackoffAndUsageSeen(t *testing.T) {
	s := NewClaudeProbeState(nil)
	s.Park("mac-builder-x/claude:cc1", true)
	s.MarkUsageSeen("mac-builder-x/claude")
	s.Park("other/claude", false)
	s.MarkUsageSeen("other/claude")
	s.Park("claude:cc-l", false)
	s.ForgetHost("mac-builder-x")
	if s.CoolingDown("mac-builder-x/claude:cc1", false, false) || s.UsageFresh("mac-builder-x/claude") {
		t.Fatal("那台的要清掉")
	}
	if !s.CoolingDown("other/claude", false, false) || !s.UsageFresh("other/claude") || !s.CoolingDown("claude:cc-l", false, false) {
		t.Fatal("別台與本機不動")
	}
	s.Park("mac-builder-x/claude:cc1", true)
	s.ForgetHost("ma")
	if !s.CoolingDown("mac-builder-x/claude:cc1", false, false) {
		t.Fatal("前綴相同但不是同一台不能誤清")
	}
	s.ForgetHost(qm.LocalHost)
	if s.CoolingDown("claude:cc-l", false, false) || !s.CoolingDown("mac-builder-x/claude:cc1", false, false) {
		t.Fatal("local forget")
	}
}

func TestLoginExpiryDecision(t *testing.T) {
	if set, _ := LoginExpiryDecision(nil, "{}"); set {
		t.Fatal("no answer keeps")
	}
	no := false
	if set, v := LoginExpiryDecision(&no, "{}"); !set || v != nil {
		t.Fatal("logged out clears")
	}
}

type fakeClaudeStore struct {
	mu   sync.Mutex
	set  map[string]qm.Quota
	keys map[string]struct{}
}

func (s *fakeClaudeStore) SetFenced(host, base string, q qm.Quota, _ *qm.Fence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set[qm.QuotaKey(host, base)] = q
	return nil
}

func (s *fakeClaudeStore) Get(k string) (qm.Quota, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.set[k]
	return q, ok
}

func (s *fakeClaudeStore) KeysWithSource(string) map[string]struct{} { return s.keys }

type claudeFixture struct {
	d       *ClaudeDeps
	h       *recordingPane
	store   *fakeClaudeStore
	records []string
	emitted int
	refresh int
	homeErr error
	current bool
}

func newClaudeFixture(t *testing.T) *claudeFixture {
	t.Helper()
	pane, probe := markedEnv()
	f := &claudeFixture{h: &recordingPane{fakeProbePane: probe}, store: &fakeClaudeStore{set: map[string]qm.Quota{}}, current: true}
	path := "/usr/bin/claude"
	yes := true
	ht := tools.HostTools{
		Tools:      map[string]tools.ToolInfo{"claude": {Installed: true, Path: &path, LoggedIn: &yes}},
		Identities: map[string]tools.IdentityInfo{"cc1": {Name: "cc1", Kind: "claude", LoggedIn: &yes}},
	}
	f.d = &ClaudeDeps{
		Fence: func(_ context.Context, h string) (*ports.HostFence, error) {
			if h == "nowhere" {
				return nil, nil
			}
			return &ports.HostFence{HostID: ports.HostID(h), Generation: 3}, nil
		},
		IsCurrent: func(context.Context, ports.HostFence) bool { return f.current },
		Home: func(context.Context, ports.HostFence) (string, error) {
			if f.homeErr != nil {
				return "", f.homeErr
			}
			return "/home/remote", nil
		},
		Cwd:    func(_, home string) string { return home },
		Tools:  toolsMap{"m4p": ht},
		Detect: func(context.Context, string) error { t.Error("already detected"); return nil },
		Identities: func(context.Context, string) []tools.Identity {
			return []tools.Identity{ident("cc1", map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1"})}
		},
		Live:           func(context.Context, string) map[string]struct{} { return nil },
		Disabled:       func(context.Context, string) []string { return nil },
		UnnamedRunning: func(context.Context, string) bool { return false },
		Client:         func(context.Context, ports.HostFence) (ProbePane, error) { return f.h, nil },
		Label:          func(_ context.Context, _ string, a *string) string { return ClaudeProbeLabel(a) },
		Pane:           pane,
		Store:          f.store,
		Record: func(_ context.Context, _, name string, o ClaudeProbeOutcome, _ ports.HostFence) bool {
			f.records = append(f.records, name)
			return true
		},
		EmitHostChanged: func(context.Context, ports.HostFence) { f.emitted++ },
		RefreshOnProbe:  func(context.Context, string) { f.refresh++ },
		RefreshIfDue:    func(context.Context, string) {},
		Locks:           NewHostProbeLocks(),
		State:           NewClaudeProbeState(nil),
		Now:             func() time.Time { return time.Date(2026, 9, 7, 4, 0, 0, 0, time.UTC) },
	}
	return f
}

const remoteUsage = `{"usage_report":{"rate_limits":{"limits":[{"kind":"session","percent":30,"resets_at":"2026-09-15T23:50:00Z"},{"kind":"weekly_all","percent":66,"resets_at":"2026-09-21T04:00:00Z"}]}}}`

func TestARefreshProbesWritesTheQuotaAndRecordsTheIdentity(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true,\"email\":\"remote@example.test\",\"subscriptionType\":\"max\"}\n" + qm.ClaudeAuthEnd + "\n" + remoteUsage + "\n" + qm.ClaudeUsageDone + "0\n"
	ok, err := f.d.RefreshClaude(context.Background(), "m4p")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	q, got := f.store.Get("m4p/claude:cc1")
	if !got || q.FiveHour.UsedPct != 30 || q.Plan == nil || *q.Plan != "Max" || *q.Account != "cc1" {
		t.Fatalf("%+v", q)
	}
	if len(f.h.creates) != 2 || f.h.creates[0]["label"] != "am-quota-claude" || f.h.creates[1]["cwd"] != "/home/remote" || f.h.creates[1]["env"].(map[string]string)["CLAUDE_CONFIG_DIR"] != "/home/remote/.claude-cc1" || f.h.creates[1]["label"] != "am-quota-claude-cc1" {
		t.Fatalf("%+v", f.h.creates)
	}
	if strings.Join(f.records, ",") != "cc1" || f.emitted != 1 || f.refresh != 1 {
		t.Fatal(f.records, f.emitted, f.refresh)
	}
	if !f.d.State.UsageFresh("m4p/claude:cc1") {
		t.Fatal("mark usage seen")
	}
	if ok, err := f.d.RefreshClaude(context.Background(), "m4p"); err != nil || !ok || len(f.h.creates) != 2 {
		t.Fatal("十分鐘內問過就不開 pane", ok, err, len(f.h.creates))
	}
}

func TestANoPlanLinesProbeParksTheAccount(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":false}\n" + qm.ClaudeAuthEnd + "\nTotal cost: $0\n" + qm.ClaudeUsageDone + "0\n"
	if _, err := f.d.RefreshClaude(context.Background(), "m4p"); err != nil {
		t.Fatal(err)
	}
	if !f.d.State.CoolingDownAt("m4p/claude:cc1", false, false, time.Now().Add(10*time.Minute)) {
		t.Fatal("logged out parks 30 minutes")
	}
	if f.refresh != 0 {
		t.Fatal("no success")
	}
}

func TestAnUnreadableRemoteHomeSkipsTheClaudeProbeAndRecoversNextPoll(t *testing.T) {
	f := newClaudeFixture(t)
	f.homeErr = errors.New("injected remote HOME read failure")
	if _, err := f.d.RefreshClaude(context.Background(), "m4p"); err == nil || !strings.Contains(err.Error(), "HOME") {
		t.Fatal(err)
	}
	if _, _, err := f.d.ForceProbe(context.Background(), "m4p", nil); err == nil || !strings.Contains(err.Error(), "HOME") {
		t.Fatal(err)
	}
	if len(f.h.creates) != 0 || f.d.State.CoolingDown("m4p/claude:cc1", false, false) || len(f.records) != 0 {
		t.Fatal("nothing launched or parked")
	}
	f.homeErr = nil
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\n" + remoteUsage + "\n" + qm.ClaudeUsageDone + "0\n"
	if ok, err := f.d.RefreshClaude(context.Background(), "m4p"); err != nil || !ok || len(f.h.creates) == 0 {
		t.Fatal(ok, err)
	}
}

func TestASupersededHostDiscardsTheClaudeProbeResult(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\n" + remoteUsage + "\n" + qm.ClaudeUsageDone + "0\n"
	fence := ports.HostFence{HostID: "m4p", Generation: 3}
	calls := 0
	f.d.IsCurrent = func(context.Context, ports.HostFence) bool {
		calls++
		return calls < 4
	}
	if _, err := f.d.RefreshAccount(context.Background(), "m4p", "/home/remote", "claude:cc1", nil, nil, true, fence); err == nil || !strings.Contains(err.Error(), "stale result discarded") {
		t.Fatal(err)
	}
	if _, ok := f.store.Get("m4p/claude:cc1"); ok {
		t.Fatal("no write after supersede")
	}
}

func TestAForcedProbeOfAnUnknownAccountOpensNothing(t *testing.T) {
	f := newClaudeFixture(t)
	s := "cc9"
	if _, _, err := f.d.ForceProbe(context.Background(), "m4p", &s); !errors.Is(err, ErrClaudeUnknownAccount) || len(f.h.creates) != 0 {
		t.Fatal(err)
	}
	if _, _, err := f.d.ForceProbe(context.Background(), "nowhere", nil); err == nil || err.Error() != "unknown host `nowhere`" {
		t.Fatal(err)
	}
}

func TestAForcedProbeWithoutPlanLinesReportsTheLoginAnswer(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\nTotal cost: $0\n" + qm.ClaudeUsageDone + "0\n"
	s := "cc1"
	if _, _, err := f.d.ForceProbe(context.Background(), "m4p", &s); err == nil || err.Error() != "claude `/usage` reported no plan lines (logged_in = Some(true))" {
		t.Fatal(err)
	}
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\n" + remoteUsage + "\n" + qm.ClaudeUsageDone + "0\n"
	key, q, err := f.d.ForceProbe(context.Background(), "m4p", &s)
	if err != nil || key != "m4p/claude:cc1" || q.SevenDay.UsedPct != 66 || f.refresh != 1 {
		t.Fatal(key, q, err)
	}
}

type fakeRules struct {
	set   int
	swept int
}

func (r *fakeRules) SetClaudeQuotaRules([]string, map[string]string) bool { r.set++; return true }
func (r *fakeRules) SweepNoFiveHour() []string                            { r.swept++; return nil }

func TestEachClaudePollSyncsTheNoFiveHourRulesFirst(t *testing.T) {
	f := newClaudeFixture(t)
	r := &fakeRules{}
	f.d.Rules = r
	f.d.QuotaCfg = func(context.Context) config.QuotaCfg { return config.QuotaCfg{} }
	due := 0
	f.d.RefreshIfDue = func(context.Context, string) { due++ }
	f.d.PollOnce(context.Background(), nil)
	if r.set != 1 || r.swept != 1 || due != 0 {
		t.Fatal(r, due)
	}
}

func TestUnnamedClaudeRunningSQL(t *testing.T) {
	t.Parallel()
	want := `SELECT COUNT(*) FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
          WHERE r.state IN ('starting','running','stopping') AND p.host = ? AND b.deleted_at IS NULL
            AND b.kind = 'claude'
            AND TRIM(COALESCE(CASE WHEN r.runtime_identity IS NULL THEN b.identity ELSE r.runtime_identity END, '')) = ''`
	if sqlUnnamedClaudeRunning != want {
		t.Fatalf("sqlUnnamedClaudeRunning drifted:\n%s", sqlUnnamedClaudeRunning)
	}
}

func TestAClaudeProbeExitingOneIsAFailureWithItsReasonNotAQuotareading(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\n" +
		`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"/usage could not build its prompt: its shell command failed"}` + "\n" +
		"Error: /usage could not build its prompt: its shell command failed\n" +
		qm.ClaudeUsageDone + "1\n"
	if _, err := f.d.RefreshClaude(context.Background(), "m4p"); err != nil {
		t.Fatal(err)
	}
	if _, got := f.store.Get("m4p/claude:cc1"); got {
		t.Fatal("an exit-1 probe stored a quota reading")
	}
	if f.refresh != 0 {
		t.Fatal("an exit-1 probe refreshed the quota")
	}
	if !f.d.State.CoolingDown("m4p/claude:cc1", false, false) {
		t.Fatal("an exit-1 probe did not park the account")
	}
	if strings.Join(f.records, ",") != "cc1" {
		t.Fatal("login state from the same probe was not recorded:", f.records)
	}
	s := "cc1"
	if _, _, err := f.d.ForceProbe(context.Background(), "m4p", &s); err == nil || !strings.Contains(err.Error(), "could not build its prompt") {
		t.Fatalf("forced probe did not surface the failure reason: %v", err)
	}
}
