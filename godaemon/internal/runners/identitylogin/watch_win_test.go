package identitylogin

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/loginassist"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type scriptHerdr struct {
	mu    sync.Mutex
	steps [][]ports.HerdrProcessInfo
	idx   int
}

func (h *scriptHerdr) PaneProcessInfo(context.Context, ports.HostFence, ports.SessionID, string) ([]ports.HerdrProcessInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.idx >= len(h.steps) {
		return nil, nil
	}
	out := h.steps[h.idx]
	h.idx++
	return out, nil
}

func newWatchRig(t *testing.T, herdr Herdr, recheck *bool, winLocal bool) (*Service, *h12Shells, *tools.Cache, *int, *time.Time) {
	t.Helper()
	prevPS := localPowerShell
	localPowerShell = winLocal
	t.Cleanup(func() { localPowerShell = prevPS })

	hosts := h12Hosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}
	hosts.SetLive("local", 1)
	hosts.SetLive("m4p", 1)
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
		info := tools.UnknownIdentity("cc1", "claude", tools.SourceConfig, nil)
		f := false
		info.LoggedIn = &f
		p := `C:\bin\claude.exe`
		if !cache.Publish(context.Background(), hosts.FakeHostAuthority, host, tools.HostTools{
			Tools:      map[string]tools.ToolInfo{"claude": {Installed: true, Path: &p}},
			Identities: map[string]tools.IdentityInfo{"cc1": info},
			CheckedAt:  "t",
		}, *fence) {
			t.Fatalf("seed cache %s", host)
		}
	}
	changed := 0
	now := time.Unix(1000, 0)
	svc, err := New(Deps{
		Hosts:   hosts,
		Shells:  shells,
		Clients: h12Clients{},
		Herdr:   herdr,
		Assist:  h12Assist{real: assist},
		Tools: tools.Deps{
			Exec:   portstest.NewFakeHostExecPort(nil),
			Auth:   hosts.FakeHostAuthority,
			Config: func(context.Context) []tools.Identity { return nil },
			Cache:  cache,
			Now:    func() string { return "NOW" },
		},
		Recheck:     &h12Recheck{result: recheck},
		Prompts:     &h12Prompts{},
		HostChanged: func(context.Context, ports.HostFence) { changed++ },
		Detect:      func(string) {},
		Lifetime:    context.Background(),
		Now:         func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) bool {
			now = now.Add(d)
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, shells, cache, &changed, &now
}

func TestWatchKeepsWindowsCLIOpenPastStartupAndClosesOnExit(t *testing.T) {
	cases := []struct {
		name string
		kind string
		proc ports.HerdrProcessInfo
	}{
		{"claude.exe", "claude", ports.HerdrProcessInfo{Argv: []string{`C:\Users\me\.local\bin\claude.exe`, "auth", "login"}}},
		{"node codex.js", "codex", ports.HerdrProcessInfo{Argv: []string{`C:\Program Files\nodejs\node.exe`, `C:\Users\me\AppData\Roaming\npm\node_modules\@openai\codex\bin\codex.js`, "login", "--device-auth"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := make([][]ports.HerdrProcessInfo, 35)
			for i := range steps {
				steps[i] = []ports.HerdrProcessInfo{tc.proc}
			}
			steps = append(steps, nil)
			svc, shells, _, _, now := newWatchRig(t, &scriptHerdr{steps: steps}, nil, true)
			start := *now
			svc.watch(watched{
				host:     "local",
				identity: "cc1",
				kind:     tc.kind,
				shell:    hostshell.Shell{PaneID: "p1", HerdrSession: "s1"},
				fence:    ports.HostFence{HostID: "local", Generation: 1},
			})
			elapsed := now.Sub(start)
			if elapsed < 35*time.Second {
				t.Fatalf("pane closed too early at %v", elapsed)
			}
			_, closes, _ := shells.snapshot()
			if closes != 1 {
				t.Fatalf("expected pane to close once after CLI exited, got %d", closes)
			}
		})
	}
}

func TestWatchClearsLoggedOutOnlyAfterCleanLocalWindowsSignIn(t *testing.T) {
	winClaude := []ports.HerdrProcessInfo{{Argv: []string{`C:\bin\claude.exe`, "auth", "login"}}}
	winCodex := []ports.HerdrProcessInfo{{Argv: []string{`C:\bin\codex.exe`, "login", "--device-auth"}}}
	f := false
	baseTime := time.Unix(1000, 0)
	makeCred := func(t *testing.T, name string, mtime time.Time) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return p
	}
	freshClaude := makeCred(t, ".credentials.json", baseTime.Add(time.Second))
	freshCodex := makeCred(t, "auth.json", baseTime.Add(time.Second))
	oldCodex := makeCred(t, "auth.json", baseTime.Add(-time.Minute))
	missingCred := filepath.Join(t.TempDir(), "auth.json")
	cases := []struct {
		name       string
		host       string
		kind       string
		winLocal   bool
		logout     bool
		recheck    *bool
		herdr      Herdr
		credFile   string
		wantNil    bool
		wantChange int
	}{
		{"local windows claude success clears false", "local", "claude", true, false, nil, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winClaude, nil}}, freshClaude, true, 1},
		{"local windows codex success clears false", "local", "codex", true, false, nil, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winCodex, nil}}, freshCodex, true, 1},
		{"local windows ctrl-c without cred keeps false", "local", "codex", true, false, nil, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winCodex, nil}}, missingCred, false, 0},
		{"local windows old cred from before keeps false", "local", "codex", true, false, nil, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winCodex, nil}}, oldCodex, false, 0},
		{"local windows closed pane keeps false", "local", "claude", true, false, nil, h12Herdr{}, freshClaude, false, 0},
		{"local windows startup timeout keeps false", "local", "claude", true, false, nil, &scriptHerdr{}, freshClaude, false, 0},
		{"remote host on windows keeps false", "m4p", "claude", true, false, nil, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winClaude, nil}}, freshClaude, false, 0},
		{"linux local host keeps false", "local", "claude", false, false, nil, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winClaude, nil}}, freshClaude, false, 0},
		{"local windows answered false keeps false", "local", "claude", true, false, &f, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winClaude, nil}}, freshClaude, false, 0},
		{"local windows logout keeps false", "local", "claude", true, true, nil, &scriptHerdr{steps: [][]ports.HerdrProcessInfo{winClaude, nil}}, freshClaude, false, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, cache, changed, _ := newWatchRig(t, tc.herdr, tc.recheck, tc.winLocal)
			svc.watch(watched{
				host:      tc.host,
				identity:  "cc1",
				kind:      tc.kind,
				shell:     hostshell.Shell{PaneID: "p1", HerdrSession: "s1"},
				logout:    tc.logout,
				fence:     ports.HostFence{HostID: tc.host, Generation: 1},
				credFile:  tc.credFile,
				startedAt: baseTime,
			})
			snap, _ := cache.Snapshot(tc.host)
			got := snap.Identities["cc1"].LoggedIn
			if tc.wantNil && got != nil {
				t.Fatalf("expected LoggedIn=nil, got %v", *got)
			}
			if !tc.wantNil && (got == nil || *got) {
				t.Fatalf("expected LoggedIn=false, got %v", got)
			}
			if *changed != tc.wantChange {
				t.Fatalf("HostChanged=%d, want %d", *changed, tc.wantChange)
			}
		})
	}
}

