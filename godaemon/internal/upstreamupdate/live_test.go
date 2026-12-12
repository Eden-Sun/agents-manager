package upstreamupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func bp(b bool) *bool { return &b }

type defaultLogin struct {
	kind     string
	loggedIn *bool
}

type identityLogin struct {
	name, kind string
	loggedIn   *bool
}

func hostTools(defaults []defaultLogin, idents []identityLogin) *tools.HostTools {
	ht := &tools.HostTools{Tools: map[string]tools.ToolInfo{}, Identities: map[string]tools.IdentityInfo{}}
	for _, d := range defaults {
		ht.Tools[d.kind] = tools.ToolInfo{Installed: true, LoggedIn: d.loggedIn}
	}
	for _, i := range idents {
		info := tools.UnknownIdentity(i.name, i.kind, "config", nil)
		info.LoggedIn = i.loggedIn
		ht.Identities[i.name] = info
	}
	return ht
}

func TestAKindIsIdleOnlyWhenDefaultIsLoggedOutNoIdentityIsLiveAndNothingRuns(t *testing.T) {
	t.Parallel()
	grokOut := []defaultLogin{{"grok", bp(false)}}
	cases := []struct {
		ht      *tools.HostTools
		kind    string
		running int64
		want    bool
		why     string
	}{
		{nil, "grok", 0, true, "還沒讀到工具清單＝在用"},
		{hostTools([]defaultLogin{{"grok", nil}}, nil), "grok", 0, true, "問不到＝在用"},
		{hostTools([]defaultLogin{{"grok", bp(true)}}, nil), "grok", 0, true, "已登入＝在用"},
		{hostTools(grokOut, nil), "grok", 0, false, "未登入、無身份、無 run＝沒在用"},
		{hostTools(grokOut, nil), "grok", 1, true, "有 run＝在用"},
		{hostTools(grokOut, []identityLogin{{"g2", "grok", nil}}), "grok", 0, true, "命名身份狀態不明＝在用"},
		{hostTools(grokOut, []identityLogin{{"g2", "grok", bp(false)}}), "grok", 0, false, "命名身份也未登入＝沒在用"},
		{hostTools([]defaultLogin{{"claude", bp(false)}}, []identityLogin{{"c2", "claude", bp(true)}}), "claude", 0, true, "預設未登入、別的身份還登入＝在用"},
		{hostTools(grokOut, []identityLogin{{"c2", "claude", bp(true)}}), "grok", 0, false, "別 kind 的身份不算"},
	}
	for _, c := range cases {
		if got := InUseFrom(c.ht, c.kind, c.running); got != c.want {
			t.Errorf("%s: got %v", c.why, got)
		}
	}
}

func TestTheOlderOfServerAndCLIIsTheInstalledVersion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cli    string
		server *string
		want   string
	}{
		{"herdr 0.9.3", sp("0.9.4"), "herdr 0.9.3"},
		{"herdr 0.9.4", sp("0.9.3"), "0.9.3"},
		{"herdr 0.9.4", sp("herdr 0.9.4"), "herdr 0.9.4"},
		{"herdr 0.9.4", nil, "herdr 0.9.4"},
		{"herdr 0.9.4", sp("garbage"), "herdr 0.9.4"},
	}
	for _, c := range cases {
		if got := OlderHerdrVersion(c.cli, c.server); got != c.want {
			t.Errorf("cli %q server %s: got %q, want %q", c.cli, val(c.server), got, c.want)
		}
	}
}

type liveEnv struct {
	mu       sync.Mutex
	tools    map[string]tools.HostTools
	disabled map[string]bool
	fetched  []string
	bodies   map[string]string
	live     Live
}

