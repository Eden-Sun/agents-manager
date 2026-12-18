package quota

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

const agyUsageLine = `{"response":"Gemini Models\tWeekly Limit Remaining\t98%\t2026-10-11T15:39:29Z\n"}`

type agyExec struct {
	ports.HostExecPort
	mu   sync.Mutex
	cmds []string
	res  ports.ExecResult
	err  error
}

func (f *agyExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, cmd)
	return f.res, f.err
}

type agyFences struct {
	current bool
	checks  int
	flipAt  int
}

func (f *agyFences) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

func (f *agyFences) IsCurrent(context.Context, ports.HostFence) (bool, error) {
	f.checks++
	if f.flipAt > 0 && f.checks >= f.flipAt {
		return false, nil
	}
	return f.current, nil
}

func (f *agyFences) Home(context.Context, ports.HostFence) (string, error) { return "/home/u", nil }

type agyClients struct {
	pane *fakeProbePane
	err  error
	tag  string
}

func (f agyClients) ClientForFence(context.Context, string, ports.HostFence) (ProbePane, error) {
	return f.pane, f.err
}

func (agyClients) PortMode() ports.Mode { return ports.ModeReplay }

func (f agyClients) ProbeTag(context.Context, string) (string, bool) { return f.tag, f.tag != "" }

type nopLocks struct{ keys []string }

func (l *nopLocks) Lock(key string) func() { l.keys = append(l.keys, key); return func() {} }

type labelPane struct {
	*fakeProbePane
	created []string
}

func (p *labelPane) WorkspaceCreate(ctx context.Context, cwd, label string, env map[string]string) (string, string, error) {
	p.created = append(p.created, label)
	return p.fakeProbePane.WorkspaceCreate(ctx, cwd, label, env)
}

func agyEnv(screen string) (*AgyProbes, *agyExec, *fakeProbePane, *agyFences) {
	m, pane := markedEnv()
	pane.screen = screen
	exec := &agyExec{}
	fences := &agyFences{current: true}
	return NewAgyProbes(exec, fences, agyClients{pane: pane}, m, &nopLocks{}), exec, pane, fences
}

func paneScreen(body string, rc string) string {
	return "$ cmd\n" + quotaagy.PaneBegin + "\n" + body + "\n" + quotaagy.PaneDone + rc + "\n$ "
}

var remote = ports.HostFence{HostID: "m", Generation: 1}

func TestTheLocalIdentityProbeRunsTheProbeScriptWithTheIdentityHome(t *testing.T) {
	p, exec, _, _ := agyEnv("")
	exec.res = ports.ExecResult{Stdout: agyUsageLine + "\n"}
	idn := qm.IdentityCfg{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "~/.agy-ag1", "bad name": "x"}}
	rows, err := p.IdentityProbe(context.Background(), "local", ports.HostFence{HostID: "local"}, "/opt/agy", "/home/u", idn)
	if err != nil || len(rows) != 1 || rows[0].Key != "agy" || rows[0].Quota.SevenDay == nil || rows[0].Quota.SevenDay.UsedPct != 2.0 {
		t.Fatal(rows, err)
	}
	exe := "/opt/agy"
	if want := quotaagy.ProbeScriptWithEnv(&exe, map[string]string{"HOME": "/home/u/.agy-ag1"}); len(exec.cmds) != 1 || exec.cmds[0] != want {
		t.Fatal(exec.cmds)
	}
}

func TestALocalProbeThatTimedOutOnTheLoginWallIsAuthRequired(t *testing.T) {
	p, exec, _, _ := agyEnv("")
	exec.res = ports.ExecResult{Stdout: "Authentication required. Please visit the URL to log in"}
	exec.err = ports.NewPortErrorCause(ports.PortUnavailable, "exec timed out", context.DeadlineExceeded)
	_, err := p.IdentityProbe(context.Background(), "local", ports.HostFence{HostID: "local"}, "agy", "/home/u", qm.IdentityCfg{Name: "ag0"})
	var pf ProbeFail
	if !errors.As(err, &pf) || !pf.Auth {
		t.Fatal(err)
	}
}

