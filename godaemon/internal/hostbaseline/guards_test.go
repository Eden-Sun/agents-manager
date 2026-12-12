package hostbaseline

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	guardCheckedAt = "2026-01-01T00:00:00Z"
	guardApplied   = "AM_BA begin\nAM_BA key 0 applied\nAM_BA backup\nAM_BA end\n"
)

type guardExec struct {
	calls atomic.Int32
	out   string
	err   error
}

func (g *guardExec) PortMode() ports.Mode { return ports.ModeLive }
func (g *guardExec) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	g.calls.Add(1)
	return ports.ExecResult{Stdout: g.out}, g.err
}
func (g *guardExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.ErrUnsupported
}
func (g *guardExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.ErrUnsupported
}

type guardRig struct {
	t       *testing.T
	svc     *Service
	exec    *guardExec
	auth    *fakeAuthority
	tasks   *fakeTasks
	auto    *Auto
	spawned atomic.Int32
}

func newGuardRig(t *testing.T, mode config.HostBaselineSyncMode) *guardRig {
	t.Helper()
	linux := "Linux"
	cache := baseline.NewCache()
	cache.Put("local", baseline.Report{IssuesKnown: true, OS: &linux, CheckedAt: guardCheckedAt, Issues: []baseline.Issue{
		{ID: "codex.config.toml:features.hooks", Severity: baseline.Critical},
		{ID: "tool.jq", Severity: baseline.Critical},
	}})
	g := &guardRig{t: t, exec: &guardExec{out: guardApplied}, auto: NewAuto(), tasks: &fakeTasks{},
		auth: &fakeAuthority{fence: ports.HostFence{HostID: "local", Generation: 7}}}
	g.svc = newTestService(t, g.auth, g.exec, g.tasks, mode, cache, g.auto, &g.spawned)
	return g
}

func (g *guardRig) rev() string {
	g.t.Helper()
	plan, err := g.svc.Plan(context.Background(), "local")
	if err != nil {
		g.t.Fatal(err)
	}
	return plan["plan_rev"].(string)
}

func (g *guardRig) refused(err error, kind ports.LcErrorKind, reason string) *ports.LcError {
	g.t.Helper()
	lc := lcError(g.t, err)
	if lc.Kind != kind || lc.Body["reason"] != reason {
		g.t.Errorf("要 %s，得到 %+v", reason, lc)
	}
	if n := g.exec.calls.Load(); n != 0 {
		g.t.Errorf("%s 仍送出 %d 次腳本", reason, n)
	}
	return lc
}

func TestAManualApplyIsRefusedBeforeItReachesTheHost(t *testing.T) {
	ctx := context.Background()
	for mode, reason := range map[config.HostBaselineSyncMode]string{
		config.HostBaselineOff: "sync_disabled", config.HostBaselineInvalid: "sync_disabled", config.HostBaselineAuto: "auto_owns_sync",
	} {
		g := newGuardRig(t, mode)
		_, err := g.svc.Apply(ctx, "local", g.rev(), nil)
		g.refused(err, ports.LcConflict, reason)
	}

	g := newGuardRig(t, config.HostBaselineAsk)
	_, err := g.svc.Apply(ctx, "local", "not-the-rev", nil)
	if lc := g.refused(err, ports.LcConflict, "plan_outdated"); lc.Body["plan_rev"] != g.rev() {
		t.Errorf("body = %v", lc.Body)
	}
	_, err = g.svc.Apply(ctx, "local", g.rev(), &[]string{"tool.jq"})
	if lc := g.refused(err, ports.LcBadValue, "not_fixable"); lc.Body["id"] != "tool.jq" {
		t.Errorf("body = %v", lc.Body)
	}
}

