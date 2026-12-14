package hostbaseline

import (
	"context"
	"errors"
	"io/fs"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fakeAuthority struct {
	fence            ports.HostFence
	stale            atomic.Bool
	cancelAfterFirst func()
	cancelFired      atomic.Bool
}

func (f *fakeAuthority) PortMode() ports.Mode { return ports.ModeLive }
func (f *fakeAuthority) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	fc := f.fence
	return &fc, nil
}
func (f *fakeAuthority) CurrentFence(context.Context, ports.HostID) (*ports.HostFence, error) {
	fc := f.fence
	return &fc, nil
}
func (f *fakeAuthority) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if f.stale.Load() || fence.Generation != f.fence.Generation {
		return false, nil
	}
	if f.cancelAfterFirst != nil && !f.cancelFired.Swap(true) {
		f.cancelAfterFirst()
	}
	return true, nil
}
func (f *fakeAuthority) ClaimPublish(context.Context, ports.HostFence) (bool, error) {
	return true, nil
}
func (f *fakeAuthority) Home(context.Context, ports.HostFence) (string, error) { return "", nil }
func (f *fakeAuthority) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	current, err := f.IsCurrent(ctx, fence)
	if err != nil || !current {
		return false, err
	}
	return true, fn(ctx)
}
func (f *fakeAuthority) Resolve(ports.HostID) (hostexec.HostEntry, bool) {
	return hostexec.HostEntry{}, false
}

type fakeExec struct {
	calls   atomic.Int32
	respond func(cmd string) ports.ExecResult
}

func (f *fakeExec) PortMode() ports.Mode { return ports.ModeLive }
func (f *fakeExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	f.calls.Add(1)
	if f.respond != nil {
		return f.respond(cmd), nil
	}
	return ports.ExecResult{}, nil
}
func (f *fakeExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return nil
}
func (f *fakeExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, nil
}

type fakeStore struct{ cfg config.Config }

func (f fakeStore) Get() (config.Config, error) { return f.cfg, nil }

type fakeTasks struct{ calls atomic.Int32 }

func (f *fakeTasks) PortMode() ports.Mode { return ports.ModeLive }
func (f *fakeTasks) Go(_ context.Context, _ string, fn func(context.Context)) {
	f.calls.Add(1)
	go fn(context.Background())
}
func (f *fakeTasks) Wait() {}