func TestALocalProbeThatCouldNotStartIsAnOtherFailure(t *testing.T) {
	p, exec, _, _ := agyEnv("")
	exec.err = errors.New("spawn /bin/sh")
	_, err := p.IdentityProbe(context.Background(), "local", ports.HostFence{HostID: "local"}, "agy", "/home/u", qm.IdentityCfg{Name: "ag0"})
	var pf ProbeFail
	if !errors.As(err, &pf) || pf.Auth || !strings.Contains(pf.Message, "spawn /bin/sh") {
		t.Fatal(err)
	}
}

func TestARemoteIdentityProbeReadsTheUsageFromItsTaggedPaneAndClosesIt(t *testing.T) {
	m, pane := markedEnv()
	pane.screen = paneScreen(agyUsageLine, "0")
	lp := &labelPane{fakeProbePane: pane}
	p := NewAgyProbes(&agyExec{}, &agyFences{current: true}, agyClients{tag: "t9"}, m, &nopLocks{})
	p.Clients = labelClients{lp, "t9"}
	rows, err := p.IdentityProbe(context.Background(), "m", remote, "/opt/agy", "/home/u", qm.IdentityCfg{Name: "ag1"})
	if err != nil || len(rows) != 1 || rows[0].Quota.SevenDay.UsedPct != 2.0 {
		t.Fatal(rows, err)
	}
	if len(lp.created) != 1 || lp.created[0] != "am-quota-agy@t9" {
		t.Fatal("共用 session 的主機帶本 daemon 的標記", lp.created)
	}
	if len(pane.labels()) != 0 {
		t.Fatal("探測 workspace 要關")
	}
}

type labelClients struct {
	pane *labelPane
	tag  string
}

func (c labelClients) ClientForFence(context.Context, string, ports.HostFence) (ProbePane, error) {
	return c.pane, nil
}

func (labelClients) PortMode() ports.Mode { return ports.ModeReplay }

func (c labelClients) ProbeTag(context.Context, string) (string, bool) { return c.tag, true }

func TestARemoteProbeOnTheLoginWallEndsEarlyAsAuthRequired(t *testing.T) {
	p, _, _, _ := agyEnv("$ cmd\n" + quotaagy.PaneBegin + "\nAuthentication required. Please visit the URL\n")
	_, err := p.IdentityProbe(context.Background(), "m", remote, "agy", "/home/u", qm.IdentityCfg{Name: "ag1"})
	var pf ProbeFail
	if !errors.As(err, &pf) || !pf.Auth {
		t.Fatal(err)
	}
}

func TestARemoteProbeWhoseHostChangedIsSupersededAndNotRead(t *testing.T) {
	p, _, pane, fences := agyEnv(paneScreen(agyUsageLine, "0"))
	fences.current = false
	_, err := p.IdentityProbe(context.Background(), "m", remote, "agy", "/home/u", qm.IdentityCfg{Name: "ag1"})
	if err == nil || !strings.Contains(err.Error(), "changed before its agy quota probe") || pane.calls["workspace.create"] != 0 {
		t.Fatal(err, pane.calls)
	}
	p, _, _, fences = agyEnv(paneScreen(agyUsageLine, "0"))
	fences.flipAt = 2
	_, err = p.IdentityProbe(context.Background(), "m", remote, "agy", "/home/u", qm.IdentityCfg{Name: "ag1"})
	if err == nil || !strings.Contains(err.Error(), "stale result discarded") {
		t.Fatal("探測途中換了主機：結果作廢", err)
	}
}

func TestARemoteProbeWithoutAConnectionIsNotConnected(t *testing.T) {
	m, _ := markedEnv()
	p := NewAgyProbes(&agyExec{}, &agyFences{current: true}, agyClients{err: errors.New("host `m` is not connected")}, m, &nopLocks{})
	_, err := p.IdentityProbe(context.Background(), "m", remote, "agy", "/home/u", qm.IdentityCfg{Name: "ag1"})
	if err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatal(err)
	}
}

