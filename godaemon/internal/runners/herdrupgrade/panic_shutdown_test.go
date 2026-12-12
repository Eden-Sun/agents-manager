package herdrupgrade

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

type huFakeOps struct {
	downloadErr   error
	downloadPanic bool
	verifyErr     error
	swapCalls     int
	panicSwapCall int
}

func (o *huFakeOps) InstallPath(context.Context, string) (string, error) {
	return "/install/herdr", nil
}

func (o *huFakeOps) CLIPath(context.Context, string) (string, bool, error) {
	return "/install/herdr-cli", true, nil
}

func (o *huFakeOps) Staging(context.Context, string) (string, error) { return "/staging/herdr", nil }
func (o *huFakeOps) Cleanup(context.Context, string) error           { return nil }
func (o *huFakeOps) Download(ctx context.Context, _, _ string) error {
	if o.downloadPanic {
		panic("download boom")
	}
	if errors.Is(o.downloadErr, context.Canceled) {
		return ctx.Err()
	}
	return o.downloadErr
}
func (o *huFakeOps) VerifyDownload(ctx context.Context, _, _ string) error {
	if errors.Is(o.verifyErr, context.Canceled) {
		return ctx.Err()
	}
	return o.verifyErr
}
func (o *huFakeOps) PreflightRestart(context.Context, string, string) error { return nil }
func (o *huFakeOps) BinaryVersion(_ context.Context, path string) (string, error) {
	if strings.Contains(path, "staging") {
		return "0.9.3", nil
	}
	return "0.9.0", nil
}
func (o *huFakeOps) Swap(_ context.Context, _, install, from string) (string, error) {
	o.swapCalls++
	if o.panicSwapCall > 0 && o.swapCalls == o.panicSwapCall {
		panic("swap boom")
	}
	return "/backup/" + filepath.Base(install) + "." + from, nil
}
func (o *huFakeOps) SwapOutcomeUncertain() bool { return false }
func (o *huFakeOps) Rollback(context.Context, string, string) error {
	return nil
}
func (o *huFakeOps) RestartServer(context.Context, string) error { return nil }

type huFakeWindows struct {
	opened *Window
	closed []Window
	actors []string
}

func (w *huFakeWindows) OpenAs(context.Context, int64, string, string) (*Window, error) {
	win := &Window{OpenedAt: "t0", Until: "t1", OpenedBy: windowActor}
	w.opened = win
	return win, nil
}

func (w *huFakeWindows) CloseAs(_ context.Context, win Window, actor string, _ *string) ([]string, error) {
	w.closed = append(w.closed, win)
	w.actors = append(w.actors, actor)
	return nil, nil
}

type huFakeHosts struct{}

func (huFakeHosts) IsSharedHost(context.Context, string) bool { return false }
func (huFakeHosts) SessionForHost(string) (string, bool)      { return "sess", true }

type huFakeUpstream struct{}

func (huFakeUpstream) BehindTargetForHost(string, string) (string, bool) { return "0.9.3", true }
func (huFakeUpstream) NoteInstalled(context.Context, upstreamupdate.Emitter, string, string, string) {
}

type huFakeBots struct{}

func (huFakeBots) RestartBotResumeNative(context.Context, ports.BotID) (ports.RunID, error) {
	return "run-1", nil
}
func (huFakeBots) RelayToParent(context.Context, ports.BotID, string, string) error { return nil }

type huFakePing struct{}

func (huFakePing) PingHost(context.Context, string) (herdr.Pong, error) {
	return herdr.Pong{Version: "0.9.3", Protocol: 1}, nil
}

type huSyncTasks struct {
	cancelFirst bool
}

func (huSyncTasks) PortMode() ports.Mode { return ports.ModeReplay }
func (t huSyncTasks) Go(ctx context.Context, _ string, fn func(context.Context)) {
	if t.cancelFirst {
		c, cancel := context.WithCancel(ctx)
		cancel()
		fn(c)
		return
	}
	fn(ctx)
}
func (huSyncTasks) Wait() {}

type huEmitted struct {
	kind    string
	payload map[string]any
}