func newTestService(t *testing.T, auth *fakeAuthority, exec ports.HostExecPort, tasks *fakeTasks, mode config.HostBaselineSyncMode, cache *baseline.Cache, auto *Auto, spawned *atomic.Int32) *Service {
	t.Helper()
	cfg := config.Config{HostBaseline: config.HostBaselineCfg{Sync: map[string]config.HostBaselineSyncMode{"local": mode}}}
	svc, err := New(Deps{
		Auth:            auth,
		Exec:            exec,
		Tools:           tools.NewCache(),
		Store:           fakeStore{cfg: cfg},
		Cache:           cache,
		Auto:            auto,
		Tasks:           tasks,
		NowRFC:          func() string { return time.Now().UTC().Format(time.RFC3339) },
		ToolsInstalled:  func(string) {},
		SpawnDetect:     func(string) { spawned.Add(1) },
		HostChanged:     func(context.Context, ports.HostFence) {},
		EmitHostChanged: func(context.Context, ports.HostFence) {},
		PushOpsAlert: func(context.Context, string, map[string]any) (bool, error) {
			return false, nil
		},
		ToolsJSON:      func(string, map[string]tools.ToolInfo) any { return nil },
		IdentitiesJSON: func(string, map[string]tools.IdentityInfo) any { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func seededCache() *baseline.Cache {
	cache := baseline.NewCache()
	cache.Put("local", baseline.Report{
		IssuesKnown: true,
		CheckedAt:   "2026-01-01T00:00:00Z",
		Issues:      []baseline.Issue{{ID: "codex.config.toml:features.hooks", Severity: baseline.Critical}},
	})
	return cache
}

func lcError(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want LcError, got %T %v", err, err)
	}
	return lc
}

func TestApplyAndRestoreWithStaleFenceReturnHostSuperseded(t *testing.T) {
	auth := &fakeAuthority{fence: ports.HostFence{HostID: "local", Generation: 7}}
	auth.stale.Store(true)
	exec := &fakeExec{}
	var spawned atomic.Int32
	svc := newTestService(t, auth, exec, &fakeTasks{}, config.HostBaselineAsk, seededCache(), NewAuto(), &spawned)
	ctx := context.Background()
	plan, err := svc.Plan(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	rev, _ := plan["plan_rev"].(string)
	if rev == "" {
		t.Fatalf("plan=%v", plan)
	}
	_, err = svc.Apply(ctx, "local", rev, nil)
	if lc := lcError(t, err); lc.Kind != ports.LcConflict || lc.Body["reason"] != "host_superseded" || lc.Body["host"] != "local" {
		t.Fatalf("apply stale fence: %+v", lc)
	}
	_, err = svc.Restore(ctx, "local", baseline.NewBackupID())
	if lc := lcError(t, err); lc.Kind != ports.LcConflict || lc.Body["reason"] != "host_superseded" {
		t.Fatalf("restore stale fence: %+v", lc)
	}
	if exec.calls.Load() != 0 {
		t.Fatalf("no script must run under a stale fence, calls=%d", exec.calls.Load())
	}
	if spawned.Load() != 0 {
		t.Fatalf("a superseded apply must not spawn a detect, spawns=%d", spawned.Load())
	}
}

func TestAfterDetectAlreadyCancelledDoesNothing(t *testing.T) {
	auth := &fakeAuthority{fence: ports.HostFence{HostID: "local", Generation: 7}}
	exec := &fakeExec{}
	tasks := &fakeTasks{}
	var spawned atomic.Int32
	auto := NewAuto()
	svc := newTestService(t, auth, exec, tasks, config.HostBaselineAuto, seededCache(), auto, &spawned)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.AfterDetect(ctx, "local", auth.fence, "2026-01-01T00:00:00Z")
	if st := auto.State("local"); st.Failures != 0 || st.Done || st.PlanRev != "" {
		t.Fatalf("a cancelled detect must not be recorded as a failure: %+v", st)
	}
	if exec.calls.Load() != 0 || tasks.calls.Load() != 0 || spawned.Load() != 0 {
		t.Fatalf("cancelled: exec=%d tasks=%d spawns=%d", exec.calls.Load(), tasks.calls.Load(), spawned.Load())
	}
}

func TestAfterDetectCancelledDuringRunStillCompletesWithoutFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	auth := &fakeAuthority{fence: ports.HostFence{HostID: "local", Generation: 7}, cancelAfterFirst: cancel}
	exec := &fakeExec{respond: func(string) ports.ExecResult {
		return ports.ExecResult{Stdout: "AM_BA begin\nAM_BA key 0 applied\nAM_BA backup\nAM_BA end\n"}
	}}
	var spawned atomic.Int32
	auto := NewAuto()
	svc := newTestService(t, auth, exec, &fakeTasks{}, config.HostBaselineAuto, seededCache(), auto, &spawned)
	svc.AfterDetect(ctx, "local", auth.fence, "2026-01-01T00:00:00Z")
	st := auto.State("local")
	if !st.Done || st.Failures != 0 {
		t.Fatalf("shutdown cancel during the run must not turn the apply into a recorded failure: %+v", st)
	}
	if exec.calls.Load() != 1 {
		t.Fatalf("exec calls=%d, want the started apply to run to completion", exec.calls.Load())
	}
}

func TestAfterDetectAppliesAndMarksDone(t *testing.T) {
	auth := &fakeAuthority{fence: ports.HostFence{HostID: "local", Generation: 7}}
	exec := &fakeExec{respond: func(string) ports.ExecResult {
		return ports.ExecResult{Stdout: "AM_BA begin\nAM_BA key 0 applied\nAM_BA backup\nAM_BA end\n"}
	}}
	var spawned atomic.Int32
	auto := NewAuto()
	svc := newTestService(t, auth, exec, &fakeTasks{}, config.HostBaselineAuto, seededCache(), auto, &spawned)
	svc.AfterDetect(context.Background(), "local", auth.fence, "2026-01-01T00:00:00Z")
	st := auto.State("local")
	if !st.Done || st.Failures != 0 {
		t.Fatalf("state=%+v", st)
	}
	if exec.calls.Load() != 1 {
		t.Fatalf("exec calls=%d, want 1", exec.calls.Load())
	}
	if spawned.Load() != 1 {
		t.Fatalf("a successful auto apply must respawn detect once, spawns=%d", spawned.Load())
	}
}

func TestRefreshToolsTriggersMuseLoginRefreshOnlyWhenLoggedIn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		login     string
		triggered bool
	}{
		{name: "logged in", login: "1", triggered: true},
		{name: "logged out", login: "0", triggered: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := "AM_PATH muse /fake/bin/muse\nAM_VER muse 1.2.3\nAM_LOGIN muse " + tc.login + "\nAM_LOGIN claude 0\nAM_LOGIN codex 0\nAM_LOGIN grok 0\nAM_LOGIN agy 0\nAM_TZ +0800\n"
			auth := &fakeAuthority{fence: ports.HostFence{HostID: "local", Generation: 7}}
			exec := &fakeExec{respond: func(string) ports.ExecResult {
				return ports.ExecResult{Stdout: out}
			}}
			var spawned atomic.Int32
			svc := newTestService(t, auth, exec, &fakeTasks{}, config.HostBaselineAsk, seededCache(), NewAuto(), &spawned)
			var refreshed []string
			svc.d.MuseLoginRefresh = func(_ context.Context, host string) {
				refreshed = append(refreshed, host)
			}
			if _, err := svc.RefreshTools(context.Background(), "local"); err != nil {
				t.Fatal(err)
			}
			if tc.triggered {
				if len(refreshed) != 1 || refreshed[0] != "local" {
					t.Fatalf("muse login refresh = %v, want [local]", refreshed)
				}
			} else if len(refreshed) != 0 {
				t.Fatalf("muse login refresh = %v, want none", refreshed)
			}
		})
	}
}
