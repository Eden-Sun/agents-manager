package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
)

func TestRemoteLiveStartSendStop(t *testing.T) {
	if os.Getenv("AGM_REMOTE_LIVE_CHILD") != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run", "^TestRemoteLiveStartSendStop$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), "AGM_REMOTE_LIVE_CHILD=1")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	runRemoteLiveStartSendStop(t)
}

func runRemoteLiveStartSendStop(t *testing.T) {
	opts := liveFixture(t)
	lab := remotelab.Start(t)
	hc := lab.HostCfg()
	project := lab.HomePath("remote-project")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	for kind, ver := range map[string]string{"claude": "2.1.0 (Claude Code)", "codex": "codex-cli 0.126.0"} {
		body := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo '" + ver + "'; exit 0; fi\ncat\n"
		if err := os.WriteFile(filepath.Join(lab.Bin, kind), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	received := make(chan string, 16)
	state := newFakeRemoteHerdrState(lab, func(a *fakeRemoteAgent, text string) {
		if a == nil || (a.Kind != "claude" && a.Kind != "codex") {
			return
		}
		cmd := exec.Command(filepath.Join(lab.Bin, a.Kind))
		cmd.Dir = project
		cmd.Stdin = strings.NewReader(text)
		b, err := cmd.Output()
		if err == nil {
			received <- a.Kind + ":" + string(b)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	port := freePort(t)
	saved := afterBuild
	built := make(chan *core, 1)
	var cfgErr error
	afterBuild = func(c *core) {
		parkCodexResetLoop(t, c)
		cfgErr = c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
			cfg.Hosts = append(cfg.Hosts, config.HostCfg{Name: hc.Name, SSH: hc.SSH, SSHPort: hc.SSHPort, SSHOpts: hc.SSHOpts, HerdrSession: hc.HerdrSession})
			id := "remote-test"
			p := config.NewProject(project, id)
			p.ID, p.Host, p.Bots = &id, &hc.Name, []config.BotCfg{}
			cfg.Projects = append(cfg.Projects, p)
			return nil
		})
		built <- c
	}
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--live", "--data-dir", opts.dataDir, "--port", strconv.Itoa(port)})
	}()
	var c *core
	select {
	case c = <-built:
	case err := <-done:
		cancel()
		afterBuild = saved
		t.Fatalf("assembly: %v", err)
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		afterBuild = saved
	}()
	if cfgErr != nil {
		t.Fatal(cfgErr)
	}
	if err := c.state.Startup.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	waitCond(t, 25*time.Second, "connected with both CLIs", func() bool {
		st, ok := c.hosts.conns.mgr.StatusOf(hc.Name)
		tools, _ := c.hosts.tools.Snapshot(hc.Name)
		return ok && st.Connected && tools.Tools["claude"].Installed && tools.Tools["codex"].Installed
	})
	tok, err := os.ReadFile(filepath.Join(opts.dataDir, "ui-token"))
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string, obj any) map[string]any {
		b, _ := json.Marshal(obj)
		req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/api/%s", port, path), bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-AM-Token", strings.TrimSpace(string(tok)))
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode/100 != 2 {
			t.Fatalf("%s: %d %v %v %v", path, res.StatusCode, out["error"], out["message"], out["reason"])
		}
		return out
	}
	for _, kind := range []string{"claude", "codex"} {
		body := map[string]any{"name": "remote-" + kind, "kind": kind, "autostart": false}
		if kind == "codex" {
			body["model"] = "gpt-5.5"
		}
		id, _ := post("projects/remote-test/bots", body)["bot_id"].(string)
		if id == "" {
			t.Fatal("no bot id")
		}
		path := "bots/" + id + "/"
		post(path+"start", map[string]any{})
		present := func() bool {
			state.mu.Lock()
			defer state.mu.Unlock()
			for _, a := range state.agents {
				if a.Env["AM_BOT_ID"] == id && a.Kind == kind {
					return true
				}
			}
			return false
		}
		waitCond(t, 25*time.Second, kind+" start", present)
		post(path+"prompt", map[string]string{"text": "hello-" + kind})
		select {
		case line := <-received:
			if !strings.HasPrefix(line, kind+":") || !strings.Contains(line, "hello-"+kind) {
				t.Fatal("wrong delivery", kind)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("no delivery", kind)
		}
		post(path+"stop", map[string]any{})
		waitCond(t, 20*time.Second, kind+" stop", func() bool { return !present() })
		t.Log(kind, "started, received prompt and stopped")
	}
}
