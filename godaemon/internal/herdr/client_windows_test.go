package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

var pipeSeq atomic.Uint64

func fakePipeServer(t *testing.T, handle func(conn net.Conn, req fakeReq)) (string, string) {
	t.Helper()
	name := fmt.Sprintf("am-wp3-%d-%d", os.Getpid(), pipeSeq.Add(1))
	address := pipePrefix + name
	ln, err := winio.ListenPipe(address, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err != nil {
					return
				}
				var req fakeReq
				if err := json.Unmarshal([]byte(line), &req); err != nil {
					return
				}
				handle(conn, req)
			}()
		}
	}()
	return name, address
}

func TestPipePingAgentListAndSubscribe(t *testing.T) {
	plain, address := fakePipeServer(t, func(conn net.Conn, req fakeReq) {
		switch req.Method {
		case "ping":
			replyOK(conn, req.ID, map[string]any{"version": "0.9.5", "protocol": 22})
		case "agent.list":
			replyOK(conn, req.ID, map[string]any{"agents": []map[string]any{{"pane_id": "p1", "workspace_id": "w1", "tab_id": "t1", "agent_status": "idle"}}})
		case "events.subscribe":
			replyOK(conn, req.ID, map[string]any{"type": "ok"})
			writeLine(conn, map[string]any{"event": "fixture", "data": map[string]any{}})
		default:
			replyErr(conn, req.ID, "unknown_method", req.Method)
		}
	})

	ctx := context.Background()
	pong, err := NewClient(plain).PingContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pong.Version != "0.9.5" || pong.Protocol != 22 {
		t.Fatalf("pong = %+v", pong)
	}

	agents, err := NewClient(address).AgentListContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].PaneID != "p1" {
		t.Fatalf("agents = %+v", agents)
	}

	sub, err := NewClient(address).Subscribe(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	select {
	case ev, ok := <-sub.C:
		if !ok || ev.Event != "fixture" {
			t.Fatalf("event = %+v, %v", ev, ok)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fixture event")
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			os.Setenv(key, old)
		}
	})
}

func TestSessionSocketWindowsPaths(t *testing.T) {
	unsetEnv(t, "HERDR_SOCKET_PATH")
	unsetEnv(t, "XDG_CONFIG_HOME")
	t.Setenv("APPDATA", `C:\Users\u\AppData\Roaming`)
	if got := SessionSocket("", "default"); got != `C:\Users\u\AppData\Roaming\herdr\herdr.sock` {
		t.Fatalf("default = %q", got)
	}
	if got := SessionSocket("ignored", "dev"); got != `C:\Users\u\AppData\Roaming\herdr\sessions\dev\herdr.sock` {
		t.Fatalf("dev = %q", got)
	}

	t.Setenv("HERDR_SOCKET_PATH", `\\.\pipe\custom`)
	if got := SessionSocket("", "default"); got != `\\.\pipe\custom` {
		t.Fatalf("default with HERDR_SOCKET_PATH = %q", got)
	}
	if got := SessionSocket("", "dev"); got != `C:\Users\u\AppData\Roaming\herdr\sessions\dev\herdr.sock` {
		t.Fatalf("dev with HERDR_SOCKET_PATH = %q", got)
	}

	t.Setenv("XDG_CONFIG_HOME", `C:\xdg`)
	if got := SessionSocket("", "default"); got != `\\.\pipe\custom` {
		t.Fatalf("HERDR_SOCKET_PATH must win, got %q", got)
	}
	unsetEnv(t, "HERDR_SOCKET_PATH")
	if got := SessionSocket("", "default"); got != `C:\xdg\herdr\herdr.sock` {
		t.Fatalf("XDG default = %q", got)
	}
}

func TestRealHerdrOverPipe(t *testing.T) {
	if os.Getenv("AM_TEST_HERDR") == "" {
		t.Skip("set AM_TEST_HERDR=1 with a real herdr.exe on PATH")
	}
	session := fmt.Sprintf("am-test-%d", os.Getpid())
	dir := t.TempDir()
	if _, err := StartServer(session, dir, nil, "herdr"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("herdr", "session", "stop", session).Run() })

	client := NewClient(SessionSocket("", session))
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := client.PingContext(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			logBody, _ := os.ReadFile(dir + `\herdr-server.log`)
			t.Fatalf("herdr never answered ping: %s", logBody)
		}
		time.Sleep(200 * time.Millisecond)
	}

	ws, pane, err := client.WorkspaceCreate(dir, "fixture", map[string]string{"AM_FIXTURE": "pane-env"})
	if err != nil {
		t.Fatal(err)
	}
	paneID := pane.PaneID
	if paneID == "" {
		panes, err := client.PaneList(ws.WorkspaceID)
		if err != nil || len(panes) == 0 {
			t.Fatalf("pane list = %+v, %v", panes, err)
		}
		paneID = panes[0].PaneID
	}
	screen := ""
	for range 40 {
		if err := client.PaneSendText(paneID, "cmd /c echo got-%AM_FIXTURE%"); err != nil {
			t.Fatal(err)
		}
		if err := client.PaneSendKeys(paneID, []string{"enter"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		read, err := client.PaneRead(paneID, "recent", 200)
		if err != nil {
			t.Fatal(err)
		}
		screen = read.Text
		if strings.Contains(screen, "got-pane-env") {
			break
		}
	}
	_ = client.WorkspaceClose(ws.WorkspaceID)
	if !strings.Contains(screen, "got-pane-env") {
		t.Fatalf("screen never showed pane env:\n%s", screen)
	}
}
