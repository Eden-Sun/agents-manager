//go:build linux

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAManualStartAfterACrashSendsTheWaitingMessageBeforeAPlainOne(t *testing.T) {
	e := phoneCore(t, phoneHome(t), nil)
	log := filepath.Join(e.home, "session.jsonl")
	if err := os.WriteFile(log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	e.h.log = log
	e.h.at = func(event string) {
		if event == "agent launched" {
			apibotExec(t, e.c, "UPDATE runs SET transcript_path='"+log+"' WHERE state='starting'")
		}
	}
	delete(e.h.agents, "w72-pane")
	e.h.mu.Unlock()
	conv := apibotScalar(t, e.c, "SELECT id FROM conversations WHERE bot_id='w72-b'")
	apibotExec(t, e.c, "UPDATE runs SET state='exited', ended_at='2026-12-12T01:00:00.000Z', native_session_id=NULL")
	apibotExec(t, e.c, "INSERT INTO turns(id,conversation_id,origin,status,delivery,prompt_text,awaits_start,created_at) VALUES('m2',?,'web','queued','pending','the waiting one',1,'2026-12-12T00:30:00.000Z')", conv)
	apibotExec(t, e.c, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('m2-m',?,'m2','user','the waiting one','web','2026-12-12T00:30:00.000Z')", conv)
	if w := e.send(http.MethodPost, "/api/bots/w72-b/start", `{}`); w.Code/100 != 2 {
		t.Fatal(w.Code, w.Body)
	}
	if up := apibotScalar(t, e.c, "SELECT up_at IS NOT NULL FROM runs WHERE state='running'"); up != "1" {
		t.Fatal("up_at was not recorded", e.runs())
	}
	w := e.send(http.MethodPost, "/api/bots/w72-b/prompt", `{"text":"the plain one"}`)
	if out := e.json(w); out["delivery"] != "queued" && (w.Code != http.StatusConflict || out["turn_id"] != "m2") {
		t.Fatal(w.Code, w.Body)
	}
	e.wait("the waiting message", func() bool {
		e.h.mu.Lock()
		defer e.h.mu.Unlock()
		return slices.Contains(e.h.typed, "the waiting one")
	})
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	if slices.Contains(e.h.typed, "the plain one") {
		t.Fatalf("typed %q", e.h.typed)
	}
}
