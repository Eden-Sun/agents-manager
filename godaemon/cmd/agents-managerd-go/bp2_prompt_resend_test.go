package main

import (
	"net/http"
	"testing"
)

const bp2Target = "/api/bots/bp1-b/prompt"

func bp2Body(text, crid, extra string) string {
	return `{"text":"` + text + `","client_request_id":"` + crid + `","expect_result":true` + extra + `}`
}

func TestResendingARequestIDReturnsTheOriginalWhateverHappenedToItSince(t *testing.T) {
	const archive = `INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('bp2-old','bp1-p','bp2-old','claude','bp2-old','t');
UPDATE conversations SET bot_id='bp2-old' WHERE id='bp1-conv-b';
INSERT INTO conversations(id,bot_id,created_at) VALUES('bp2-conv-new','bp1-b','t');`
	const done = "UPDATE turns SET status='in_flight',delivery='ok'; UPDATE turns SET status='completed',completed_at='t'; "
	const other = `INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('bp2-c','bp1-p','bp2-c','claude','bp2-c','t','user');`
	for _, c := range []struct{ name, change, state, extra string }{
		{"still queued", "", "pending", ""},
		{"dispatched", "UPDATE turns SET status='in_flight',delivery='ok',delivery_verified=1; UPDATE relay_requests SET state='delivered'", "delivered", ""},
		{"answered", done + "UPDATE relay_requests SET state='answered',answered_at='t'", "answered", ""},
		{"notified", done + "UPDATE relay_requests SET state='notified',notified_at='t'", "notified", ""},
		{"failed", "UPDATE turns SET status='in_flight',delivery='ok'; UPDATE turns SET status='failed',completed_at='t'; UPDATE relay_requests SET state='failed',error='x',notified_at='t'", "failed", ""},
		{"notified and the target moved to a new conversation", done + "UPDATE relay_requests SET state='notified',notified_at='t';" + archive, "notified", ""},
		{"delivered and the target moved to a new conversation", done + "UPDATE relay_requests SET state='delivered';" + archive, "delivered", ""},
		{"redirected to another bot", other + "UPDATE relay_requests SET to_bot_id='bp2-c',redirected_from='bp1-b',state='pending'", "pending", ""},
		{"redirected and already notified", other + "UPDATE relay_requests SET to_bot_id='bp2-c',redirected_from='bp1-b',state='notified',notified_at='t'", "notified", ""},
		{"claimed by another member of the cluster", other + "UPDATE relay_requests SET to_bot_id='bp2-c',cluster='haiku',state='delivered'", "delivered", `,"cluster":"haiku"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := bp1Core(t)
			as := bp1AsBot("bp1-a", "bp1-token-a")
			first := e.post(bp2Target, bp2Body("please answer", "bp2-stable", ""), as)
			v := e.json(first)
			request, turn := v["request_id"], v["turn_id"]
			if first.Code != http.StatusOK || request == nil || turn == nil {
				t.Fatalf("first send: %d %s", first.Code, first.Body)
			}
			if c.change != "" {
				apibotExec(t, e.c, c.change)
			}
			turns, messages := e.count("SELECT COUNT(*) FROM turns"), e.count("SELECT COUNT(*) FROM messages")
			for range 2 {
				w := e.post(bp2Target, bp2Body("please answer", "bp2-stable", c.extra), as)
				got := e.json(w)
				want := map[string]any{"request_id": request, "turn_id": turn, "message_id": nil, "delivery": c.state, "state": c.state}
				if w.Code != http.StatusOK || len(got) != len(want) {
					t.Fatalf("resend: %d %s, want %v", w.Code, w.Body, want)
				}
				for k, x := range want {
					if got[k] != x {
						t.Fatalf("resend %s: %s, want %v", k, w.Body, want)
					}
				}
			}
			if w := e.post(bp2Target, bp2Body("something else", "bp2-stable", c.extra), as); w.Code != http.StatusConflict || e.json(w)["reason"] != "client_request_id reused with different request" {
				t.Fatalf("the same id with another text: %d %s", w.Code, w.Body)
			}
			if e.count("SELECT COUNT(*) FROM relay_requests") != 1 || e.count("SELECT COUNT(*) FROM relay_requests WHERE id=? AND state=?", request, c.state) != 1 {
				t.Fatal("a resend must neither add a request nor change the stored one")
			}
			if n, m := e.count("SELECT COUNT(*) FROM turns"), e.count("SELECT COUNT(*) FROM messages"); n != turns || m != messages {
				t.Fatalf("a resend delivered again: turns %d→%d, messages %d→%d", turns, n, messages, m)
			}
			if sent := e.herdrWrites(); len(sent) != 0 || len(e.upstream()) != 0 {
				t.Fatalf("herdr %+v upstream %+v", sent, e.upstream())
			}
		})
	}
}

func TestTheSameRequestIDFromAnotherSenderIsItsOwnRequest(t *testing.T) {
	e := bp1Core(t)
	apibotExec(t, e.c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('bp2-d','bp1-p','bp2-d','claude','bp2-token-d','t','user')")
	first := e.json(e.post(bp2Target, bp2Body("from a", "bp2-shared", ""), bp1AsBot("bp1-a", "bp1-token-a")))
	w := e.post(bp2Target, bp2Body("from d", "bp2-shared", ""), bp1AsBot("bp2-d", "bp2-token-d"))
	second := e.json(w)
	if w.Code != http.StatusAccepted || second["delivery"] != "pending" || second["request_id"] == nil || second["request_id"] == first["request_id"] {
		t.Fatalf("%v then %d %s", first, w.Code, w.Body)
	}
	if e.count("SELECT COUNT(*) FROM relay_requests WHERE client_request_id='bp2-shared' AND state='pending'") != 2 || e.count("SELECT COUNT(*) FROM turns") != 1 {
		t.Fatal("each sender keeps its own request, and the second waits for the queue slot")
	}
}
