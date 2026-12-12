package hostwire

import (
	"context"
	"encoding/json"
	"io/fs"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type anyExec struct {
	out   string
	calls int
}

func (*anyExec) PortMode() ports.Mode { return ports.ModeReplay }
func (e *anyExec) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	e.calls++
	return ports.ExecResult{Stdout: e.out}, nil
}
func (*anyExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return nil
}
func (*anyExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, nil
}

type emitted struct {
	kind    string
	payload any
}

func changesFixture(t *testing.T) (*hostauth.Manager, *tools.Cache, HostChanges, *[]emitted) {
	t.Helper()
	auth := hostauth.New("/home/me", hostauth.Hooks{})
	auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "am-remote"}})
	cache := tools.NewCache()
	var got []emitted
	h := HostChanges{
		Auth: auth, Conns: conns{"gpu": {Error: "down", DisconnectedSince: "2026-12-10T00:00:00Z"}}, Tools: cache,
		Emit: func(_ context.Context, kind string, payload any) error {
			got = append(got, emitted{kind, payload})
			return nil
		},
	}
	return auth, cache, h, &got
}

func TestHostChangedEmitsTheRustPayloadOnlyWhileTheFenceIsCurrent(t *testing.T) {
	auth, cache, h, got := changesFixture(t)
	ctx := context.Background()
	fence, err := auth.Fence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatal(err)
	}
	if !h.Publish(ctx, *fence) || len(*got) != 1 || (*got)[0].kind != "host_changed" {
		t.Fatalf("emitted = %+v", *got)
	}
	raw, _ := json.Marshal((*got)[0].payload)
	want := `{"connected":false,"disconnected_since":"2026-12-10T00:00:00Z","error":"down","herdr":{"server_version":null,"protocol":null,"protocol_supported":null,"cli_version":null,"mismatch":false},"name":"gpu"}`
	if string(raw) != want {
		t.Fatalf("payload =\n%s\nwant\n%s", raw, want)
	}
	m := (*got)[0].payload.(map[string]any)
	if _, ok := m["tools"]; ok {
		t.Fatal("without a detection there is no tools key, like Rust")
	}
	ok := true
	cache.Publish(ctx, auth, "gpu", tools.HostTools{Tools: map[string]tools.ToolInfo{}, Identities: map[string]tools.IdentityInfo{}, CheckedAt: "t"}, *fence)
	h.Publish(ctx, *fence)
	m = (*got)[1].payload.(map[string]any)
	for _, k := range []string{"tools", "identities", "shell_identities", "tools_checked_at"} {
		if _, has := m[k]; !has {
			ok = false
			t.Errorf("a detected host carries %s", k)
		}
	}
	if !ok {
		t.FailNow()
	}
	auth.Reconnect("gpu")
	if h.Publish(ctx, *fence) || len(*got) != 2 {
		t.Fatal("a stale fence must not publish")
	}
}

func TestIdentityRecheckClearsThePromptOnlyWhenTheIdentityBecomesLoggedIn(t *testing.T) {
	auth, cache, h, got := changesFixture(t)
	h.Conns = conns{hosts.LocalHost: mgr.Status{Connected: true}}
	ctx := context.Background()
	fence, _ := auth.Fence(ctx, hosts.LocalHost)
	no := false
	cache.Publish(ctx, auth, hosts.LocalHost, tools.HostTools{
		Tools:      map[string]tools.ToolInfo{},
		Identities: map[string]tools.IdentityInfo{"cc1": {Name: "cc1", Kind: "claude", LoggedIn: &no, Source: "config"}},
	}, *fence)
	exec := &anyExec{out: `{"loggedIn":true,"email":"a@b"}`}
	var cleared, loggedIn, unparked int
	r := IdentityRecheck{
		Deps: tools.Deps{Exec: exec, Auth: auth, Cache: cache, Now: func() string { return "now" },
			Config: func(context.Context) []tools.Identity { return []tools.Identity{{Name: "cc1", Kind: "claude"}} }},
		HostChanged: h.HostChanged,
		LoggedIn:    func(context.Context, string, string, ports.HostFence) { loggedIn++ },
		ClearPrompt: func(string, string) { cleared++ },
		Unpark:      func(string, string, map[string]string) { unparked++ },
	}
	if li := r.Recheck(ctx, hosts.LocalHost, "cc1", *fence); li == nil || !*li {
		t.Fatalf("recheck = %v (exec calls %d)", li, exec.calls)
	}
	if cleared != 1 || loggedIn != 1 || unparked != 1 || len(*got) != 1 {
		t.Fatalf("flip to logged in: cleared=%d loggedIn=%d unparked=%d events=%d", cleared, loggedIn, unparked, len(*got))
	}
	r.Recheck(ctx, hosts.LocalHost, "cc1", *fence)
	if cleared != 1 {
		t.Fatal("rewriting an identity that is already logged in must not clear the prompt")
	}
}