func TestTheKickOutcomeIsReadFromThePaneAndTheLocalRun(t *testing.T) {
	p, _, _, _ := agyEnv(paneScreen("ok", "0"))
	if err := p.PaneKick(context.Background(), "m", remote, "agy", nil, nil); err != nil {
		t.Fatal(err)
	}
	p, _, _, _ = agyEnv(paneScreen("boom", "2"))
	var pf ProbeFail
	if err := p.PaneKick(context.Background(), "m", remote, "agy", nil, nil); !errors.As(err, &pf) || pf.Auth || !strings.Contains(pf.Message, "開窗請求失敗") {
		t.Fatal(err)
	}
	p, _, _, _ = agyEnv("$ cmd\n" + quotaagy.PaneBegin + "\nAuthentication required\n")
	if err := p.PaneKick(context.Background(), "m", remote, "agy", nil, nil); !errors.As(err, &pf) || !pf.Auth {
		t.Fatal(err)
	}
	p, _, _, _ = agyEnv(paneScreen("Please sign in", "1"))
	if err := p.PaneKick(context.Background(), "m", remote, "agy", nil, nil); !errors.As(err, &pf) || !pf.Auth {
		t.Fatal("跑完的輸出裡有 sign in 也是沒登入", err)
	}
	p, exec, _, _ := agyEnv("")
	model := "gemini-3.8-flash-low"
	exec.res = ports.ExecResult{Stdout: "hi"}
	if err := p.LocalKick(context.Background(), "/opt/agy", map[string]string{"HOME": "/h"}, &model); err != nil {
		t.Fatal(err)
	}
	exe := "/opt/agy"
	if exec.cmds[0] != quotaagy.KickScriptWithEnv(&exe, map[string]string{"HOME": "/h"}, &model) {
		t.Fatal(exec.cmds)
	}
	exec.err = ports.NewPortErrorCause(ports.PortUnavailable, "exec timed out", context.DeadlineExceeded)
	if err := p.LocalKick(context.Background(), "/opt/agy", nil, nil); !errors.As(err, &pf) || !strings.Contains(pf.Message, "逾時") {
		t.Fatal(err)
	}
}

func TestAgyModelsOnAPaneAreReadFromTheScreenAndASignInWallIsAnEmptyList(t *testing.T) {
	p, _, _, _ := agyEnv(paneScreen("gemini-3.8-flash-high   Flash High\ngemini-3.8-flash-medium Flash Medium", "0"))
	home := "/home/u/.agy-ag1"
	got, err := p.AgyModelsOnPane(context.Background(), "m", "/opt/agy", &home)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if locks := p.Locks.(*nopLocks); len(locks.keys) != 1 || locks.keys[0] != "m#agy" {
		t.Fatal("跟額度探測共用 #agy 探測鎖", locks.keys)
	}
	p, _, _, _ = agyEnv("$ cmd\n" + quotaagy.PaneBegin + "\nPlease sign in\n")
	got, err = p.AgyModelsOnPane(context.Background(), "m", "agy", nil)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	p, _, _, _ = agyEnv("")
	if _, err := p.AgyModelsOnPane(context.Background(), "m", "agy", nil); err == nil || !strings.Contains(err.Error(), "did not finish within 45s") {
		t.Fatal(err)
	}
}

type brokenFences struct{ *agyFences }

func (brokenFences) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return nil, errors.New("authority down")
}

func TestALocalKickWithoutAUsableLocalFenceFailsBeforeAnythingRuns(t *testing.T) {
	var pf ProbeFail
	p, exec, _, _ := agyEnv("")
	p.Fences = nil
	if err := p.LocalKick(context.Background(), "/opt/agy", nil, nil); !errors.As(err, &pf) || pf.Reason != "fence_unavailable" || len(exec.cmds) != 0 {
		t.Fatal(err, exec.cmds)
	}
	p, exec, _, _ = agyEnv("")
	p.Fences = brokenFences{&agyFences{current: true}}
	if err := p.LocalKick(context.Background(), "/opt/agy", nil, nil); !errors.As(err, &pf) || pf.Reason != "fence_unavailable" || !strings.Contains(pf.Message, "authority down") || len(exec.cmds) != 0 {
		t.Fatal(err, exec.cmds)
	}
}
