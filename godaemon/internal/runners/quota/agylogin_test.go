package quota

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

type fakeAgyTools struct {
	installed bool
	loggedIn  *bool
	ok        bool
}

func (f *fakeAgyTools) AgyState(context.Context, string) (bool, *bool, bool) {
	return f.installed, f.loggedIn, f.ok
}

type fakeRefresh struct {
	denied  bool
	present bool
	gated   int
	ifDue   int
	err     error
}

func (f *fakeRefresh) AuthDeniedActive(string, ports.HostFence) bool { return f.denied }
func (f *fakeRefresh) QuotaPresent(key string) bool                  { return f.present && key == "agy" }
func (f *fakeRefresh) RefreshGated(context.Context, string) error {
	f.gated++
	return f.err
}
func (f *fakeRefresh) RefreshIfDue(context.Context, string) error {
	f.ifDue++
	return f.err
}

type fixedToken struct {
	v     *bool
	calls int
}

func (t *fixedToken) TokenPresent(context.Context, ports.HostFence) *bool { t.calls++; return t.v }

func bp(b bool) *bool { return &b }

func loginEnv(loggedIn *bool, token *bool) (*AgyLoginWatcher, *fakeAgyTools, *fakeRefresh, *fixedToken) {
	tools := &fakeAgyTools{installed: true, loggedIn: loggedIn, ok: true}
	ref := &fakeRefresh{}
	tok := &fixedToken{v: token}
	return NewAgyLoginWatcher(tools, &agyFences{current: true}, ref, tok, staticHosts{"local"}, periodicClock()), tools, ref, tok
}

func TestTheWatcherDoesNothingWithoutATokenFileOrAKnownLoginState(t *testing.T) {
	w, _, ref, _ := loginEnv(bp(false), bp(false))
	w.Once(context.Background(), "local")
	if ref.gated != 0 || ref.ifDue != 0 {
		t.Fatal("沒有憑證檔：不探測")
	}
	w, _, ref, tok := loginEnv(nil, bp(true))
	w.Once(context.Background(), "local")
	if ref.gated != 0 || ref.ifDue != 0 || tok.calls != 0 {
		t.Fatal("沒問出登入與否：不猜")
	}
	w, _, ref, _ = loginEnv(bp(false), nil)
	w.Once(context.Background(), "local")
	if ref.gated != 0 {
		t.Fatal("問不出憑證在不在：不探測")
	}
	w, tools, ref, _ := loginEnv(bp(false), bp(true))
	tools.installed = false
	w.Once(context.Background(), "local")
	if ref.gated != 0 {
		t.Fatal("沒裝 agy：不探測")
	}
}

func TestATokenAppearingOnALoggedOutHostProbesThroughTheGatedRefresh(t *testing.T) {
	w, _, ref, _ := loginEnv(bp(false), bp(true))
	w.Once(context.Background(), "local")
	if ref.gated != 1 || ref.ifDue != 0 {
		t.Fatal("憑證檔出現：先探測（翻旗標由 record_probe_result 負責）", ref)
	}
	ref.err = errors.New("boom")
	w.Once(context.Background(), "local")
	if ref.gated != 2 {
		t.Fatal("失敗只記 log")
	}
}

func TestAnAuthDeniedCooldownStopsTheWatcherFromProbingAgain(t *testing.T) {
	w, _, ref, tok := loginEnv(bp(false), bp(true))
	ref.denied = true
	w.Once(context.Background(), "local")
	if ref.gated != 0 || tok.calls != 0 {
		t.Fatal("冷卻期內不再探測，也不查憑證")
	}
}

func TestALoggedInHostWithoutAReadingIsProbedIfDueAndOneWithAReadingIsLeftAlone(t *testing.T) {
	w, _, ref, tok := loginEnv(bp(true), bp(true))
	w.Once(context.Background(), "local")
	if ref.ifDue != 1 || ref.gated != 0 || tok.calls != 0 {
		t.Fatal("已登入但沒讀數：補探一次", ref)
	}
	ref.present = true
	w.Once(context.Background(), "local")
	if ref.ifDue != 1 {
		t.Fatal("已有讀數：不動")
	}
}