func TestManualAndAutomaticSyncShareOneHostLock(t *testing.T) {
	ctx := context.Background()
	g := newGuardRig(t, config.HostBaselineAsk)
	held := g.auto.HostLock("local")
	held.Lock()
	_, err := g.svc.Apply(ctx, "local", g.rev(), nil)
	g.refused(err, ports.LcConflict, "sync_busy")
	_, err = g.svc.Restore(ctx, "local", baseline.NewBackupID())
	g.refused(err, ports.LcConflict, "sync_busy")
	held.Unlock()
	if _, err := g.svc.Apply(ctx, "local", g.rev(), nil); err != nil || g.exec.calls.Load() != 1 {
		t.Errorf("鎖放開後：%v，腳本 %d 次", err, g.exec.calls.Load())
	}

	g = newGuardRig(t, config.HostBaselineAuto)
	held = g.auto.HostLock("local")
	held.Lock()
	g.svc.AfterDetect(ctx, "local", g.auth.fence, guardCheckedAt)
	if n := g.exec.calls.Load(); n != 0 {
		t.Errorf("鎖被占住，自動補齊仍送出 %d 次腳本", n)
	}
	held.Unlock()
	g.svc.AfterDetect(ctx, "local", g.auth.fence, guardCheckedAt)
	if n := g.exec.calls.Load(); n != 1 {
		t.Errorf("鎖放開後自動補齊送出 %d 次腳本", n)
	}
}

func TestAutomaticSyncOnlyActsOnItsOwnDetectAndOnlyInAutoMode(t *testing.T) {
	for _, tc := range []struct {
		name, checkedAt string
		mode            config.HostBaselineSyncMode
		calls           int32
	}{
		{"關閉", guardCheckedAt, config.HostBaselineOff, 0},
		{"手動", guardCheckedAt, config.HostBaselineAsk, 0},
		{"報告已被別次偵測換掉", "1999-01-01T00:00:00Z", config.HostBaselineAuto, 0},
		{"自動", guardCheckedAt, config.HostBaselineAuto, 1},
	} {
		g := newGuardRig(t, tc.mode)
		for range 2 {
			g.svc.AfterDetect(context.Background(), "local", g.auth.fence, tc.checkedAt)
		}
		if n := g.exec.calls.Load(); n != tc.calls {
			t.Errorf("%s：送出 %d 次腳本，要 %d", tc.name, n, tc.calls)
		}
	}
}

func TestAFailingAutomaticSyncRetriesTwiceThenGivesUp(t *testing.T) {
	for name, exec := range map[string]struct {
		out string
		err error
	}{
		"腳本起不來":  {err: errors.New("boom")},
		"輸出被截斷":  {out: "AM_BA begin\nAM_BA key 0 applied\n"},
		"有一項沒寫進": {out: "AM_BA begin\nAM_BA key 0 skipped write_failed\nAM_BA end\n"},
		"備份失敗":   {out: "AM_BA begin\nAM_BA error backup_failed\nAM_BA key 0 applied\nAM_BA end\n"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newGuardRig(t, config.HostBaselineAuto)
				g.exec.out, g.exec.err = exec.out, exec.err
				begin := time.Now()
				var mu sync.Mutex
				var ranAt, retriedAt []time.Duration
				note := func(at *[]time.Duration) {
					mu.Lock()
					defer mu.Unlock()
					*at = append(*at, time.Since(begin))
				}
				detect := func() {
					before := g.exec.calls.Load()
					g.svc.AfterDetect(context.Background(), "local", g.auth.fence, guardCheckedAt)
					if g.exec.calls.Load() != before {
						note(&ranAt)
					}
				}
				g.svc.d.SpawnDetect = func(string) {
					note(&retriedAt)
					detect()
				}
				detect()
				detect()
				time.Sleep(24 * time.Hour)
				detect()
				synctest.Wait()
				mu.Lock()
				defer mu.Unlock()
				if want := []time.Duration{0, 5 * time.Minute, 35 * time.Minute}; !slices.Equal(ranAt, want) {
					t.Errorf("腳本在 %v 執行，要 %v", ranAt, want)
				}
				if want := []time.Duration{5 * time.Minute, 35 * time.Minute}; !slices.Equal(retriedAt, want) {
					t.Errorf("重試在 %v，要 %v", retriedAt, want)
				}
				if st := g.auto.State("local"); st.Done || st.Failures != MaxFailures {
					t.Errorf("state = %+v", st)
				}
			})
		})
	}
}