func newLiveEnv(t *testing.T, seed string) *liveEnv {
	store, _ := testdb.ShadowStore(t, seed)
	e := &liveEnv{tools: map[string]tools.HostTools{}, disabled: map[string]bool{}, bodies: map[string]string{}}
	e.live = Live{
		Store: store,
		Fetch: func(_ context.Context, url, what string) (string, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.fetched = append(e.fetched, what+" "+url)
			body, ok := e.bodies[url]
			if !ok {
				return "", errors.New(what + " 回 HTTP 503")
			}
			return body, nil
		},
		CodexChangelog: func(context.Context) (string, error) { return "## 0.157.0\n\n- x\n\n## 0.156.1\n\n- y\n", nil },
		AgyLatest:      func(context.Context) (string, error) { return "", errors.New("503") },
		HostNames:      func(context.Context) []string { return []string{"local", "far"} },
		KindDisabled: func(_ context.Context, host, kind string) bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.disabled[host+":"+kind]
		},
		Tools: func(host string) (tools.HostTools, bool) {
			e.mu.Lock()
			defer e.mu.Unlock()
			ht, ok := e.tools[host]
			return ht, ok
		},
		InstalledVersion: func(_ context.Context, host, kind string) (string, error) {
			return kind + "-cli 1.2.3 on " + host, nil
		},
		HerdrServerVersion: func(_ context.Context, host string) (string, bool) {
			return "0.9.2", host == "local"
		},
	}
	return e
}

func TestDisabledKindIsExcludedFromUpstreamHosts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newLiveEnv(t, "")
	e.tools["local"] = tools.HostTools{
		Tools:    map[string]tools.ToolInfo{"grok": {Installed: true, Path: sp("/usr/bin/grok"), Version: sp("1.0.77"), LoggedIn: bp(true)}},
		HerdrCLI: sp("herdr 0.9.3"),
	}
	local := []string{"local"}
	if got := e.live.Hosts(ctx, "grok"); !reflect.DeepEqual(got, local) {
		t.Fatalf("預設應含 local: %v", got)
	}
	if got := e.live.Hosts(ctx, "herdr"); !reflect.DeepEqual(got, local) {
		t.Fatalf("herdr 應含 local: %v", got)
	}
	if got := e.live.Hosts(ctx, "codex"); len(got) != 0 {
		t.Fatalf("a kind that is not installed lists no host: %v", got)
	}
	e.disabled["local:grok"], e.disabled["local:herdr"] = true, true
	if got := e.live.Hosts(ctx, "grok"); len(got) != 0 {
		t.Fatalf("停用後不應含 local: %v", got)
	}
	if got := e.live.Hosts(ctx, "herdr"); !reflect.DeepEqual(got, local) {
		t.Fatalf("herdr 不受影響: %v", got)
	}
	e.disabled["local:grok"] = false
	if got := e.live.Hosts(ctx, "grok"); !reflect.DeepEqual(got, local) {
		t.Fatalf("啟用後重新含 local: %v", got)
	}
}

func TestCachedLiveSourcesUsesWatchUpstreamWithoutNetwork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newLiveEnv(t, "")
	w := &Watch{}
	w.RememberUpstream("grok", "1.0.88")
	src := CachedLive{Live: e.live, Watch: w}
	if v, err := src.Upstream(ctx, "grok"); err != nil || v != "1.0.88" {
		t.Fatalf("%q, %v", v, err)
	}
	w.SetSnapshot(BuildStatus("codex", Ok("0.99.0"), nil, nil))
	if v, err := src.Upstream(ctx, "codex"); err != nil || v != "0.99.0" {
		t.Fatalf("%q, %v", v, err)
	}
	if _, err := src.Upstream(ctx, "claude"); err == nil || err.Error() != "claude 尚未快取上游版本" {
		t.Fatalf("%v", err)
	}
	if len(e.fetched) != 0 {
		t.Fatalf("the cached source must not reach the network: %v", e.fetched)
	}
}

