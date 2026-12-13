//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func setupLiveRemoteHarness(t *testing.T, lab *remotelab.Lab, token string) (*core, http.Handler) {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	if c.instance == "" {
		t.Fatal("isolated lab harness must have non-empty instance slug")
	}
	t.Cleanup(func() {
		if slug := c.instance; slug != "" {
			_ = os.RemoveAll(hosts.ShortDir(slug, true))
		}
	})
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(func() { c.state.Stop(); c.state.Wait() })
	t.Cleanup(releaseRouteRuntimes)

	home := t.TempDir()
	t.Setenv("HOME", home)
	c.rt = newRuntimeSet(c)
	closeMaintenanceOnCleanup(t, c)
	keepLiveHTTPOffline(c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}

	deps.Configure(deps.Deps{
		DB:         c.conn,
		DataDir:    c.dataRoot(),
		UIToken:    auth.Fixed(token),
		Standalone: true,
		Upstream:   http.NotFoundHandler(),
	})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core,misc")

	if lab != nil {
		ctx := context.Background()
		runCtx, cancelRun := context.WithCancel(ctx)
		go c.hosts.conns.mgr.Run(runCtx)
		t.Cleanup(func() {
			cancelRun()
			c.hosts.conns.mgr.Shutdown()
		})
		hc := lab.HostCfg()
		if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
			cfg.Hosts = append(cfg.Hosts, config.HostCfg{
				Name:         hc.Name,
				SSH:          hc.SSH,
				SSHPort:      hc.SSHPort,
				SSHOpts:      hc.SSHOpts,
				HerdrSession: hc.HerdrSession,
				RemotePath:   hc.RemotePath,
			})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		c.hosts.conns.mgr.Apply([]hosts.HostCfg{hc})
		waitCtx, cancelWait := context.WithTimeout(ctx, 20*time.Second)
		defer cancelWait()
		ok, errMsg, known := c.hosts.conns.mgr.WaitFor(waitCtx, hc.Name)
		if !known || !ok {
			t.Fatalf("connect lab host %s: ok=%v known=%v err=%s", hc.Name, ok, known, errMsg)
		}
	}
	return c, routes.Handler(http.NotFoundHandler())
}

