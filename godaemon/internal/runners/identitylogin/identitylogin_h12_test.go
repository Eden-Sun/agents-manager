package identitylogin

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/loginassist"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type h12Hosts struct {
	*portstest.FakeHostAuthority
}

func (h h12Hosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	ok, err := h.IsCurrent(ctx, fence)
	if err != nil || !ok {
		return false, err
	}
	return true, fn(ctx)
}

type h12Shells struct {
	mu      sync.Mutex
	opens   int
	closes  int
	sent    []string
	sendErr error
}

func (s *h12Shells) Open(context.Context, string, *string) (hostshell.Shell, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opens++
	return hostshell.Shell{PaneID: "pane-1", CreatedAt: "t1"}, nil
}

func (s *h12Shells) SendText(_ context.Context, _, _, text string, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, text)
	return s.sendErr
}

func (s *h12Shells) Close(context.Context, string, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closes++
	return nil
}

func (s *h12Shells) snapshot() (int, int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens, s.closes, append([]string(nil), s.sent...)
}

type h12Clients struct{}

func (h12Clients) ClientFor(context.Context, string) (ports.HostFence, ports.SessionID, error) {
	return ports.HostFence{}, ports.SessionID("s1"), nil
}

type h12Herdr struct{}

func (h12Herdr) PaneProcessInfo(context.Context, ports.HostFence, ports.SessionID, string) ([]ports.HerdrProcessInfo, error) {
	return nil, errors.New("pane gone")
}

type h12Assist struct{ real *loginassist.Assist }

func (a h12Assist) PruneDead(string, string) {}

func (a h12Assist) Reserve(host, identity string) (*loginassist.Reservation, error) {
	return a.real.Reserve(host, identity)
}

func (a h12Assist) AgyAssistTick(context.Context, string, string, bool) {}

type h12Recheck struct {
	mu     sync.Mutex
	calls  int
	result *bool
}

func (r *h12Recheck) Recheck(context.Context, string, string, ports.HostFence) *bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.result
}

type h12Prompts struct {
	mu    sync.Mutex
	calls int
}

func (p *h12Prompts) ClearAndPush(context.Context, string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
}

type h12AssistShells struct{}

func (h12AssistShells) Read(context.Context, string, string, string, uint32, bool) (map[string]any, error) {
	return nil, nil
}

func (h12AssistShells) SendText(context.Context, string, string, string, bool) error { return nil }

func (h12AssistShells) SendKeys(context.Context, string, string, []string) error { return nil }

func (h12AssistShells) IsLive(string, string, string) bool { return false }

type h12AssistHosts struct{}

func (h12AssistHosts) Fence(context.Context, string) (ports.HostFence, ports.SessionID, bool) {
	return ports.HostFence{}, ports.SessionID("s1"), true
}

type h12AssistHerdr struct{}

func (h12AssistHerdr) PaneProcessInfo(context.Context, ports.HostFence, ports.SessionID, string) ([]ports.HerdrProcessInfo, error) {
	return nil, nil
}

type h12AssistOutcome struct{}

func (h12AssistOutcome) LoginFinished(context.Context, string, string) {}

type h12Rig struct {
	svc      *Service
	hosts    h12Hosts
	shells   *h12Shells
	assist   *loginassist.Assist
	recheck  *h12Recheck
	prompts  *h12Prompts
	lifetime context.Context
}

