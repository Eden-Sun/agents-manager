//go:build unix

package main

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestLiveRelayRoutesAreServed(t *testing.T) {
	c, h := liveL2Core(t, &liveL2Herdr{})
	if code, body := liveL2Form(t, h, "/relay/spawn/claim", url.Values{"pane_id": {"w1:p2"}, "parent_run_id": {"r1"}}); code != 200 || liveL2Count(t, c.conn, "SELECT count(*) FROM spawn_claims WHERE pane_id='w1:p2' AND bot_id='b1'") != 1 {
		t.Errorf("claim: %d %s", code, body)
	}
	if code, body := liveL2Form(t, h, "/relay/pane", url.Values{"pane_id": {"w1:p3"}, "purpose": {"dev server"}}); code != 200 {
		t.Errorf("pane: %d %s", code, body)
	}
	code, body := liveL2Form(t, h, "/relay/spawn/begin", url.Values{"purpose": {"pane"}, "timeout_ms": {"1000"}})
	var permit struct {
		PermitID string `json:"permit_id"`
	}
	if err := json.Unmarshal([]byte(body), &permit); code != 200 || err != nil || permit.PermitID == "" {
		t.Fatalf("begin: %d %s", code, body)
	}
	if code, body := liveL2Form(t, h, "/relay/spawn/abort", url.Values{"permit_id": {permit.PermitID}}); code != 200 || !strings.Contains(body, `"released":true`) {
		t.Errorf("abort: %d %s", code, body)
	}
	if code, body := liveL2Form(t, h, "/relay/announce", url.Values{"to_agent": {"nobody"}, "text": {"hi"}}); code == 404 && !strings.Contains(body, "{") || code == 503 {
		t.Errorf("announce: %d %s", code, body)
	}
	if _, err := c.conn.Exec("DELETE FROM spawn_claims; DELETE FROM spawn_hints; DELETE FROM panes; UPDATE runs SET state='exited',ended_at='2026-12-01T00:00:09.000Z'; UPDATE turns SET status='completed'"); err != nil {
		t.Fatal(err)
	}
	if code, body := liveL2Post(t, h, "/api/bots/b1/credential/rotate", "application/json", "{}", map[string]string{"X-AM-Token": "fake-ui"}); code != 200 || liveL2Count(t, c.conn, "SELECT count(*) FROM bots WHERE id='b1' AND hook_token='tok-b1'") != 0 {
		t.Errorf("rotate: %d %s", code, body)
	}
}
