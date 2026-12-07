package herdr

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func agentJSON(status string, launchPending bool) map[string]any {
	return map[string]any{
		"agent": "codex", "agent_status": status, "launch_pending": launchPending,
		"workspace_id": "w", "tab_id": "t", "pane_id": "p1",
	}
}

func TestAgentListFoldsCodexUnknownAndKeepsOthers(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"agents": []map[string]any{
			agentJSON("unknown", false),
			{"agent": "claude", "agent_status": "unknown", "workspace_id": "w", "tab_id": "t", "pane_id": "p2"},
		}})
	})
	agents, err := NewClient(sock).AgentList()
	if err != nil || len(agents) != 2 {
		t.Fatalf("list %+v %v", agents, err)
	}
	if agents[0].AgentStatus != StatusIdle {
		t.Fatalf("codex unknown must fold to idle, got %s", agents[0].AgentStatus)
	}
	if agents[1].AgentStatus != StatusUnknown {
		t.Fatalf("claude unknown must stay unknown, got %s", agents[1].AgentStatus)
	}
}

func TestAgentStartFoldsArgsBeforeSending(t *testing.T) {
	seen := make(chan []any, 1)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		seen <- req.Params["args"].([]any)
		replyOK(conn, req.ID, map[string]any{"agent": agentJSON("idle", true)})
	})
	info, err := NewClient(sock).AgentStart("n", "codex", "p1", []string{"--persona", "line1\nline2"}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !info.LaunchPending {
		t.Fatal("start must return launch_pending as herdr answers it")
	}
	args := <-seen
	if len(args) != 2 || args[1] != "line1 line2" {
		t.Fatalf("args not folded: %v", args)
	}
}

func TestAgentGetNotFoundIsNil(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyErr(conn, req.ID, "agent_not_found", "x") })
	a, err := NewClient(sock).AgentGet("n")
	if err != nil || a != nil {
		t.Fatalf("want nil,nil; got %+v %v", a, err)
	}
}

func TestAgentWaitUsesWaitMethodAndTimeout(t *testing.T) {
	methods := make(chan string, 1)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		methods <- req.Method
		replyOK(conn, req.ID, map[string]any{"agent": agentJSON("idle", false)})
	})
	info, err := NewClient(sock).AgentWaitReady("claude", "n", []AgentStatus{StatusIdle}, 1000)
	if err != nil || info.AgentStatus != StatusIdle {
		t.Fatalf("wait %+v %v", info, err)
	}
	if m := <-methods; m != "agent.wait" {
		t.Fatalf("non-codex must delegate to agent.wait, got %s", m)
	}
}

func TestAgentWaitReadyCodexPollsPastLaunch(t *testing.T) {
	calls := make(chan struct{}, 8)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		launching := len(calls) == 0
		calls <- struct{}{}
		replyOK(conn, req.ID, map[string]any{"agent": agentJSON("unknown", launching)})
	})
	start := time.Now()
	info, err := NewClient(sock).AgentWaitReady("codex", "n", []AgentStatus{StatusIdle}, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if info.AgentStatus != StatusIdle || info.LaunchPending {
		t.Fatalf("want settled idle, got %+v", info)
	}
	if len(calls) < 2 || time.Since(start) < agentReadyPoll {
		t.Fatalf("expected at least one poll after launch, calls=%d", len(calls))
	}
}

func TestAgentWaitReadyCodexTimesOut(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"agent": agentJSON("unknown", true)})
	})
	_, err := NewClient(sock).AgentWaitReady("codex", "n", []AgentStatus{StatusIdle}, 600)
	if err == nil || !strings.Contains(err.Error(), "did not reach") {
		t.Fatalf("want timeout error, got %v", err)
	}
	var he *HerdrError
	if errors.As(err, &he) {
		t.Fatal("poll timeout is not a herdr error")
	}
}

func TestAgentSendKeysParams(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		keys, _ := json.Marshal(req.Params["keys"])
		if req.Params["target"] != "n" || string(keys) != `["Escape"]` {
			replyErr(conn, req.ID, "invalid", "bad")
			return
		}
		replyOK(conn, req.ID, map[string]any{})
	})
	if err := NewClient(sock).AgentSendKeys("n", []string{"Escape"}); err != nil {
		t.Fatal(err)
	}
}