func seedProjectAndBot(t *testing.T, c *core, projectID, host, projectPath, botID string) {
	t.Helper()
	now := "2026-12-12T00:00:00Z"
	if _, err := c.conn.Exec(
		`INSERT INTO projects (id, path, label, host, created_at) VALUES (?,?,?,?,?)`,
		projectID, projectPath, projectID, host, now,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.Exec(
		`INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,?,?,?,?,?)`,
		botID, projectID, botID, "claude", "hk-"+botID, now,
	); err != nil {
		t.Fatal(err)
	}
}

func doAttachReq(h http.Handler, method, target, token, contentType string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1"+target, bytes.NewReader(body))
	req.Header.Set("X-AM-Token", token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestLiveAttachmentsLocalAndRemote(t *testing.T) {
	t.Run("replay_keeps_shadow", func(t *testing.T) {
		replay := shadowCore(t, nil)
		const tok = "replay-attach-tok"
		deps.Configure(deps.Deps{
			DB:         replay.conn,
			DataDir:    replay.opts.dataDir,
			UIToken:    auth.Fixed(tok),
			Standalone: true,
			Upstream:   http.NotFoundHandler(),
		})
		t.Cleanup(deps.Reset)
		t.Setenv(deps.P2GroupsEnv, "core,misc")
		realProj := t.TempDir()
		seedProjectAndBot(t, replay, "p-loc", "local", realProj, "b-loc")
		seedProjectAndBot(t, replay, "p-rem", "far", "/tmp/remote-proj", "b-rem")
		h := routes.Handler(http.NotFoundHandler())

		if m, ok := replay.api.runtime.Attach.(ports.ModeMarker); !ok || m.PortMode() != ports.ModeReplay {
			t.Fatalf("replay Attach mode = %v ok=%v", m, ok)
		}
		wRemote := doAttachReq(h, http.MethodPost, "/api/bots/b-rem/attachments?name=a.png", tok, "image/png", []byte("png"))
		if wRemote.Code != 502 || !strings.Contains(wRemote.Body.String(), "is not configured") {
			t.Fatalf("replay remote must refuse: %d %s", wRemote.Code, wRemote.Body.String())
		}
		wLocal := doAttachReq(h, http.MethodPost, "/api/bots/b-loc/attachments?name=a.png", tok, "image/png", []byte("png"))
		if wLocal.Code != 200 {
			t.Fatalf("replay local failed: %d %s", wLocal.Code, wLocal.Body.String())
		}
		if _, err := os.Stat(filepath.Join(realProj, ".agents-manager")); !os.IsNotExist(err) {
			t.Fatalf("replay must not touch real project dir: %v", err)
		}
	})

	t.Run("local_and_remote_live", func(t *testing.T) {
		lab := remotelab.Start(t)
		const tok = "live-attach-tok"
		c, h := setupLiveRemoteHarness(t, lab, tok)

		localProj := t.TempDir()
		seedProjectAndBot(t, c, "p-loc", "local", localProj, "b-loc")

		wLoc := doAttachReq(h, http.MethodPost, "/api/bots/b-loc/attachments?name=pic.png", tok, "image/png", []byte("local-png-bytes"))
		if wLoc.Code != 200 {
			t.Fatalf("local upload failed: %d %s", wLoc.Code, wLoc.Body.String())
		}
		var locResp map[string]any
		if err := json.Unmarshal(wLoc.Body.Bytes(), &locResp); err != nil {
			t.Fatal(err)
		}
		locPath, _ := locResp["path"].(string)
		locID, _ := locResp["id"].(string)
		gotLoc, err := os.ReadFile(locPath)
		if err != nil || string(gotLoc) != "local-png-bytes" {
			t.Fatalf("local file read = %q %v", string(gotLoc), err)
		}
		if gi, err := os.ReadFile(filepath.Join(localProj, ".agents-manager", "attachments", ".gitignore")); err != nil || string(gi) != "*\n" {
			t.Fatalf("local .gitignore = %q %v", string(gi), err)
		}
		wGetLoc := doAttachReq(h, http.MethodGet, "/api/attachments/"+locID, tok, "", nil)
		if wGetLoc.Code != 200 || wGetLoc.Body.String() != "local-png-bytes" {
			t.Fatalf("GET local attachment = %d %q", wGetLoc.Code, wGetLoc.Body.String())
		}

		symLocalProj := t.TempDir()
		escapeDir := t.TempDir()
		if err := os.Symlink(escapeDir, filepath.Join(symLocalProj, ".agents-manager")); err != nil {
			t.Fatal(err)
		}
		seedProjectAndBot(t, c, "p-sym", "local", symLocalProj, "b-sym")
		if wSym := doAttachReq(h, http.MethodPost, "/api/bots/b-sym/attachments?name=evil.txt", tok, "text/plain", []byte("x")); wSym.Code == 200 {
			t.Fatalf("symlink local upload must fail: %d %s", wSym.Code, wSym.Body.String())
		}

		labHost := lab.HostCfg().Name
		remoteProj := filepath.Join(lab.Home, "proj-ok")
		if err := os.MkdirAll(remoteProj, 0o755); err != nil {
			t.Fatal(err)
		}
		seedProjectAndBot(t, c, "p-rem", labHost, remoteProj, "b-rem")

		wRem := doAttachReq(h, http.MethodPost, "/api/bots/b-rem/attachments?name=report.txt", tok, "text/plain", []byte("remote-payload"))
		if wRem.Code != 200 {
			t.Fatalf("remote upload failed: %d %s", wRem.Code, wRem.Body.String())
		}
		var remResp map[string]any
		if err := json.Unmarshal(wRem.Body.Bytes(), &remResp); err != nil {
			t.Fatal(err)
		}
		remID, _ := remResp["id"].(string)
		remPath, _ := remResp["path"].(string)
		gotRem, err := os.ReadFile(remPath)
		if err != nil || string(gotRem) != "remote-payload" {
			t.Fatalf("remote uploaded file = %q %v", string(gotRem), err)
		}
		if gi, err := os.ReadFile(filepath.Join(remoteProj, ".agents-manager", "attachments", ".gitignore")); err != nil || string(gi) != "*\n" {
			t.Fatalf("remote .gitignore = %q %v", string(gi), err)
		}
		wGetRem := doAttachReq(h, http.MethodGet, "/api/attachments/"+remID, tok, "", nil)
		if wGetRem.Code != 200 || wGetRem.Body.String() != "remote-payload" {
			t.Fatalf("GET remote attachment = %d %q", wGetRem.Code, wGetRem.Body.String())
		}

		remoteSymProj := filepath.Join(lab.Home, "proj-sym")
		if err := os.MkdirAll(remoteSymProj, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(escapeDir, filepath.Join(remoteSymProj, ".agents-manager")); err != nil {
			t.Fatal(err)
		}
		seedProjectAndBot(t, c, "p-rsym", labHost, remoteSymProj, "b-rsym")
		if wRSym := doAttachReq(h, http.MethodPost, "/api/bots/b-rsym/attachments?name=bad.txt", tok, "text/plain", []byte("bad")); wRSym.Code == 200 {
			t.Fatalf("remote symlink upload must fail: %d %s", wRSym.Code, wRSym.Body.String())
		}
		if entries, err := os.ReadDir(filepath.Join(c.dataRoot(), "attachments", "b-rsym")); err == nil && len(entries) != 0 {
			t.Fatalf("failed remote upload left local staging files: %v", entries)
		}
		var failedState string
		if err := c.conn.QueryRow(`SELECT state FROM attachments WHERE bot_id = 'b-rsym'`).Scan(&failedState); err != nil || failedState != "failed" {
			t.Fatalf("failed remote upload DB state = %q %v", failedState, err)
		}

		ctx := context.Background()
		oldFence, err := c.hosts.auth.Fence(ctx, labHost)
		if err != nil || oldFence == nil {
			t.Fatalf("old fence: %v %v", oldFence, err)
		}
		ok, errMsg, known := c.hosts.conns.mgr.Reconnect(ctx, labHost)
		if !known || !ok {
			t.Fatalf("reconnect host: ok=%v known=%v err=%s", ok, known, errMsg)
		}
		newFence, err := c.hosts.auth.Fence(ctx, labHost)
		if err != nil || newFence == nil || newFence.Generation <= oldFence.Generation {
			t.Fatalf("generation did not advance: old=%+v new=%+v err=%v", oldFence, newFence, err)
		}
		staleMarker := filepath.Join(lab.Home, "stale-attach-marker")
		if _, err := c.rt.HostExec.Exec(ctx, *oldFence, "touch "+hosts.SHQuote(staleMarker), nil); err == nil {
			t.Fatal("stale fence after reconnect must fail")
		}
		if _, err := os.Stat(staleMarker); !os.IsNotExist(err) {
			t.Fatalf("stale fence touched replaced host: %v", err)
		}
	})
}
