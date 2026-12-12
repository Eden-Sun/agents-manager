package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
)

type previewDrainEnv struct{ entered, release chan struct{} }

func (e *previewDrainEnv) Spawn(context.Context, string, string, string) (string, error) {
	close(e.entered)
	<-e.release
	return "pane-preview", nil
}
func (*previewDrainEnv) PaneAlive(context.Context, string) *bool    { v := true; return &v }
func (*previewDrainEnv) PaneTail(context.Context, string) string    { return "" }
func (*previewDrainEnv) ClosePane(context.Context, string) bool     { return true }
func (*previewDrainEnv) PortListening(context.Context, uint16) bool { return false }
func (*previewDrainEnv) PortState(context.Context, uint16) *bool    { return nil }
func (*previewDrainEnv) PortReleased(context.Context, uint16) bool  { return true }
func (*previewDrainEnv) ScanServers(context.Context, []string) ([]preview.ViteProc, bool) {
	return nil, true
}
func (*previewDrainEnv) PaneListeners(context.Context, string) ([]preview.Listener, bool) {
	return nil, false
}
func (*previewDrainEnv) RepoKey(context.Context, string) (preview.RepoKey, bool) {
	return preview.RepoKey{}, false
}

type previewDrainEnvs struct{ env *previewDrainEnv }

func (e previewDrainEnvs) ForRun(context.Context, db.Run) (preview.Env, error) { return e.env, nil }
func (e previewDrainEnvs) Fallback() preview.Env                               { return e.env }
func (e previewDrainEnvs) ForBot(context.Context, string) (preview.Env, bool)  { return e.env, true }
func (e previewDrainEnvs) Remote(string) preview.Env                           { return e.env }

func previewDrainRig(t *testing.T) (*core, *preview.Service, *previewDrainEnv) {
	t.Helper()
	c := shadowCore(t, func(o *options) { o.port = 18730 })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte("export default {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	wireExec(t, c, "INSERT INTO projects(id,path,label,host,created_at) VALUES('p1',?,'p','local','t')", dir)
	wireExec(t, c, "INSERT INTO bots(id,project_id,name,kind,hook_token,managed_by,created_at) VALUES('b1','p1','b1','claude','tok','user','t')")
	wireExec(t, c, "INSERT INTO runs(id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,started_at) VALUES('r1','b1','running','idle','ws','pane-bot','agent','test','t')")
	env := &previewDrainEnv{entered: make(chan struct{}), release: make(chan struct{})}
	svc, err := preview.New(preview.Deps{Store: c.store, Envs: previewDrainEnvs{env}, Proxy: c.preview.proxy, Events: c.preview.events, Settings: c.preview.settings, Lifetime: c.lifetime()})
	if err != nil {
		t.Fatal(err)
	}
	c.preview.service = svc
	return c, svc, env
}

func TestPreviewShutdownWaitsForRegistrationBeforeClosingDB(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, svc, env := previewDrainRig(t)
		result := make(chan error, 1)
		go func() { _, err := svc.Start(context.Background(), "b1", preview.StartReq{}); result <- err }()
		<-env.entered
		released := false
		defer func() {
			if !released {
				close(env.release)
				<-result
			}
		}()
		stopped := make(chan []string, 1)
		go func() { stopped <- c.shutdown(nil) }()
		<-c.state.Shutdown()
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("shutdown closed the database before registration")
		default:
		}
		if err := c.conn.PingContext(context.Background()); err != nil {
			t.Fatalf("database closed while operation active: %v", err)
		}
		if _, err := svc.Start(context.Background(), "b1", preview.StartReq{}); err == nil {
			t.Fatal("new operation accepted during shutdown")
		}
		close(env.release)
		released = true
		if err := <-result; err != nil {
			t.Fatalf("registration failed: %v", err)
		}
		if left := <-stopped; len(left) != 0 {
			t.Fatalf("unfinished tasks: %v", left)
		}
	})
}

func TestPreviewShutdownTimeoutLogsTheUnfinishedOperation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, svc, env := previewDrainRig(t)
		c.bgWait = time.Second
		var log bytes.Buffer
		c.log = slog.New(slog.NewTextHandler(&log, nil))
		result := make(chan error, 1)
		go func() { _, err := svc.Start(context.Background(), "b1", preview.StartReq{}); result <- err }()
		<-env.entered
		released := false
		defer func() {
			if !released {
				close(env.release)
				<-result
			}
		}()
		stopped := make(chan []string, 1)
		go func() { stopped <- c.shutdown(nil) }()
		left := <-stopped
		if !slices.Contains(left, "preview-operations") || !strings.Contains(log.String(), "preview-operations") || !strings.Contains(log.String(), "超過期限") {
			t.Fatalf("left=%v log=%s", left, log.String())
		}
		close(env.release)
		released = true
		<-result
		svc.Wait()
	})
}

func TestPreviewShutdownBudgetCoversOpenAndCleanup(t *testing.T) {
	if backgroundShutdownWait < 2*time.Minute+4*15*time.Second || backgroundShutdownWait > 3*time.Minute {
		t.Fatalf("preview shutdown budget = %s", backgroundShutdownWait)
	}
}
