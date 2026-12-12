//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
)

func remoteAttachmentPayload(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((i*131 + i/251) % 256)
	}
	out[0], out[1], out[2] = 0x00, 0xff, 0x1a
	return out
}

func TestLiveRemoteAttachmentBinaryCJKNameAndQuotedProjectPath(t *testing.T) {
	lab := remotelab.Start(t)
	labHost := lab.HostCfg().Name
	const tok = "remote-scen-tok"
	c, h := setupLiveRemoteHarness(t, lab, tok)

	remoteProj := filepath.Join(lab.Home, `proj with "quotes" and it's spaces`)
	if err := os.MkdirAll(remoteProj, 0o755); err != nil {
		t.Fatal(err)
	}
	seedProjectAndBot(t, c, "p-scen", labHost, remoteProj, "b-scen")

	payload := remoteAttachmentPayload(1<<20 + 4321)
	const cjkName = "附件 報告 (最終).bin"
	target := "/api/bots/b-scen/attachments?name=" + url.QueryEscape(cjkName)
	w := doAttachReq(h, http.MethodPost, target, tok, "application/octet-stream", payload)
	if w.Code != http.StatusOK {
		t.Fatalf("upload binary >1MB with CJK name: %d %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	id, _ := resp["id"].(string)
	path, _ := resp["path"].(string)
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("remote file bytes differ: len=%d err=%v", len(got), err)
	}
	if !bytes.HasPrefix([]byte(path), []byte(remoteProj)) {
		t.Fatalf("remote attachment escaped project dir: %s", path)
	}
	get := doAttachReq(h, http.MethodGet, "/api/attachments/"+id, tok, "", nil)
	if get.Code != http.StatusOK || !bytes.Equal(get.Body.Bytes(), payload) {
		t.Fatalf("GET binary attachment: %d len=%d", get.Code, get.Body.Len())
	}
}

func TestLiveRemoteConfigChangeBumpsHostGenerationAndRefusesOldFence(t *testing.T) {
	lab := remotelab.Start(t)
	labHost := lab.HostCfg().Name
	const tok = "remote-gen-tok"
	c, _ := setupLiveRemoteHarness(t, lab, tok)
	ctx := context.Background()

	oldFence, err := c.hosts.auth.Fence(ctx, labHost)
	if err != nil || oldFence == nil {
		t.Fatalf("fence before config change: %v", err)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		for i := range cfg.Hosts {
			if cfg.Hosts[i].Name == labHost {
				cfg.Hosts[i].SSHOpts = append(append([]string(nil), cfg.Hosts[i].SSHOpts...), "-o", "ServerAliveInterval=5")
				return nil
			}
		}
		t.Fatalf("lab host %s missing from config", labHost)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := recoverStep(t, c, "hosts-apply-config").run(ctx); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if ok, msg, known := c.hosts.conns.mgr.WaitFor(waitCtx, labHost); !known || !ok {
		t.Fatalf("reconnect after config change: ok=%v known=%v err=%s", ok, known, msg)
	}

	newFence, err := c.hosts.auth.Fence(ctx, labHost)
	if err != nil || newFence == nil || newFence.Generation == oldFence.Generation {
		t.Fatalf("config change did not advance host generation: old=%+v new=%+v err=%v", oldFence, newFence, err)
	}
	marker := filepath.Join(lab.Home, "config-stale-ran")
	if _, err := c.rt.HostExec.Exec(ctx, *oldFence, "touch "+marker, nil); err == nil {
		t.Fatal("stale fence executed after config change")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("stale command ran on the repointed host: %v", err)
	}
	if res, err := c.rt.HostExec.Exec(ctx, *newFence, "true", nil); err != nil || res.ExitCode != 0 {
		t.Fatalf("current fence refused after config change: %+v %v", res, err)
	}
}
