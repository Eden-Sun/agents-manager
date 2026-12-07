package herdr

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func nextEvent(t *testing.T, sub *Subscription) (Event, bool) {
	t.Helper()
	select {
	case ev, ok := <-sub.C:
		return ev, ok
	case <-time.After(10 * time.Second):
		t.Fatal("event stream neither delivered nor ended in time")
		return Event{}, false
	}
}

func TestSubscribeHandshakeIsFifteenSecondsByDefault(t *testing.T) {
	if SubscribeHandshakeTimeout != 15*time.Second || NewClient("x").handshake != SubscribeHandshakeTimeout {
		t.Fatal("subscribe handshake must time out after 15 s")
	}
}

func TestSubscribeHandshakeTimesOutInsteadOfHanging(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) { <-release })
	c := NewClient(sock)
	c.handshake = 300 * time.Millisecond
	started := time.Now()
	_, err := c.Subscribe([]map[string]any{{"type": "pane.exited"}})
	if err == nil || !strings.Contains(err.Error(), "握手逾時") {
		t.Fatalf("want handshake timeout, got %v", err)
	}
	if elapsed := time.Since(started); elapsed < c.handshake {
		t.Fatalf("gave up after %s, before the handshake window", elapsed)
	}
}

func TestSubscribeSendsMethodAndSubscriptions(t *testing.T) {
	seen := make(chan string, 1)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		subs, _ := json.Marshal(req.Params["subscriptions"])
		seen <- req.Method + " " + string(subs)
		replyOK(conn, req.ID, map[string]any{"type": "subscription_started"})
	})
	sub, err := NewClient(sock).Subscribe([]map[string]any{{"type": "pane.exited"}})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if got := <-seen; got != `events.subscribe [{"type":"pane.exited"}]` {
		t.Fatalf("request %q", got)
	}
}

func TestSubscribeAckWithDifferentIDIsRejected(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, "stale-subscribe", map[string]any{"type": "subscription_started"})
	})
	_, err := NewClient(sock).Subscribe([]map[string]any{{"type": "pane.exited"}})
	if err == nil || !strings.Contains(err.Error(), "response id") {
		t.Fatalf("want response id mismatch, got %v", err)
	}
}

func TestSubscribeAckWithoutResultOrErrorIsRejected(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		writeLine(conn, map[string]any{"id": req.ID})
	})
	_, err := NewClient(sock).Subscribe([]map[string]any{{"type": "pane.exited"}})
	if err == nil || !strings.Contains(err.Error(), "invalid response") {
		t.Fatalf("want envelope error, got %v", err)
	}
}

func TestSubscribeErrorAckIsHerdrError(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyErr(conn, req.ID, "invalid_subscription", "no such type")
	})
	_, err := NewClient(sock).Subscribe([]map[string]any{{"type": "nope"}})
	var herdrErr *HerdrError
	if !errors.As(err, &herdrErr) || herdrErr.Code != "invalid_subscription" {
		t.Fatalf("want HerdrError, got %v", err)
	}
	if !NeverApplied(err) {
		t.Fatal("a herdr error ack did not create a subscription")
	}
}

func TestEventsLostErrorLineEndsTheStream(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	ev := func(pane string) map[string]any {
		return map[string]any{"event": "pane.exited", "data": map[string]any{"pane_id": pane}}
	}
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"type": "subscription_started"})
		writeLine(conn, ev("w1:p1"))
		writeLine(conn, map[string]any{"id": req.ID, "error": map[string]string{"code": "events_lost", "message": "resubscribe and resync with session.snapshot"}})
		writeLine(conn, ev("w1:p2"))
		<-release
	})
	sub, err := NewClient(sock).Subscribe([]map[string]any{{"type": "pane.exited"}})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	first, ok := nextEvent(t, sub)
	if !ok {
		t.Fatal("first event missing")
	}
	var data struct {
		PaneID string `json:"pane_id"`
	}
	if err := json.Unmarshal(first.Data, &data); err != nil || data.PaneID != "w1:p1" {
		t.Fatalf("first event %+v %v", first, err)
	}
	if next, ok := nextEvent(t, sub); ok {
		t.Fatalf("events after the error line must not arrive: %+v", next)
	}
}