func TestLiveUpstreamReadsEachKindFromItsOwnSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newLiveEnv(t, "")
	e.bodies[NpmClaudeLatest] = `{"version":"2.1.283"}`
	e.bodies[GrokStableURL] = "1.0.47\n"
	e.bodies[HerdrReleasesAPI] = `[{"tag_name":"v0.9.3","prerelease":false,"draft":false,"body":"x"}]`
	e.bodies[muse.ChannelURL] = `{"version":"1.4.28-R1"}`
	for kind, want := range map[string]string{"claude": "2.1.283", "grok": "1.0.47", "herdr": "0.9.3", "codex": "0.157.0", "muse": "1.4.28"} {
		if v, err := e.live.Upstream(ctx, kind); err != nil || v != want {
			t.Errorf("%s: %q, %v", kind, v, err)
		}
	}
	want := []string{"claude 上游版本 " + NpmClaudeLatest, "grok 上游版本 " + GrokStableURL, "herdr 上游版本 " + HerdrReleasesAPI, "muse 上游版本 " + muse.ChannelURL}
	got := append([]string{}, e.fetched...)
	if len(got) != 4 {
		t.Fatalf("codex goes through the changelog, the rest through one fetch each: %v", got)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Errorf("missing fetch %s in %v", w, got)
		}
	}
	if _, err := e.live.Upstream(ctx, "agy"); err == nil || err.Error() != "讀不到官方 manifest：503" {
		t.Fatalf("%v", err)
	}
	if _, err := e.live.FetchLatest(ctx, "nope"); err == nil || err.Error() != "nope 沒有上游版本來源" {
		t.Fatalf("%v", err)
	}
	delete(e.bodies, GrokStableURL)
	if _, err := e.live.Upstream(ctx, "grok"); err == nil {
		t.Fatal("a failed fetch must fail the upstream")
	}
}

func TestInstalledHerdrIsTheOlderOfCLIAndConnectedServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newLiveEnv(t, "")
	e.tools["local"] = tools.HostTools{HerdrCLI: sp("herdr 0.9.3")}
	e.tools["far"] = tools.HostTools{HerdrCLI: sp("herdr 0.9.3")}
	if v, err := e.live.Installed(ctx, "local", "herdr"); err != nil || v != "0.9.2" {
		t.Fatalf("the connected server is older: %q, %v", v, err)
	}
	if v, err := e.live.Installed(ctx, "far", "herdr"); err != nil || v != "herdr 0.9.3" {
		t.Fatalf("no server version means the CLI one: %q, %v", v, err)
	}
	if _, err := e.live.Installed(ctx, "nowhere", "herdr"); err == nil || err.Error() != "讀不到 `herdr --version`" {
		t.Fatalf("%v", err)
	}
	if v, err := e.live.Installed(ctx, "far", "codex"); err != nil || v != "codex-cli 1.2.3 on far" {
		t.Fatalf("%q, %v", v, err)
	}
}