func TestTheLoginAndIdentityLoopsUseTheirKnownNamesAndCadences(t *testing.T) {
	if AgyIdentityRecheck != 600*time.Second || LoginWatch != 20*time.Second {
		t.Fatal("cadence")
	}
	if AgyLoginWatcherLoopName != "agy-login-watcher" || AgyIdentityPollerLoopName != "agy-identity-poller" {
		t.Fatal("W0 knownLoops")
	}
}

type fakeRecheck struct {
	ids     map[string][]qm.IdentityCfg
	checked []string
}

func (f *fakeRecheck) IdentitiesForHost(_ context.Context, host string) []qm.IdentityCfg {
	return f.ids[host]
}
func (f *fakeRecheck) RecheckIdentityLogin(_ context.Context, host, name string) {
	f.checked = append(f.checked, host+"/"+name)
}

func TestTheIdentityPollerSkipsIdentitiesThatShareTheDefaultAndRunsTenMinutesApart(t *testing.T) {
	deps := &fakeRecheck{ids: map[string][]qm.IdentityCfg{
		"local": {{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "/h/1"}}, {Name: "ag0", Kind: "agy", Env: map[string]string{}}, {Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/c"}}},
		"m":     {{Name: "ag2", Kind: "agy", Env: map[string]string{"HOME": "/h/2"}}},
	}}
	clock := periodicClock()
	p := NewAgyIdentityPoller(deps, staticHosts{"local", "m"}, clock)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	clock.BlockUntilWaiters(1)
	clock.Advance(599 * time.Second)
	if len(deps.checked) != 0 {
		t.Fatal("第一拍等 10 分鐘")
	}
	clock.AdvanceWithWaiters(time.Second, 1)
	cancel()
	<-done
	if !reflect.DeepEqual(deps.checked, []string{"local/ag1", "m/ag2"}) {
		t.Fatal(deps.checked)
	}
}

func TestTokenPresenceReadsTheLocalFileAndTheRemoteScriptAnswer(t *testing.T) {
	ctx := context.Background()
	files := portstest.NewFakeLocalFS(nil)
	files.Mkdir("/home/u/.gemini/antigravity-cli")
	exec := &agyExec{}
	hi := &tokenHosts{home: "/home/u", connected: true}
	tp := NewAgyTokenProbe(exec, files, hi)
	tp.GOOS = "linux"
	local := ports.HostFence{HostID: "local"}
	if v := tp.TokenPresent(ctx, local); v == nil || *v {
		t.Fatal("沒有檔案、非 macOS：沒有")
	}
	files.Seed("/home/u/"+quotaagy.TokenFile, []byte(""), 0o600)
	if v := tp.TokenPresent(ctx, local); v == nil || *v {
		t.Fatal("空檔不算")
	}
	files.SetData("/home/u/"+quotaagy.TokenFile, []byte("secret"))
	if v := tp.TokenPresent(ctx, local); v == nil || !*v {
		t.Fatal("非空檔：有")
	}
	if len(exec.cmds) != 0 {
		t.Fatal("本機非 macOS 不問 Keychain")
	}
	tp.GOOS = "darwin"
	files.SetData("/home/u/"+quotaagy.TokenFile, nil)
	exec.res = ports.ExecResult{ExitCode: 0}
	if v := tp.TokenPresent(ctx, local); v == nil || !*v || exec.cmds[0] != localKeychainScript {
		t.Fatal("macOS 再問 security", exec.cmds)
	}
	remote := ports.HostFence{HostID: "m"}
	for out, want := range map[string]*bool{"AM_YES\n": bp(true), "AM_NO": bp(false), "garbage": nil} {
		exec.res = ports.ExecResult{Stdout: out}
		got := tp.TokenPresent(ctx, remote)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatal(out, got)
		}
	}
	if exec.cmds[len(exec.cmds)-1] != RemotePresentScript {
		t.Fatal(exec.cmds)
	}
	exec.err = errors.New("ssh")
	if tp.TokenPresent(ctx, remote) != nil {
		t.Fatal("問不出來是 nil")
	}
	hi.connected = false
	exec.err = nil
	if tp.TokenPresent(ctx, remote) != nil {
		t.Fatal("離線是 nil")
	}
}

type tokenHosts struct {
	home      string
	connected bool
}

func (h *tokenHosts) Connected(context.Context, ports.HostFence) bool { return h.connected }
func (h *tokenHosts) LocalHome() (string, bool)                       { return h.home, h.home != "" }