func TestAuthRefusesSeparateAgyAccountOnLocalWindows(t *testing.T) {
	prevPS := localPowerShell
	localPowerShell = true
	t.Cleanup(func() { localPowerShell = prevPS })

	hosts := h12Hosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}
	hosts.SetLive("local", 1)
	hosts.SetLive("m4p", 1)
	hosts.SetHome("local", t.TempDir())
	hosts.SetHome("m4p", "/home/u")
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
		fence, _ := hosts.Fence(context.Background(), ports.HostID(host))
		p := `C:\bin\agy.cmd`
		cache.Publish(context.Background(), hosts.FakeHostAuthority, host, tools.HostTools{
			Tools:     map[string]tools.ToolInfo{"agy": {Installed: true, Path: &p}},
			CheckedAt: "t",
		}, *fence)
	}
	svc, err := New(Deps{
		Hosts:   hosts,
		Shells:  shells,
		Clients: h12Clients{},
		Herdr:   h12Herdr{},
		Assist:  h12Assist{real: assist},
		Tools: tools.Deps{
			Exec: portstest.NewFakeHostExecPort(nil),
			Auth: hosts.FakeHostAuthority,
			Config: func(context.Context) []tools.Identity {
				return []tools.Identity{
					{Name: "ag0", Kind: "agy", Env: map[string]string{}},
					{Name: "agy", Kind: "agy", Env: map[string]string{}},
					{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "~/.agy-1"}},
				}
			},
			Cache: cache,
			Now:   func() string { return "NOW" },
		},
		Recheck:     &h12Recheck{},
		Prompts:     &h12Prompts{},
		HostChanged: func(context.Context, ports.HostFence) {},
		Detect:      func(string) {},
		Lifetime:    context.Background(),
		Now:         time.Now,
		Sleep:       func(context.Context, time.Duration) bool { return false },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, logout := range []bool{false, true} {
		_, err := svc.Auth(context.Background(), "local", "ag1", logout)
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.HTTPStatus() != http.StatusUnprocessableEntity || lc.Body["reason"] != "unsupported_on_windows" {
			t.Fatalf("ag1 logout=%v: got %v, want 422 unsupported_on_windows", logout, err)
		}
	}
	if opens, _, sent := shells.snapshot(); opens != 0 || len(sent) != 0 {
		t.Fatalf("expected no shell opened or typed for ag1, got opens=%d sent=%v", opens, sent)
	}
	for _, defName := range []string{"ag0", "agy"} {
		for _, logout := range []bool{false, true} {
			if _, err := svc.Auth(context.Background(), "local", defName, logout); err != nil {
				t.Fatalf("default %s logout=%v must succeed: %v", defName, logout, err)
			}
		}
	}
	if _, err := svc.Auth(context.Background(), "m4p", "ag1", false); err != nil {
		t.Fatalf("remote host must not be refused: %v", err)
	}
}