const inUseSeed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/x','x','local','t');
`

func TestKindInUseCountsRunningRunsOfThatKindOnThatHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newLiveEnv(t, inUseSeed)
	e.tools["local"] = *hostTools([]defaultLogin{{"grok", bp(false)}}, nil)
	if e.live.InUse(ctx, "local", "grok") {
		t.Fatal("未登入、無 run＝沒在用")
	}
	err := e.live.Store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES ('b-grok-run', 'p1', 'grok-run', 'grok', '[]', 0, 1, 'tok', 'child', 't')"); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r-grok-run', 'b-grok-run', 'running', 'unknown', 't')")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !e.live.InUse(ctx, "local", "grok") {
		t.Fatal("有 run＝在用")
	}
	if e.live.InUse(ctx, "far", "grok") != true {
		t.Fatal("a host without tool data counts as in use")
	}
	if !e.live.InUse(ctx, "local", "codex") {
		t.Fatal("沒有工具資料的 kind＝在用")
	}
	if !e.live.InUse(ctx, "local", "herdr") {
		t.Fatal("herdr is always in use")
	}
}

func TestSourcesAndSQLMatchTheRustRunner(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../daemon/src/runners/upstream_update.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	joined := regexp.MustCompile(`\\\n\s*`).ReplaceAllString(src, "")
	if !strings.Contains(joined, `"`+sqlRunningCount+`"`) {
		t.Fatalf("running-count SQL drifted from Rust:\n%s", sqlRunningCount)
	}
	for _, want := range []string{
		`const ATTEMPTS_FILE: &str = "` + AttemptsFile + `";`,
		`"upstream update watcher", SWEEP, Duration::from_secs(60),`,
		`const PRELOGIN_KINDS: [&str; 5] = ["claude", "codex", "grok", "agy", "muse"];`,
		`"SELECT status, result FROM cli_updates WHERE id = ?"`,
		`"這台的安裝正在進行中"`, `"安裝紀錄不見了"`, `format!("讀安裝紀錄失敗：{e}")`,
		`"claude" | "codex" | "muse" => {`,
		`const PRELOGIN_TIMEOUT: Duration = Duration::from_secs(300);`,
		`let timeout = Duration::from_secs(300);`,
		`let wrapped = "exec 2>&1\ngrok update";`,
		`format!("{host} 的 {kind} 自動安裝失敗：{reason}")`,
		`"error_kind": "auto_update",`,
		`anyhow!("讀不到官方 manifest：{e}")`,
		`anyhow!("{kind} 沒有上游版本來源")`,
		`anyhow!("{kind} 尚未快取上游版本")`,
		"anyhow!(\"讀不到 `herdr --version`\")",
		`&format!("{kind} 上游版本")`,
		`format!("{kind} 沒有需要登入前更新的來源")`,
		`format!("這台的 {kind} 正在用，先登入、不更新")`,
		`"還沒有上游快照，直接登入"`, `"這台沒有安裝這個 CLI，直接登入"`, `"查不到上游最新版，直接登入"`, `"已是最新，直接登入"`,
		`"超過時限仍未完成，安裝可能還在背景跑"`, `format!("更新失敗：{m}")`, `format!("已更新到 {to}，開始登入")`,
		`"超過 300 秒逾時"`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Rust changed, update the Go side: %s", want)
		}
	}
	if FirstTick != 60*time.Second || PreloginTimeout != 300*time.Second || GrokTimeout != 300*time.Second {
		t.Fatal("a constant drifted from the Rust value")
	}
}

func TestAttemptsTrackingOnlyTriesOnceUntilNewTargetOrCleared(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := Attempts{FS: localfs.New(), Path: AttemptsPath(t.TempDir())}
	if filepath.Base(a.Path) != "auto-update-attempts.json" {
		t.Fatal(a.Path)
	}
	if a.Has(ctx, "local", "codex", "0.158.0") {
		t.Fatal("nothing attempted yet")
	}
	a.Record(ctx, "local", "codex", "0.158.0")
	if !a.Has(ctx, "local", "codex", "0.158.0") {
		t.Fatal("the attempt must be remembered")
	}
	for _, c := range [][3]string{{"local", "codex", "0.159.0"}, {"remote1", "codex", "0.158.0"}, {"local", "claude", "0.158.0"}} {
		if a.Has(ctx, c[0], c[1], c[2]) {
			t.Errorf("%v was never attempted", c)
		}
	}
	a.Clear(ctx, "local", "codex")
	if a.Has(ctx, "local", "codex", "0.158.0") {
		t.Fatal("a cleared attempt is forgotten")
	}
	a.Clear(ctx, "local", "codex")
}

func planState(p PreloginPlan) string {
	if p.Done == nil {
		return ""
	}
	return p.Done.State
}

func TestLoginUpdatesOnlyAnIdleBehindHostAndNeverBlocksOtherwise(t *testing.T) {
	t.Parallel()
	behindStatus := BuildStatus("grok", Ok("1.0.104"), []Disk{disk("h-a", "grok 1.0.92")}, nil)
	if got := planState(PlanPrelogin(true, true, &behindStatus, "h-a", "grok")); got != "in_use" {
		t.Fatal(got)
	}
	plan := PlanPrelogin(true, false, &behindStatus, "h-a", "grok")
	if !plan.Install || val(plan.From) != "1.0.92" || plan.Target != "1.0.104" {
		t.Fatalf("落後又沒在用應該要更新，實際：%+v", plan)
	}
	current := BuildStatus("grok", Ok("1.0.92"), []Disk{disk("h-a", "grok 1.0.92")}, nil)
	if got := planState(PlanPrelogin(true, false, &current, "h-a", "grok")); got != "current" {
		t.Fatal(got)
	}
	if got := planState(PlanPrelogin(true, false, nil, "h-a", "grok")); got != "current" {
		t.Fatalf("沒快照直接登入: %s", got)
	}
	if got := planState(PlanPrelogin(true, false, &behindStatus, "h-b", "grok")); got != "current" {
		t.Fatalf("這台沒裝: %s", got)
	}
	if got := planState(PlanPrelogin(false, false, &behindStatus, "h-a", "herdr")); got != "skipped" {
		t.Fatal(got)
	}
	unknown := BuildStatus("grok", Failed("503"), []Disk{disk("h-a", "grok 1.0.92")}, nil)
	if p := PlanPrelogin(true, false, &unknown, "h-a", "grok"); planState(p) != "current" || p.Done.To != nil || val(p.Done.From) != "1.0.92" {
		t.Fatalf("an unknown upstream opens the login without a target: %+v", p.Done)
	}
	if !PreloginSupported("agy") || !PreloginSupported("muse") || PreloginSupported("herdr") {
		t.Fatal("prelogin kinds drifted")
	}
}

func okInstall(context.Context, string, string, string) (*string, *LoginInstallError) {
	return sp("1.0.104"), nil
}

func TestASuccessfulInstallReportsTheNewVersionAndTheLoginGoesOn(t *testing.T) {
	t.Parallel()
	var p Prelogins
	r := p.With(context.Background(), "t-ok", "grok", "1.0.104", sp("1.0.92"), 5*time.Second, okInstall)
	if r.State != "updated" || val(r.From) != "1.0.92" || val(r.To) != "1.0.104" || r.Reason != "已更新到 1.0.104，開始登入" {
		t.Fatalf("%+v", r)
	}
	r = p.With(context.Background(), "t-nover", "grok", "1.0.104", nil, 5*time.Second, func(context.Context, string, string, string) (*string, *LoginInstallError) {
		return nil, nil
	})
	if r.State != "updated" || val(r.To) != "1.0.104" {
		t.Fatalf("an install that reports no version is taken to have reached the target: %+v", r)
	}
}

func TestAFailedInstallStillLetsTheLoginOpen(t *testing.T) {
	t.Parallel()
	var p Prelogins
	r := p.With(context.Background(), "t-fail", "grok", "1.0.104", nil, 5*time.Second, func(context.Context, string, string, string) (*string, *LoginInstallError) {
		return nil, &LoginInstallError{Why: "exit 1"}
	})
	if r.State != "failed" || r.Reason != "更新失敗：exit 1" {
		t.Fatalf("%+v", r)
	}
}

func TestABusyInstallStillLetsTheLoginOpen(t *testing.T) {
	t.Parallel()
	var p Prelogins
	r := p.With(context.Background(), "t-busy", "agy", "1.4.6", nil, 5*time.Second, func(context.Context, string, string, string) (*string, *LoginInstallError) {
		return nil, &LoginInstallError{Busy: true, Why: "agy 安裝正在進行中"}
	})
	if r.State != "busy" || r.Reason != "agy 安裝正在進行中" {
		t.Fatalf("%+v", r)
	}
}

func TestAnInstallPastTheLimitTimesOutAndTheLoginStillOpens(t *testing.T) {
	t.Parallel()
	var p Prelogins
	release := make(chan struct{})
	defer close(release)
	r := p.With(context.Background(), "t-slow", "grok", "1.0.104", nil, 50*time.Millisecond, func(context.Context, string, string, string) (*string, *LoginInstallError) {
		<-release
		return sp("1.0.104"), nil
	})
	if r.State != "timeout" || r.Reason == "" {
		t.Fatalf("%+v", r)
	}
}

func TestASecondPressWhileTheFirstInstallRunsWaitsForItAndInstallsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var p Prelogins
		var calls atomic.Int32
		release := make(chan struct{})
		install := func(context.Context, string, string, string) (*string, *LoginInstallError) {
			calls.Add(1)
			<-release
			return sp("1.0.104"), nil
		}
		results := make(chan PreloginResult, 2)
		for i := 0; i < 2; i++ {
			go func() {
				results <- p.With(context.Background(), "t-dup", "grok", "1.0.104", nil, 5*time.Second, install)
			}()
		}
		synctest.Wait()
		close(release)
		for i := 0; i < 2; i++ {
			if r := <-results; r.State != "updated" {
				t.Fatalf("%+v", r)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("重複按只裝一次: %d", calls.Load())
		}
		if again := p.With(context.Background(), "t-dup", "grok", "1.0.104", nil, 5*time.Second, install); again.State != "updated" {
			t.Fatalf("%+v", again)
		}
		if calls.Load() != 2 {
			t.Fatalf("上一份結束後，下一次按要能再跑: %d", calls.Load())
		}
	})
}