func huStore(t *testing.T) *db.CoreStore {
	t.Helper()
	live, _ := testdb.Fresh(t, "")
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func huService(t *testing.T, ops *huFakeOps, tasks huSyncTasks) (*Service, *huFakeWindows, *[]huEmitted) {
	t.Helper()
	windows := &huFakeWindows{}
	emitted := &[]huEmitted{}
	svc, err := New(Deps{
		Store:    huStore(t),
		Registry: NewRegistry(),
		Windows:  windows,
		Hosts:    huFakeHosts{},
		Upstream: huFakeUpstream{},
		OpsFor: func(context.Context, string) (Ops, bool) {
			return ops, true
		},
		Bots:           huFakeBots{},
		Ping:           huFakePing{},
		RefreshVersion: func(context.Context, string) {},
		Emit: func(_ context.Context, kind string, payload any) error {
			if m, ok := payload.(map[string]any); ok {
				*emitted = append(*emitted, huEmitted{kind: kind, payload: m})
			}
			return nil
		},
		Tasks:   tasks,
		Clock:   portstest.NewFakeClock(0),
		DataDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, windows, emitted
}

func huDone(t *testing.T, emitted *[]huEmitted) map[string]any {
	t.Helper()
	for _, e := range *emitted {
		if e.kind == EventDone {
			return e.payload
		}
	}
	t.Fatalf("no %s emitted: %+v", EventDone, *emitted)
	return nil
}

func huStart(t *testing.T, svc *Service) {
	t.Helper()
	target := "0.9.3"
	if _, err := svc.Start(context.Background(), "local", &target); err != nil {
		t.Fatal(err)
	}
}

func TestHU14PanicAfterWindowClosesWindowEmitsDoneAndReleases(t *testing.T) {
	ops := &huFakeOps{panicSwapCall: 2}
	svc, windows, emitted := huService(t, ops, huSyncTasks{})
	huStart(t, svc)
	if len(windows.closed) != 1 {
		t.Fatalf("window closes = %d, want the one this update opened closed once", len(windows.closed))
	}
	if windows.closed[0].OpenedAt != "t0" || windows.actors[0] != windowActor {
		t.Fatalf("closed window %+v actor %q, want own window by %q", windows.closed[0], windows.actors[0], windowActor)
	}
	done := huDone(t, emitted)
	if done["ok"] != false {
		t.Fatalf("done ok = %v, want false after panic", done["ok"])
	}
	detail, _ := done["detail"].(string)
	if !strings.Contains(detail, "/backup/herdr.0.9.0") {
		t.Fatalf("done detail = %q, want the swapped backup path", detail)
	}
	if list := svc.d.Registry.RunningList(); len(list) != 0 {
		t.Fatalf("registry still holds %v after panic, want slot released", list)
	}
}

func TestHU14PanicBeforeWindowDoesNotCloseAnyWindow(t *testing.T) {
	ops := &huFakeOps{downloadPanic: true}
	svc, windows, emitted := huService(t, ops, huSyncTasks{})
	huStart(t, svc)
	if windows.opened != nil {
		t.Fatal("window opened before download panic, want none")
	}
	if len(windows.closed) != 0 {
		t.Fatalf("closed windows = %v, want none closed on its behalf", windows.closed)
	}
	done := huDone(t, emitted)
	if done["ok"] != false {
		t.Fatalf("done ok = %v, want false after panic", done["ok"])
	}
	if detail, _ := done["detail"].(string); !strings.Contains(detail, "download boom") {
		t.Fatalf("done detail = %q, want panic text", detail)
	}
	if list := svc.d.Registry.RunningList(); len(list) != 0 {
		t.Fatalf("registry still holds %v after panic", list)
	}
}

func TestHU15ShutdownDuringDownloadUsesShutdownNote(t *testing.T) {
	cases := []struct {
		name       string
		ops        *huFakeOps
		wantReason string
	}{
		{"download cancelled", &huFakeOps{downloadErr: context.Canceled}, "download_failed"},
		{"verify cancelled", &huFakeOps{verifyErr: context.Canceled}, "checksum_mismatch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, emitted := huService(t, tc.ops, huSyncTasks{cancelFirst: true})
			huStart(t, svc)
			done := huDone(t, emitted)
			if done["reason"] != tc.wantReason {
				t.Fatalf("reason = %v, want %s", done["reason"], tc.wantReason)
			}
			if done["detail"] != shutdownNote {
				t.Fatalf("detail = %v, want shutdownNote %q", done["detail"], shutdownNote)
			}
		})
	}
	t.Run("real download failure keeps its error", func(t *testing.T) {
		svc, _, emitted := huService(t, &huFakeOps{downloadErr: errors.New("network unreachable")}, huSyncTasks{})
		huStart(t, svc)
		done := huDone(t, emitted)
		if done["reason"] != "download_failed" {
			t.Fatalf("reason = %v, want download_failed", done["reason"])
		}
		if detail, _ := done["detail"].(string); !strings.Contains(detail, "network unreachable") || strings.Contains(detail, "正在關閉") {
			t.Fatalf("detail = %q, want the real download error", detail)
		}
	})
}
