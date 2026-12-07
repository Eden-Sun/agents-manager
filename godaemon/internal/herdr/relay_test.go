package herdr

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

func localRelay(sock string) *Relay {
	return NewRelay([]string{"python3", "-u", "-c", RemotePy, sock})
}

func reqLine(id, method string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": map[string]any{}})
	return string(b) + "\n"
}

func echoServer(t *testing.T) string {
	t.Helper()
	return fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"echo": req.Method})
	})
}

func TestOneRelayCarriesManyRequestsInOrder(t *testing.T) {
	relay := localRelay(echoServer(t))
	defer relay.Close()
	for i := 0; i < 20; i++ {
		id := "r" + string(rune('a'+i))
		got := relay.Exchange(reqLine(id, "pane.read"), id, 5*time.Second)
		if !got.Sent || got.Err != nil {
			t.Fatalf("request %d did not get an answer: %+v", i, got)
		}
		if responseID(got.Line) != id {
			t.Fatalf("request %d got answer for %q", i, responseID(got.Line))
		}
	}
}

func TestARelayThatCannotStartIsNotSentAndPaused(t *testing.T) {
	relay := NewRelay([]string{"/nonexistent/herdr-relay-binary"})
	defer relay.Close()
	if got := relay.Exchange(reqLine("a", "ping"), "a", time.Second); got.Sent {
		t.Fatal("a relay that cannot start must be NotSent")
	}
	start := time.Now()
	if got := relay.Exchange(reqLine("b", "ping"), "b", time.Second); got.Sent {
		t.Fatal("a paused relay must be NotSent")
	}
	if time.Since(start) >= 500*time.Millisecond {
		t.Fatal("during the pause the relay must not try to start again")
	}
}

func TestAFirstBadAnswerIsNotSentSoTheCallerCanFallBack(t *testing.T) {
	relay := NewRelay([]string{"sh", "-c", "while read l; do echo not-json; done"})
	defer relay.Close()
	if got := relay.Exchange(reqLine("c", "ping"), "c", 2*time.Second); got.Sent {
		t.Fatal("a relay that never proved itself must return NotSent")
	}
}

func TestTheRemoteCommandCarriesTheSocketAndABase64Script(t *testing.T) {
	cmd := RemoteCommand("/Users/me/.config/herdr/sessions/agents-manager/herdr.sock")
	if !strings.HasPrefix(cmd, "python3 -u -c ") {
		t.Fatalf("command = %s", cmd)
	}
	if !strings.HasSuffix(cmd, "'/Users/me/.config/herdr/sessions/agents-manager/herdr.sock'") {
		t.Fatalf("command = %s", cmd)
	}
	if strings.Contains(cmd, "import socket") {
		t.Fatal("script must be base64, not plain text on the command line")
	}
}

func TestAClientWithARelayAnswersThroughIt(t *testing.T) {
	client := NewClient("/nonexistent/herdr.sock")
	client.SetRelay(localRelay(echoServer(t)))
	defer client.relayClose()
	v, err := client.Call("pane.read", map[string]any{})
	if err != nil {
		t.Fatalf("answered via the relay: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(v, &got); err != nil || got["echo"] != "pane.read" {
		t.Fatalf("result = %s (%v)", v, err)
	}
}

func TestAClientFallsBackToItsSocketWhenTheRelayCannotStart(t *testing.T) {
	client := NewClient(echoServer(t))
	client.SetRelay(NewRelay([]string{"/nonexistent/herdr-relay-binary"}))
	v, err := client.Call("ping", map[string]any{})
	if err != nil {
		t.Fatalf("answered via the socket: %v", err)
	}
	if !strings.Contains(string(v), `"ping"`) {
		t.Fatalf("result = %s", v)
	}
}

func TestOnlyShortCallsUseTheRelay(t *testing.T) {
	cases := []struct {
		method string
		params map[string]any
		want   bool
	}{
		{"pane.read", map[string]any{"pane_id": "w1:p1"}, true},
		{"pane.send_keys", map[string]any{"keys": []string{"enter"}}, true},
		{"agent.wait", map[string]any{"timeout_ms": 5000}, false},
		{"agent.start", map[string]any{"timeout_ms": 30000}, false},
		{"pane.read", map[string]any{"timeout_ms": 1}, false},
		{"pane.wait_output", map[string]any{"pane_id": "w1:p1"}, false},
	}
	for _, c := range cases {
		if got := IsShortCall(c.method, c.params); got != c.want {
			t.Fatalf("IsShortCall(%s, %v) = %v, want %v", c.method, c.params, got, c.want)
		}
	}
}

func TestALongCallDoesNotTouchTheRelay(t *testing.T) {
	client := NewClient(echoServer(t))
	client.SetRelay(NewRelay([]string{"sh", "-c", "cat > /dev/null"}))
	defer client.relayClose()
	v, err := client.CallTimeout("agent.wait", map[string]any{"timeout_ms": 1000}, 5*time.Second)
	if err != nil {
		t.Fatalf("a long call must not wait for the relay: %v", err)
	}
	if !strings.Contains(string(v), `"agent.wait"`) {
		t.Fatalf("result = %s", v)
	}
}

func TestABusyRelayIsSkippedNotQueued(t *testing.T) {
	relay := NewRelay([]string{"sh", "-c", "cat > /dev/null"})
	client := NewClient(echoServer(t))
	client.SetRelay(relay)
	defer client.relayClose()
	relay.busy <- struct{}{}
	defer func() { <-relay.busy }()
	v, err := client.CallTimeout("pane.get", map[string]any{"pane_id": "x"}, 3*time.Second)
	if err != nil {
		t.Fatalf("a busy relay must not queue the call: %v", err)
	}
	if !strings.Contains(string(v), `"pane.get"`) {
		t.Fatalf("result = %s", v)
	}
}

func (c *Client) relayClose() {
	c.cfgMu.Lock()
	r := c.relay
	c.cfgMu.Unlock()
	if r != nil {
		r.Close()
	}
}