func TestEventWithoutEventNameIsNotAnEvent(t *testing.T) {
	var ev Event
	if err := json.Unmarshal([]byte(`{"data":{}}`), &ev); err == nil {
		t.Fatal("an event line without a name must fail to parse")
	}
	if err := json.Unmarshal([]byte(`{"event":"pane.exited"}`), &ev); err != nil || string(ev.Data) != "null" {
		t.Fatalf("missing data defaults to null: %s %v", ev.Data, err)
	}
}

func TestSubscribeAndListingsFoldCodexUnknownOnlyWithLaunchEvidence(t *testing.T) {
	agent := func(name, kind, status string, pending bool) map[string]any {
		return map[string]any{"name": name, "agent": kind, "agent_status": status, "launch_pending": pending,
			"workspace_id": "w1", "tab_id": "w1:t1", "pane_id": "w1:" + name, "cwd": "/tmp"}
	}
	events := []map[string]any{
		{"event": "pane.agent_status_changed", "data": map[string]any{"agent": "codex", "agent_status": "unknown", "pane_id": "w1:p2"}},
		{"event": "pane.agent_status_changed", "data": map[string]any{"agent": "claude", "agent_status": "unknown", "pane_id": "w1:p1"}},
		{"event": "pane.agent_status_changed", "data": map[string]any{"agent": "codex", "agent_status": "working", "pane_id": "w1:p2"}},
		{"event": "pane_exited", "data": map[string]any{"agent": "codex", "agent_status": "unknown", "pane_id": "w1:p2"}},
	}
	paneP2 := map[string]any{"pane_id": "w1:p2", "workspace_id": "w1", "tab_id": "w1:t1", "cwd": "/tmp", "agent": "codex", "agent_status": "unknown"}
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		switch req.Method {
		case "agent.list":
			replyOK(conn, req.ID, map[string]any{"agents": []map[string]any{agent("cx", "codex", "unknown", false), agent("cc", "claude", "unknown", false), agent("new", "codex", "unknown", true)}})
		case "agent.get":
			replyOK(conn, req.ID, map[string]any{"agent": agent("cx", "codex", "unknown", false)})
		case "pane.list":
			replyOK(conn, req.ID, map[string]any{"panes": []map[string]any{paneP2}})
		case "pane.get":
			replyOK(conn, req.ID, map[string]any{"pane": paneP2})
		case "events.subscribe":
			replyOK(conn, req.ID, map[string]any{"type": "subscription_started"})
			for _, ev := range events {
				writeLine(conn, ev)
			}
		default:
			replyErr(conn, req.ID, "unknown_method", req.Method)
		}
	})
	c := NewClient(sock)
	list, err := c.AgentList()
	if err != nil || len(list) != 3 {
		t.Fatalf("agent.list %+v %v", list, err)
	}
	want := []AgentStatus{StatusIdle, StatusUnknown, StatusUnknown}
	for i, a := range list {
		if a.AgentStatus != want[i] {
			t.Fatalf("agent %d: %s want %s", i, a.AgentStatus, want[i])
		}
	}
	got, err := c.AgentGet("cx")
	if err != nil || got == nil || got.AgentStatus != StatusIdle {
		t.Fatalf("agent.get %+v %v", got, err)
	}
	panes, err := c.PaneList("")
	if err != nil || len(panes) != 1 || panes[0].AgentStatus == nil || *panes[0].AgentStatus != StatusUnknown {
		t.Fatalf("pane.list must not fold: %+v %v", panes, err)
	}
	p, err := c.PaneGet("w1:p2")
	if err != nil || p == nil || p.AgentStatus == nil || *p.AgentStatus != StatusUnknown {
		t.Fatalf("pane.get must not fold: %+v %v", p, err)
	}

	sub, err := c.Subscribe([]map[string]any{{"type": "pane.agent_status_changed"}})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	type evData struct {
		Agent       string `json:"agent"`
		AgentStatus string `json:"agent_status"`
	}
	seen := []string{}
	for range events {
		ev, ok := nextEvent(t, sub)
		if !ok {
			t.Fatal("stream ended early")
		}
		var d evData
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, ev.Event+" "+d.Agent+" "+d.AgentStatus)
	}
	wantEv := []string{
		"pane.agent_status_changed codex unknown",
		"pane.agent_status_changed claude unknown",
		"pane.agent_status_changed codex working",
		"pane_exited codex unknown",
	}
	if strings.Join(seen, "|") != strings.Join(wantEv, "|") {
		t.Fatalf("events %v", seen)
	}
}