func h12NewRig(t *testing.T) *h12Rig {
	t.Helper()
	hosts := h12Hosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}
	hosts.SetLive("local", 1)
	hosts.SetLive("m4p", 1)
	hosts.SetHome("local", t.TempDir())
	shells := &h12Shells{}
	assist, err := loginassist.New(loginassist.Deps{
		Shells:  h12AssistShells{},
		Hosts:   h12AssistHosts{},
		Herdr:   h12AssistHerdr{},
		Outcome: h12AssistOutcome{},
		Now:     time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	cache := tools.NewCache()
	for _, host := range []string{"local", "m4p"} {
		fence, err := hosts.Fence(context.Background(), ports.HostID(host))
		if err != nil || fence == nil {
			t.Fatalf("fence %s: %v", host, err)
		}
		paths := map[string]tools.ToolInfo{}
		for _, kind := range []string{"claude", "codex", "grok", "muse"} {
			p := "/usr/local/bin/" + kind
			paths[kind] = tools.ToolInfo{Installed: true, Path: &p}
		}
		if !cache.Publish(context.Background(), hosts.FakeHostAuthority, host, tools.HostTools{Tools: paths, CheckedAt: "t"}, *fence) {
			t.Fatalf("seed tool cache for %s", host)
		}
	}
	lifetime, cancel := context.WithCancel(context.Background())
	cancel()
	rig := &h12Rig{hosts: hosts, shells: shells, assist: assist, recheck: &h12Recheck{}, prompts: &h12Prompts{}, lifetime: lifetime}
	svc, err := New(Deps{
		Hosts:       hosts,
		Shells:      shells,
		Clients:     h12Clients{},
		Herdr:       h12Herdr{},
		Assist:      h12Assist{real: assist},
		Recheck:     rig.recheck,
		Prompts:     rig.prompts,
		HostChanged: func(context.Context, ports.HostFence) {},
		Detect:      func(string) {},
		Lifetime:    lifetime,
		Now:         time.Now,
		Sleep:       func(context.Context, time.Duration) bool { return false },
		Tools: tools.Deps{
			Exec:  portstest.NewFakeHostExecPort(nil),
			Auth:  hosts.FakeHostAuthority,
			Cache: cache,
			Now:   func() string { return time.Now().UTC().Format(time.RFC3339) },
			Config: func(context.Context) []tools.Identity {
				return []tools.Identity{
					{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1-secret"}},
					{Name: "cc0", Kind: "claude", Host: "local", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc0default"}},
					{Name: "mu1", Kind: "muse", Env: map[string]string{"XDG_CONFIG_HOME": "~/.config-mu1-secret"}},
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rig.svc = svc
	return rig
}

func TestAuthDoesNotOpenShellWhenRemoteHomeUnreadable(t *testing.T) {
	rig := h12NewRig(t)
	_, err := rig.svc.Auth(context.Background(), "m4p", "cc1", false)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("err = %v, want upstream", err)
	}
	if opens, _, sent := rig.shells.snapshot(); opens != 0 || len(sent) != 0 {
		t.Fatalf("opens = %d sent = %v, want no shell opened", opens, sent)
	}
}

func TestLoginSendFailureClosesPaneAndReleasesSlot(t *testing.T) {
	rig := h12NewRig(t)
	rig.shells.sendErr = errors.New("send boom")
	if _, err := rig.svc.Auth(context.Background(), "local", "cc1", false); err == nil {
		t.Fatal("want send failure")
	}
	if opens, closes, _ := rig.shells.snapshot(); opens != 1 || closes != 1 {
		t.Fatalf("opens = %d closes = %d, want the failed pane closed", opens, closes)
	}
	res, err := rig.assist.Reserve("local", "cc1")
	if err != nil {
		t.Fatalf("slot was not released: %v", err)
	}
	res.Release()
	rig.shells.sendErr = nil
	rig.shells.mu.Lock()
	rig.shells.sent = nil
	rig.shells.mu.Unlock()
	if _, err := rig.svc.Auth(context.Background(), "local", "cc1", false); err != nil {
		t.Fatalf("retry after release: %v", err)
	}
}

func TestKindLogoutSendsPlainCommandWithoutIdentityEnv(t *testing.T) {
	want := map[string]string{"claude": "claude auth logout", "codex": "codex logout", "grok": "grok logout", "muse": "MUSE_NO_AUTO_UPDATE=1 muse logout"}
	for kind, cmd := range want {
		rig := h12NewRig(t)
		if _, err := rig.svc.LogoutKind(context.Background(), "local", kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		_, _, sent := rig.shells.snapshot()
		if len(sent) != 1 || sent[0] != cmd {
			t.Fatalf("%s sent %v, want [%s]", kind, sent, cmd)
		}
	}
}

func TestIdentityLogoutCarriesOnlyOwnEnv(t *testing.T) {
	rig := h12NewRig(t)
	if _, err := rig.svc.Auth(context.Background(), "local", "cc1", true); err != nil {
		t.Fatal(err)
	}
	_, _, sent := rig.shells.snapshot()
	if len(sent) != 1 {
		t.Fatalf("sent = %v", sent)
	}
	if !strings.Contains(sent[0], ".claude-cc1-secret") || strings.Contains(sent[0], "cc0default") {
		t.Fatalf("logout command = %q, want only cc1 env", sent[0])
	}
	if !strings.HasSuffix(sent[0], "claude auth logout") {
		t.Fatalf("logout command = %q", sent[0])
	}
}

func TestMuseIdentityLoginLogoutCarriesOnlyOwnEnv(t *testing.T) {
	rig := h12NewRig(t)
	if _, err := rig.svc.Auth(context.Background(), "local", "mu1", false); err != nil {
		t.Fatal(err)
	}
	_, _, sent := rig.shells.snapshot()
	if len(sent) != 1 || !strings.Contains(sent[0], ".config-mu1-secret") || strings.Contains(sent[0], "cc1-secret") || !strings.HasSuffix(sent[0], "muse login") {
		t.Fatalf("muse login command = %v", sent)
	}
	rig.shells.mu.Lock()
	rig.shells.sent = nil
	rig.shells.mu.Unlock()
	if _, err := rig.svc.Auth(context.Background(), "local", "mu1", true); err != nil {
		t.Fatal(err)
	}
	_, _, sent = rig.shells.snapshot()
	if len(sent) != 1 || !strings.Contains(sent[0], ".config-mu1-secret") || !strings.HasSuffix(sent[0], "muse logout") {
		t.Fatalf("muse logout command = %v", sent)
	}
}

func TestRecheckWithStaleGenerationWritesNothing(t *testing.T) {
	rig := h12NewRig(t)
	rig.hosts.Retire("local")
	if got := rig.svc.Recheck(context.Background(), "local", "cc1"); got != nil {
		t.Fatalf("recheck = %v, want nil", *got)
	}
	rig.recheck.mu.Lock()
	calls := rig.recheck.calls
	rig.recheck.mu.Unlock()
	if calls != 0 {
		t.Fatalf("rechecker calls = %d, want 0", calls)
	}
	fence := ports.HostFence{HostID: "local", Generation: 1}
	rig.svc.finish(context.Background(), watched{host: "local", identity: "cc1", kind: "claude", logout: false, fence: fence, shell: hostshell.Shell{PaneID: "pane-1"}}, true)
	rig.prompts.mu.Lock()
	defer rig.prompts.mu.Unlock()
	if rig.prompts.calls != 0 {
		t.Fatalf("prompt push calls = %d, want 0 for nil recheck", rig.prompts.calls)
	}
}
