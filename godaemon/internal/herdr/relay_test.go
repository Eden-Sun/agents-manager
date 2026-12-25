package herdr

import (
	"context"
	"encoding/json"
	"net"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func skipWindowsLocalRelay(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the python3 RemotePy relay connects over AF_UNIX; POSIX-only")
	}
}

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
	skipWindowsLocalRelay(t)
	relay := localRelay(echoServer(t))
	defer relay.Close()
	for i := 0; i < 20; i++ {
		id := "r" + string(rune('a'+i))
		got := relay.Exchange(context.Background(), reqLine(id, "pane.read"), id, 5*time.Second)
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
	if got := relay.Exchange(context.Background(), reqLine("a", "ping"), "a", time.Second); got.Sent {
		t.Fatal("a relay that cannot start must be NotSent")
	}
	start := time.Now()
	if got := relay.Exchange(context.Background(), reqLine("b", "ping"), "b", time.Second); got.Sent {
		t.Fatal("a paused relay must be NotSent")
	}
	if time.Since(start) >= 500*time.Millisecond {
		t.Fatal("during the pause the relay must not try to start again")
	}
}

func TestAFirstBadAnswerIsNotSentSoTheCallerCanFallBack(t *testing.T) {
	relay := NewRelay([]string{"sh", "-c", "while read l; do echo not-json; done"})
	defer relay.Close()
	if got := relay.Exchange(context.Background(), reqLine("c", "ping"), "c", 2*time.Second); got.Sent {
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
	skipWindowsLocalRelay(t)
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

func countingEcho(hits *atomic.Int32) func(conn net.Conn, req fakeReq) {
	return func(conn net.Conn, req fakeReq) {
		hits.Add(1)
		replyOK(conn, req.ID, map[string]any{"echo": req.Method})
	}
}

func TestARelayTimeoutNeverFallsBackToTheSocket(t *testing.T) {
	var hits atomic.Int32
	client := NewClient(fakeServer(t, countingEcho(&hits)))
	client.SetRelay(NewRelay([]string{"sh", "-c", "cat > /dev/null"}))
	defer client.relayClose()
	start := time.Now()
	_, err := client.CallTimeout("pane.send_text", map[string]any{"pane_id": "w1:p1", "text": "hi"}, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("a relay timeout must return a timeout error, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the socket got %d request(s) after the relay timed out; the input may already be in the pane", hits.Load())
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("one timeout budget, not two: took %s for a 300ms call", elapsed)
	}
}

func TestAFailureAfterTheRelayWorkedIsSentWithAnErrorAndNeverFallsBack(t *testing.T) {
	skipWindowsLocalRelay(t)
	var hits atomic.Int32
	sock := fakeServer(t, countingEcho(&hits))
	relay := localRelay(sock)
	client := NewClient(sock)
	client.SetRelay(relay)
	defer client.relayClose()
	if _, err := client.Call("pane.read", map[string]any{}); err != nil {
		t.Fatalf("first call through the relay: %v", err)
	}
	old := relay.proc
	if old == nil || hits.Load() != 1 {
		t.Fatalf("the relay must have carried the first call (hits=%d)", hits.Load())
	}
	_ = old.cmd.Process.Kill()
	_ = old.cmd.Wait()
	if _, err := client.Call("pane.read", map[string]any{}); err == nil {
		t.Fatal("a relay that died after working must report an error")
	}
	if hits.Load() != 1 {
		t.Fatalf("the socket got a fallback request after the relay had worked (hits=%d)", hits.Load())
	}
	if time.Now().Before(relay.disabledUntil) {
		t.Fatal("a relay that has worked must not be paused")
	}
	if _, err := client.Call("pane.read", map[string]any{}); err != nil {
		t.Fatalf("the next call must start a new relay: %v", err)
	}
	if relay.proc == nil || relay.proc == old {
		t.Fatal("the next call must start a new relay process")
	}
	if hits.Load() != 2 {
		t.Fatalf("the new relay must carry the next call (hits=%d)", hits.Load())
	}
}

func TestAProvenRelayThatGoesSilentIsSentWithAnErrorAndNeverFallsBack(t *testing.T) {
	var hits atomic.Int32
	sock := fakeServer(t, countingEcho(&hits))
	script := "import json,sys,time\nfirst=True\nfor line in sys.stdin:\n    if not first:\n        time.sleep(60)\n    first=False\n    print(json.dumps({'id': json.loads(line)['id'], 'result': {'ok': True}}), flush=True)\n"
	client := NewClient(sock)
	client.SetRelay(NewRelay([]string{"python3", "-u", "-c", script}))
	defer client.relayClose()
	if _, err := client.Call("pane.read", map[string]any{}); err != nil {
		t.Fatalf("first call through the relay: %v", err)
	}
	_, err := client.CallTimeout("pane.send_text", map[string]any{"pane_id": "w1:p1", "text": "hi"}, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("a silent relay must time out, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the socket got %d request(s) after the proven relay went silent", hits.Load())
	}
}

func TestAFirstRelayFailureAfterTheWriteNeverRepeatsInputOnTheSocket(t *testing.T) {
	for _, method := range []string{"pane.send_text", "pane.send_keys"} {
		t.Run(method, func(t *testing.T) {
			var hits atomic.Int32
			client := NewClient(fakeServer(t, countingEcho(&hits)))
			client.SetRelay(NewRelay([]string{"sh", "-c", "read l; exit 0"}))
			defer client.relayClose()
			if _, err := client.CallTimeout(method, map[string]any{"pane_id": "w1:p1", "text": "hi"}, 3*time.Second); err == nil {
				t.Fatal("a relay that took the request and died must report an error")
			}
			if hits.Load() != 0 {
				t.Fatalf("the socket got %d request(s) after the relay already took the input", hits.Load())
			}
		})
	}
}

func TestAFirstRelayFailureAfterTheWriteStillFallsBackForAReadOnlyCall(t *testing.T) {
	var hits atomic.Int32
	client := NewClient(fakeServer(t, countingEcho(&hits)))
	client.SetRelay(NewRelay([]string{"sh", "-c", "read l; exit 0"}))
	defer client.relayClose()
	if _, err := client.CallTimeout("pane.read", map[string]any{"pane_id": "w1:p1"}, 3*time.Second); err != nil {
		t.Fatalf("a read-only call falls back to the socket: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("the socket must carry the read-only call once (hits=%d)", hits.Load())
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

func TestAPingCutShortThroughTheRelayNeverRecordsTheLatePong(t *testing.T) {
	skipWindowsLocalRelay(t)
	asked := make(chan struct{})
	release := make(chan struct{})
	answered := make(chan struct{})
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		defer close(answered)
		close(asked)
		<-release
		replyOK(conn, req.ID, map[string]any{"version": "0.9.1", "protocol": 22})
	})
	client := NewClient("/nonexistent/herdr.sock")
	client.SetRelay(localRelay(sock))
	defer client.relayClose()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := client.PingContext(ctx)
		returned <- err
	}()
	<-asked
	cancel()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("a canceled ping reports an error")
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("cancel must stop a ping already waiting on the relay")
	}
	close(release)
	<-answered
	if _, ok := client.LastPong(); ok {
		t.Fatal("a pong that arrives after the cancel must not be recorded")
	}
}
