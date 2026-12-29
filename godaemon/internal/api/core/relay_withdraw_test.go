package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func withdrawEnv(t *testing.T) *env {
	e := resolveEnv(t)
	e.exec(t, "INSERT OR IGNORE INTO conversations(id,bot_id,created_at) VALUES('c','b','t')")
	e.exec(t, "INSERT OR IGNORE INTO conversations(id,bot_id,created_at) VALUES('c-plain','plain','t')")
	return e
}

func withdrawPost(t *testing.T, e *env, id string, who []string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(http.MethodPost, "/api/relay-requests/"+id+"/withdraw", "", who)
}

func (e *env) turnStatus(t *testing.T, id string) string {
	t.Helper()
	var status string
	err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT status FROM turns WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&status)
	})
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestWithdrawBySenderAndByUser(t *testing.T) {
	e := withdrawEnv(t)
	e.request(t, "w1", "plain", "b", "pending", "q", "")
	w := withdrawPost(t, e, "w1", asPlain)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"withdrawn":true`) || !strings.Contains(w.Body.String(), `"error":"withdrawn by sender"`) {
		t.Fatalf("sender withdraw: %d %s", w.Code, w.Body)
	}
	for _, r := range e.requests(t, "?open=1", asPlain) {
		if r["id"] == "w1" {
			t.Fatal("open list still shows the withdrawn request")
		}
	}
	e.request(t, "w2", "plain", "b", "pending", "q", "")
	w = withdrawPost(t, e, "w2", asUser)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"error":"withdrawn by user"`) {
		t.Fatalf("user withdraw: %d %s", w.Code, w.Body)
	}
	w = withdrawPost(t, e, "w1", asPlain)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already_withdrawn") {
		t.Fatalf("second withdraw: %d %s", w.Code, w.Body)
	}
}

func TestWithdrawQueuedTurnIsRevoked(t *testing.T) {
	e := withdrawEnv(t)
	e.exec(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,queue_class,client_request_id,created_at) VALUES('tq','c','web','queued','pending','relay','relay-request:w3','2026-01-01T00:00:03.000Z')")
	e.request(t, "w3", "plain", "b", "delivered", "q", "to_turn_id='tq'")
	w := withdrawPost(t, e, "w3", asPlain)
	if w.Code != http.StatusOK {
		t.Fatalf("queued withdraw: %d %s", w.Code, w.Body)
	}
	if st := e.turnStatus(t, "tq"); st == "queued" {
		t.Fatalf("turn status=%s want revoked out of queued", st)
	}
	for _, r := range e.requests(t, "?open=1", asPlain) {
		if r["id"] == "w3" {
			t.Fatal("open list still shows the withdrawn request")
		}
	}
}

func TestWithdrawRefusals(t *testing.T) {
	e := withdrawEnv(t)
	e.request(t, "w1", "plain", "b", "pending", "q", "")
	want(t, withdrawPost(t, e, "w1", asTargetBot), http.StatusForbidden, `{"bot_id":"b","error":"forbidden","reason":"bot_resource_scope"}`)
	want(t, withdrawPost(t, e, "nope", asPlain), http.StatusForbidden, `{"bot_id":"plain","error":"forbidden","reason":"bot_resource_scope"}`)
	if w := withdrawPost(t, e, "nope", asUser); w.Code != http.StatusNotFound {
		t.Fatalf("unknown for user: %d %s", w.Code, w.Body)
	}
	e.exec(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,queue_class,client_request_id,created_at) VALUES('tq','c','web','in_flight','ok','relay','relay-request:w2','2026-01-01T00:00:04.000Z')")
	e.request(t, "w2", "plain", "b", "delivered", "q", "to_turn_id='tq'")
	w := withdrawPost(t, e, "w2", asPlain)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already_delivered") {
		t.Fatalf("in-flight withdraw: %d %s", w.Code, w.Body)
	}
	seen := map[string]bool{}
	for _, r := range e.requests(t, "?open=1", asPlain) {
		if id, _ := r["id"].(string); id != "" {
			seen[id] = true
		}
	}
	if !seen["w1"] || !seen["w2"] {
		t.Fatalf("refused requests must stay open: %v", seen)
	}
}
