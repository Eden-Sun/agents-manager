//go:build unix

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	outboxremote "github.com/Eden-Sun/agents-manager/godaemon/internal/outbox/remote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func doOutboxReq(h http.Handler, method, target, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
	req.Header.Set("X-AM-Token", token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestLiveRemoteOutbox(t *testing.T) {
	t.Run("replay_keeps_forward", func(t *testing.T) {
		replay := shadowCore(t, nil)
		const tok = "replay-outbox-tok"
		var forwarded int
		deps.Configure(deps.Deps{
			DB:         replay.conn,
			DataDir:    replay.opts.dataDir,
			UIToken:    auth.Fixed(tok),
			Standalone: true,
			Upstream: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				forwarded++
				w.WriteHeader(http.StatusTeapot)
			}),
		})
		t.Cleanup(deps.Reset)
		t.Setenv(deps.P2GroupsEnv, "outbox")
		seedProjectAndBot(t, replay, "p-rem", "far", "/tmp/p-rem", db.NewULID())
		var botID string
		if err := replay.conn.QueryRow(`SELECT id FROM bots WHERE project_id = 'p-rem'`).Scan(&botID); err != nil {
			t.Fatal(err)
		}
		h := routes.Handler(http.NotFoundHandler())
		if w := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/outbox", tok); w.Code != http.StatusTeapot || forwarded != 1 {
			t.Fatalf("replay remote outbox must forward: code=%d forwarded=%d", w.Code, forwarded)
		}
	})

	t.Run("remote_live", func(t *testing.T) {
		lab := remotelab.Start(t)
		const tok = "live-outbox-tok"
		c, h := setupLiveRemoteHarness(t, lab, tok)
		t.Setenv(deps.P2GroupsEnv, "core,misc,outbox")

		labHost := lab.HostCfg().Name
		remoteProj := filepath.Join(lab.Home, "proj-outbox")
		if err := os.MkdirAll(remoteProj, 0o755); err != nil {
			t.Fatal(err)
		}
		botID := db.NewULID()
		seedProjectAndBot(t, c, "p-rem", labHost, remoteProj, botID)

		remoteDir, ok := outboxremote.RemoteDir(lab.Home, c.instance, c.instance != "", botID)
		if !ok {
			t.Fatalf("RemoteDir failed for home=%q instance=%q bot=%q", lab.Home, c.instance, botID)
		}
		if err := os.MkdirAll(remoteDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(remoteDir, "report.txt"), []byte("remote outbox body"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(remoteDir, "chart.png"), []byte("pngdata"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(remoteDir, ".env"), []byte("SECRET=1"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(remoteDir, "secret.txt"), []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		wList := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/outbox", tok)
		if wList.Code != http.StatusOK {
			t.Fatalf("remote outbox list = %d %s", wList.Code, wList.Body.String())
		}
		var body struct {
			Dir       string `json:"dir"`
			TTLSecs   int64  `json:"ttl_secs"`
			Untrusted bool   `json:"untrusted"`
			Files     []struct {
				Name string `json:"name"`
			} `json:"files"`
		}
		if err := json.Unmarshal(wList.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Untrusted || body.TTLSecs != outbox.TTLSecs || len(body.Files) != 2 {
			t.Fatalf("unexpected list body: %+v raw=%s", body, wList.Body.String())
		}
		var names []string
		for _, f := range body.Files {
			names = append(names, f.Name)
		}
		joined := strings.Join(names, ",")
		if !strings.Contains(joined, "report.txt") || !strings.Contains(joined, "chart.png") {
			t.Fatalf("missing expected files: %v", names)
		}

		wFile := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=report.txt", tok)
		if wFile.Code != http.StatusOK || wFile.Body.String() != "remote outbox body" {
			t.Fatalf("GET file = %d %q %s", wFile.Code, wFile.Body.String(), wFile.Header())
		}
		if !strings.Contains(wFile.Header().Get("Content-Disposition"), "attachment") {
			t.Fatalf("expected attachment disposition, got %q", wFile.Header().Get("Content-Disposition"))
		}

		wInline := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=chart.png&inline=1", tok)
		if wInline.Code != http.StatusOK || wInline.Body.String() != "pngdata" || wInline.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("GET inline = %d %q csp=%q", wInline.Code, wInline.Body.String(), wInline.Header().Get("Content-Security-Policy"))
		}

		wSec := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=.env", tok)
		if wSec.Code != http.StatusNotFound {
			t.Fatalf("withheld .env must be 404, got %d %s", wSec.Code, wSec.Body.String())
		}
		wKey := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=secret.txt", tok)
		if wKey.Code != http.StatusNotFound {
			t.Fatalf("withheld key file must be 404, got %d %s", wKey.Code, wKey.Body.String())
		}

		wDel := doOutboxReq(h, http.MethodDelete, "/api/bots/"+botID+"/outbox/file?path=report.txt", tok)
		if wDel.Code != http.StatusNoContent {
			t.Fatalf("DELETE file = %d %s", wDel.Code, wDel.Body.String())
		}
		if _, err := os.Stat(filepath.Join(remoteDir, "report.txt")); !os.IsNotExist(err) {
			t.Fatalf("remote file not deleted: %v", err)
		}
		wDelGone := doOutboxReq(h, http.MethodDelete, "/api/bots/"+botID+"/outbox/file?path=report.txt", tok)
		if wDelGone.Code != http.StatusNotFound {
			t.Fatalf("DELETE missing file must be 404, got %d %s", wDelGone.Code, wDelGone.Body.String())
		}

		wImg := doOutboxReq(h, http.MethodGet, "/api/bots/"+botID+"/local-image?path=x.png", tok)
		if wImg.Code != http.StatusNotFound || !strings.Contains(wImg.Body.String(), `"what":"image"`) {
			t.Fatalf("remote local-image = %d %s", wImg.Code, wImg.Body.String())
		}

		ctx := context.Background()
		conn, ok := liveOutboxEnv{c: c}.HostConn(ctx, labHost)
		if !ok || !conn.IsConnected() {
			t.Fatal("expected connected HostConn")
		}
		if ok, errMsg, known := c.hosts.conns.mgr.Reconnect(ctx, labHost); !known || !ok {
			t.Fatalf("reconnect failed: ok=%v known=%v err=%s", ok, known, errMsg)
		}
		if conn.IsConnected() {
			t.Fatal("captured HostConn from old generation must no longer report connected")
		}
		if _, err := conn.ExecTimeout(ctx, "echo hi", 5); err == nil {
			t.Fatal("captured HostConn ExecTimeout from old generation must fail fence check")
		}
	})
}
