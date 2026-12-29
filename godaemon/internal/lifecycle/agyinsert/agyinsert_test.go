package agyinsert

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func setup(t *testing.T, steers string) (*db.CoreStore, *sql.DB) {
	t.Helper()
	store, path := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','agy','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, host, state, started_at) VALUES ('r','b','local','running','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','c','r','web','in_flight','ok','t');
CREATE TABLE IF NOT EXISTS codex_steers (bot_id TEXT NOT NULL, client_request_id TEXT NOT NULL, turn_id TEXT NOT NULL, text_hash TEXT NOT NULL, delivery TEXT NOT NULL, message_id TEXT, created_at TEXT NOT NULL, attachments_bound INTEGER NOT NULL DEFAULT 1, pending_attachments_json TEXT, PRIMARY KEY (bot_id, client_request_id));
`+steers)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return store, raw
}

func steerRow(id, content, delivery string) string {
	return "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m" + id + "','c','t1','user','" + content + "','web','t');\n" +
		"INSERT INTO codex_steers VALUES ('b','" + id + "','t1','h','" + delivery + "','m" + id + "','t',1,NULL);\n"
}

func delivery(t *testing.T, raw *sql.DB, id string) string {
	t.Helper()
	var d string
	if err := raw.QueryRow("SELECT delivery FROM codex_steers WHERE client_request_id=?", id).Scan(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTheOneUnprovenSteerMatchingTheInputIsConfirmedOnce(t *testing.T) {
	store, raw := setup(t, steerRow("1", "cancel the timer", "unknown")+steerRow("2", "something else", "unknown"))
	note, err := ConfirmByInput(context.Background(), store, "b", "r", "  cancel the timer\n")
	if err != nil || note == nil {
		t.Fatalf("note = %v, %v", note, err)
	}
	if note.Content != ConfirmedNote || note.Role != "system" || note.TurnID == nil || *note.TurnID != "t1" {
		t.Fatalf("note = %+v", note)
	}
	if delivery(t, raw, "1") != "ok" || delivery(t, raw, "2") != "unknown" {
		t.Fatal("only the matching steer is confirmed")
	}
	if again, err := ConfirmByInput(context.Background(), store, "b", "r", "cancel the timer"); err != nil || again != nil {
		t.Fatalf("again = %v, %v", again, err)
	}
}

func TestAnAmbiguousOrAlreadyProvenInputConfirmsNothing(t *testing.T) {
	store, raw := setup(t, steerRow("1", "same", "unknown")+steerRow("2", "same", "unknown")+steerRow("3", "done", "unverified"))
	for _, input := range []string{"same", "done", "never sent"} {
		if note, err := ConfirmByInput(context.Background(), store, "b", "r", input); err != nil || note != nil {
			t.Fatalf("%s: %v, %v", input, note, err)
		}
	}
	if delivery(t, raw, "1") != "unknown" {
		t.Fatal("ambiguous input must not pick one")
	}
}

func TestHeldReasonsAreReportedAsCodesAndForgottenWithTheirRun(t *testing.T) {
	h := NewHeld()
	why := func(s string) *string { return &s }
	if !h.Note("r", why("foreground_busy")) || h.Note("r", why("newer_hook")) {
		t.Fatal("only a changed code is a change")
	}
	for reason, code := range map[string]string{"composer_busy": "terminal_input", "no_pane": "terminal_unreadable", "hooks_unavailable": "hooks_unavailable", "anything": "checking"} {
		h.Note("x", why(reason))
		if got, _ := h.Code("x"); got != code {
			t.Fatalf("%s -> %s", reason, got)
		}
	}
	h.RetainRuns([]ports.RunID{"r"})
	if _, ok := h.Code("x"); ok {
		t.Fatal("inactive run is forgotten")
	}
	if !h.Note("r", nil) || h.Note("r", nil) {
		t.Fatal("clearing is a change once")
	}
}

func TestAlreadyInsertedDefersToReplayWhileAttachmentsAreUnbound(t *testing.T) {
	t.Parallel()
	h := TextHash("hi", nil)
	store, _ := setup(t, `INSERT INTO codex_steers (bot_id, client_request_id, turn_id, text_hash, delivery, message_id, created_at, attachments_bound) VALUES ('b','crid-unbound','t1','`+h+`','ok','m1','t',0), ('b','crid-bound','t1','`+h+`','ok','m2','t',1);`)
	in := &Inserter{d: Deps{Store: store}}
	bot := db.Bot{ID: "b", Kind: "agy"}
	out, err := in.AlreadyInserted(context.Background(), bot, "crid-unbound", "hi", nil)
	if err != nil || out != nil {
		t.Fatalf("unbound steer must defer to replay, got %+v, %v", out, err)
	}
	out, err = in.AlreadyInserted(context.Background(), bot, "crid-bound", "hi", nil)
	if err != nil || out == nil || out.MessageID != "m2" || out.TurnID != "t1" {
		t.Fatalf("bound steer must replay as steered, got %+v, %v", out, err)
	}
}
