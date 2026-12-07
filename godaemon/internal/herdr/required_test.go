package herdr

import (
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPingRejectsEmptyPongAndClearsLastPong(t *testing.T) {
	var answer atomic.Value
	answer.Store(`{"version":"0.9.1","protocol":22}`)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		writeLine(conn, map[string]any{"id": req.ID, "result": json.RawMessage(answer.Load().(string))})
	})
	c := NewClient(sock)
	if _, err := c.Ping(); err != nil {
		t.Fatal(err)
	}
	answer.Store(`{}`)
	if _, err := c.Ping(); err == nil {
		t.Fatal("an empty pong must be an error")
	}
	if _, has := c.LastPong(); has {
		t.Fatal("a rejected pong must clear the last pong")
	}
}

func TestPongRequiresProtocolAndVersion(t *testing.T) {
	for _, raw := range []string{`{"version":"0.9.1"}`, `{"protocol":22}`, `null`} {
		var p Pong
		if err := json.Unmarshal([]byte(raw), &p); err == nil {
			t.Fatalf("%s must be rejected", raw)
		}
	}
}

func TestAgentInfoRequiresAgentStatus(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"agents": []map[string]any{
			{"agent": "codex", "workspace_id": "w", "tab_id": "t", "pane_id": "p1", "launch_pending": false},
		}})
	})
	_, err := NewClient(sock).AgentList()
	if err == nil || !strings.Contains(err.Error(), "agent_status") {
		t.Fatalf("missing agent_status must fail, got %v", err)
	}
}

func TestAgentStatusNullIsParseErrorNotUnknown(t *testing.T) {
	var s AgentStatus
	if err := json.Unmarshal([]byte(`null`), &s); err == nil {
		t.Fatal("null status must fail to parse")
	}
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		writeLine(conn, map[string]any{"id": req.ID, "result": map[string]any{"agent": map[string]any{
			"agent": "codex", "agent_status": nil, "workspace_id": "w", "tab_id": "t", "pane_id": "p1",
		}}})
	})
	if _, err := NewClient(sock).AgentGet("p1"); err == nil {
		t.Fatal("agent_status null must not fold to idle or unknown")
	}
}

func TestPaneInfoRequiresIdentity(t *testing.T) {
	for _, missing := range []string{"pane_id", "workspace_id", "tab_id"} {
		fields := map[string]any{"pane_id": "p1", "workspace_id": "w", "tab_id": "t"}
		delete(fields, missing)
		b, _ := json.Marshal(fields)
		var p PaneInfo
		if err := json.Unmarshal(b, &p); err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("missing %s must fail, got %v", missing, err)
		}
	}
	var p PaneInfo
	if err := json.Unmarshal([]byte(`{"pane_id":"p1","workspace_id":"w","tab_id":"t"}`), &p); err != nil {
		t.Fatalf("optional fields may be absent: %v", err)
	}
}

func TestPaneReadRequiresEveryField(t *testing.T) {
	full := map[string]any{"pane_id": "p1", "source": "visible", "format": "plain", "text": "", "revision": 1, "truncated": false}
	for field := range full {
		fields := map[string]any{}
		for k, v := range full {
			fields[k] = v
		}
		delete(fields, field)
		b, _ := json.Marshal(fields)
		var r PaneRead
		if err := json.Unmarshal(b, &r); err == nil {
			t.Fatalf("pane read without %s must fail", field)
		}
	}
}
