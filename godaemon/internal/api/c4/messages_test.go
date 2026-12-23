package c4

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const (
	msgBotToken  = "bot-token-msg-b1-0123456789abcdef0123"
	msgOldToken  = "bot-token-msg-b2-0123456789abcdef0123"
	msgMemberTok = "bot-token-msg-b3-0123456789abcdef0123"
)

const messagesSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'proj one', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('b1', 'p1', 'alpha', 'claude', '` + msgBotToken + `', '2026-01-01T00:00:00Z'),
  ('b2', 'p1', 'old', 'claude', '` + msgOldToken + `', '2026-01-01T00:00:00Z'),
  ('b3', 'p1', 'member', 'claude', '` + msgMemberTok + `', '2026-01-01T00:00:00Z');
UPDATE bots SET deleted_at = '2026-01-02T00:00:00Z' WHERE id = 'b2';
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1', 'b1', '2026-01-01T00:00:00Z'), ('c2', 'b2', '2026-01-01T00:00:00Z');
INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at, completed_at, awaits_start, awaits_idle, start_error, delivery_verified, auto_resend) VALUES
  ('t1', 'c1', 'web', 'completed', 'ok', 'crid-user-1', '2026-01-01T00:00:01Z', '2026-01-01T00:00:02Z', 0, 0, NULL, 1, 1),
  ('t2', 'c1', 'web', 'queued', 'pending', 'crid-queued', '2026-01-01T00:00:05Z', NULL, 0, 1, NULL, 1, 1),
  ('t3', 'c1', 'web', 'in_flight', 'pending', 'crid-flight', '2026-01-01T00:00:06Z', NULL, 0, 0, 'boom', 0, 0),
  ('t4', 'c1', 'external', 'completed', 'ok', 'relay-request:rq1', '2026-01-01T00:00:02Z', '2026-01-01T00:00:03Z', 0, 0, NULL, 1, 1),
  ('t5', 'c2', 'web', 'completed', 'ok', 'crid-old', '2026-01-01T00:00:01Z', '2026-01-01T00:00:02Z', 0, 0, NULL, 1, 1);
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, relay_from, relay_unverified, created_at, reply_quote_json, keep_warm) VALUES
  ('m1', 'c1', 't1', 'user', 'hello 100% a_b', 'web', 0, NULL, 0, '2026-01-01T00:00:01.000Z', NULL, 0),
  ('m2', 'c1', 't1', 'assistant', 'the quick brown fox jumps over the lazy dog again and again', 'hook', 0, NULL, 0, '2026-01-01T00:00:02.000Z', NULL, 0),
  ('m3', 'c1', 't1', 'assistant', 'the quick brown fox jumps over the lazy dog again and agin', 'terminal_fallback', 1, NULL, 0, '2026-01-01T00:00:03.000Z', NULL, 0),
  ('m4', 'c1', 't4', 'user', 'relay body', 'web', 0, 'b2', 0, '2026-01-01T00:00:04.000Z', '{"message_id":"m1","who":"user","when":"2026-01-01 09:00","quote":"hi"}', 0),
  ('m5', 'c1', 't4', 'user', 'from share', 'web', 0, 'share', 0, '2026-01-01T00:00:05.000Z', NULL, 0),
  ('m6', 'c1', 't4', 'user', 'daemon note', 'system', 0, 'daemon', 0, '2026-01-01T00:00:06.000Z', NULL, 0),
  ('m7', 'c1', 't3', 'assistant', 'streaming', 'hook', 1, NULL, 0, '2026-01-01T00:00:07.000Z', NULL, 1),
  ('m8', 'c1', 't2', 'user', 'queued text', 'web', 0, NULL, 0, '2026-01-01T00:00:08.000Z', 'not json', 0),
  ('m9', 'c1', 't1', 'system', 'system line', 'system', 0, NULL, 0, '2026-01-01T00:00:09.000Z', NULL, 0),
  ('m10', 'c2', 't5', 'user', 'old bot message', 'web', 0, NULL, 0, '2026-01-01T00:00:01.000Z', NULL, 0);
INSERT INTO relay_requests (id, from_bot_id, to_bot_id, client_request_id, prompt_text, attachments_json, state, created_at, cluster) VALUES
  ('rq1', 'b1', 'b3', 'req-1', 'work', '[]', 'delivered', '2026-01-01T00:00:00Z', 'team');
INSERT INTO ledger_items (id, project_id, code_no, source_message_id, source_turn_id, ordinal, title, status, created_at, updated_at) VALUES
  ('L1', 'p1', 7, 'm8', 't2', 0, 'owe the user', 'untriaged', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`

func messagesDB(t *testing.T, extra string) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	fresh, err := os.ReadFile("../../schemaguard/fresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	rw.SetMaxOpenConns(1)
	seed := fmt.Sprintf("PRAGMA user_version = %d;\n", schemaguard.PinnedVersion) + messagesSeed + extra
	if _, err := rw.Exec(string(fresh) + seed); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return ro
}

func decode(t *testing.T, body string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return v
}

func messagesChain(t *testing.T, d *sql.DB) (http.Handler, *depstest.Unhandled) {
	t.Helper()
	up := depstest.Live(t, deps.Deps{DB: d, UIToken: auth.Fixed(uiToken)})
	return routes.Handler(http.NotFoundHandler()), up
}

func msgIDs(t *testing.T, body string) []string {
	t.Helper()
	v := decode(t, body).(map[string]any)
	out := []string{}
	for _, m := range v["messages"].([]any) {
		out = append(out, m.(map[string]any)["id"].(string))
	}
	return out
}

func turnIDs(t *testing.T, body string) []string {
	t.Helper()
	v := decode(t, body).(map[string]any)
	out := []string{}
	for _, m := range v["turns"].([]any) {
		out = append(out, m.(map[string]any)["id"].(string))
	}
	return out
}

func msgByID(t *testing.T, body, id string) map[string]any {
	t.Helper()
	for _, m := range decode(t, body).(map[string]any)["messages"].([]any) {
		if mm := m.(map[string]any); mm["id"] == id {
			return mm
		}
	}
	t.Fatalf("message %s not in %s", id, body)
	return nil
}

func TestDefaultPageIsTheWholeConversationOldestFirstWithoutTheFallbackDuplicate(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/b1/messages", asUser())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if got, want := msgIDs(t, rec.Body.String()), []string{"m1", "m2", "m4", "m5", "m6", "m7", "m8", "m9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v want %v", got, want)
	}
	if got, want := turnIDs(t, rec.Body.String()), []string{"t3", "t2", "t4", "t1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("turns = %v want %v", got, want)
	}
	v := decode(t, rec.Body.String()).(map[string]any)
	if v["bot_id"] != "b1" || v["conversation_id"] != "c1" || v["has_more"] != false {
		t.Fatalf("envelope = %s", rec.Body.String())
	}
}

func TestLimitPagesFromTheNewestEndAndClampsToTheRange(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/b1/messages?limit=3", asUser())
	if got, want := msgIDs(t, rec.Body.String()), []string{"m7", "m8", "m9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("limit=3 ids = %v want %v", got, want)
	}
	if v := decode(t, rec.Body.String()).(map[string]any); v["has_more"] != true {
		t.Fatalf("limit=3 has_more: %s", rec.Body.String())
	}
	if got := msgIDs(t, do(h, "/api/bots/b1/messages?limit=0", asUser()).Body.String()); len(got) != 1 || got[0] != "m9" {
		t.Fatalf("limit=0 should clamp to 1, got %v", got)
	}
	if got := msgIDs(t, do(h, "/api/bots/b1/messages?limit=abc", asUser()).Body.String()); len(got) != 8 {
		t.Fatalf("limit=abc should use the default, got %v", got)
	}
	if got := msgIDs(t, do(h, "/api/bots/b1/messages?limit=99999", asUser()).Body.String()); len(got) != 8 {
		t.Fatalf("limit=99999 should clamp to 500, got %v", got)
	}
	if got := msgIDs(t, do(h, "/api/bots/b1/messages?limit=2&limit=3", asUser()).Body.String()); len(got) != 3 {
		t.Fatalf("repeated limit should use the last value, got %v", got)
	}
}

func TestBeforeReturnsTheEarlierPageAndEmptyIsTheFirstPage(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/b1/messages?before=m7", asUser())
	if got, want := msgIDs(t, rec.Body.String()), []string{"m1", "m2", "m4", "m5", "m6"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before=m7 ids = %v want %v", got, want)
	}
	first := do(h, "/api/bots/b1/messages", asUser()).Body.String()
	if empty := do(h, "/api/bots/b1/messages?before=", asUser()).Body.String(); empty != first {
		t.Fatalf("before= should equal no before\n%s\n%s", empty, first)
	}
}

func TestBeforeErrorsNameTheReason(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/b1/messages?before=nope", asUser())
	if rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"not_found","message_id":"nope","reason":"before_message_gone","what":"before message"}` {
		t.Fatalf("gone = %d %s", rec.Code, rec.Body.String())
	}
	rec = do(h, "/api/bots/b1/messages?before=m10", asUser())
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"reason":"before_message_not_in_conversation"`) {
		t.Fatalf("other conversation = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTurnFilterNarrowsMessagesWhileQueuedTurnsStillShow(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/b1/messages?turn_id=t1", asUser())
	if got, want := msgIDs(t, rec.Body.String()), []string{"m1", "m2", "m9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("turn_id=t1 ids = %v want %v", got, want)
	}
	rec = do(h, "/api/bots/b1/messages?turn_id=nope", asUser())
	if got := msgIDs(t, rec.Body.String()); len(got) != 0 {
		t.Fatalf("unknown turn ids = %v", got)
	}
	if got, want := turnIDs(t, rec.Body.String()), []string{"t3", "t2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unknown turn turns = %v want %v", got, want)
	}
}

func TestRoleFilterAndBadRole(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	if got, want := msgIDs(t, do(h, "/api/bots/b1/messages?role=user", asUser()).Body.String()), []string{"m1", "m4", "m5", "m6", "m8"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("role=user ids = %v want %v", got, want)
	}
	if got := msgIDs(t, do(h, "/api/bots/b1/messages?role=system", asUser()).Body.String()); !reflect.DeepEqual(got, []string{"m9"}) {
		t.Fatalf("role=system ids = %v", got)
	}
	rec := do(h, "/api/bots/b1/messages?role=bogus", asUser())
	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"bad_request","message":"bad role `+"`bogus`"+`"}` {
		t.Fatalf("bogus role = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRelayFromNamesOnlyTheRealSenderAndShareSourceIsRewritten(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	body := do(h, "/api/bots/b1/messages", asUser()).Body.String()
	m4 := msgByID(t, body, "m4")
	if m4["relay_from_name"] != "old" || m4["relay_from_deleted"] != true || m4["relay_from_project_id"] != "p1" {
		t.Fatalf("m4 = %v", m4)
	}
	m5 := msgByID(t, body, "m5")
	if m5["source"] != "share" || m5["relay_from_name"] != nil {
		t.Fatalf("m5 = %v", m5)
	}
	if m6 := msgByID(t, body, "m6"); m6["relay_from_name"] != nil || m6["source"] != "system" {
		t.Fatalf("m6 = %v", m6)
	}
}

func TestClusterDispatchStampsTheMemberThatTookTheWork(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	body := do(h, "/api/bots/b1/messages", asUser()).Body.String()
	m4 := msgByID(t, body, "m4")
	if m4["via_cluster"] != "team" || m4["assignee_bot_id"] != "b3" || m4["assignee_name"] != "member" {
		t.Fatalf("m4 cluster = %v", m4)
	}
	if m1 := msgByID(t, body, "m1"); m1["via_cluster"] != nil {
		t.Fatalf("plain message stamped: %v", m1)
	}
}

func TestReplyQuoteParsesOnlyWhenWhole(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	body := do(h, "/api/bots/b1/messages", asUser()).Body.String()
	want := map[string]any{"message_id": "m1", "who": "user", "when": "2026-01-01 09:00", "quote": "hi"}
	if rq := msgByID(t, body, "m4")["reply_quote"]; !reflect.DeepEqual(rq, want) {
		t.Fatalf("m4 reply_quote = %v", rq)
	}
	if rq := msgByID(t, body, "m8")["reply_quote"]; rq != nil {
		t.Fatalf("invalid reply quote = %v", rq)
	}
	if rq := msgByID(t, body, "m1")["reply_quote"]; rq != nil {
		t.Fatalf("no reply quote = %v", rq)
	}
}

func TestLedgerItemsAttachOnlyWhereThereAreSome(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	body := do(h, "/api/bots/b1/messages", asUser()).Body.String()
	items := msgByID(t, body, "m8")["ledger_items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["code"] != "L7" || items[0].(map[string]any)["title"] != "owe the user" {
		t.Fatalf("ledger = %v", items)
	}
	if _, has := msgByID(t, body, "m1")["ledger_items"]; has {
		t.Fatal("ledger_items key on a message without items")
	}
}

func TestMessageFieldsKeepTheirWireTypes(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	body := do(h, "/api/bots/b1/messages?role=assistant&limit=10", asUser()).Body.String()
	m7 := msgByID(t, body, "m7")
	if m7["keep_warm"] != true || m7["incomplete"] != float64(1) || m7["seq"] != float64(7) || m7["turn_id"] != "t3" {
		t.Fatalf("m7 = %v", m7)
	}
	if m7["attachments_json"] != nil || m7["relay_unverified"] != float64(0) {
		t.Fatalf("m7 scalars = %v", m7)
	}
}

func TestPruneKeepsTheCompleteReplyAndDropsOnlyTheNearDuplicate(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	ids := msgIDs(t, do(h, "/api/bots/b1/messages", asUser()).Body.String())
	for _, id := range ids {
		if id == "m3" {
			t.Fatal("near-duplicate terminal fallback kept")
		}
	}
	if !contains(ids, "m2") {
		t.Fatal("complete reply dropped")
	}
}

func TestSameOrNearlySameReplyRules(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"", "x", false},
		{"Hello  World", "hello world", true},
		{"done.", "Done!", true},
		{"short one", "short two", false},
		{"the quick brown fox jumps over the lazy dog", "the quick brown fox jumps over the lazy dog!", true},
		{strings.Repeat("abc ", 300), strings.Repeat("abc ", 300) + "zzz", true},
	}
	for _, c := range cases {
		if got := sameOrNearlySameReply(c.a, c.b); got != c.want {
			t.Errorf("sameOrNearlySameReply(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestBotReadsItsOwnMessagesWithoutRust(t *testing.T) {
	h, up := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/b1/messages", asBot("b1", msgBotToken))
	if rec.Code != http.StatusOK || len(up.Seen()) != 0 {
		t.Fatalf("own bot = %d hits=%d body=%s", rec.Code, len(up.Seen()), rec.Body.String())
	}
	if got, want := msgIDs(t, rec.Body.String()), []string{"m1", "m2", "m4", "m5", "m6", "m7", "m8", "m9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v want %v", got, want)
	}
}

func TestBotsOutsideTheConversationsProjectCannotReadIt(t *testing.T) {
	const outsider = "bot-token-msg-bx-0123456789abcdef0123"
	extra := `INSERT INTO projects (id, path, label, created_at) VALUES ('p2', '/tmp/p2', 'proj two', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bx', 'p2', 'outsider', 'claude', '` + outsider + `', '2026-01-01T00:00:00Z');`
	h, _ := messagesChain(t, messagesDB(t, extra))
	for _, caller := range []struct{ id, token string }{{"bx", outsider}, {"b3", msgMemberTok}} {
		rec := do(h, "/api/bots/b1/messages", asBot(caller.id, caller.token))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"bot_resource_scope"`) {
			t.Errorf("%s reading b1 = %d body=%s, want 403 bot_resource_scope", caller.id, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "messages") {
			t.Errorf("%s got message content: %s", caller.id, rec.Body.String())
		}
	}
}

func TestBotWithoutAConversationAndNoStoreIsNotWiredAndNothingIsWritten(t *testing.T) {
	d := messagesDB(t, "")
	h, up := messagesChain(t, d)
	rec := do(h, "/api/bots/b3/messages", asUser())
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` || len(up.Seen()) != 0 {
		t.Fatalf("no conversation = %d %s unhandled %v", rec.Code, rec.Body.String(), up.Seen())
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM conversations WHERE bot_id = 'b3'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("conversation rows for b3 = %d, %v", n, err)
	}
}

func TestUnknownBotIsNotFoundAndADeletedBotStillReadsItsHistory(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/nobody/messages", asUser())
	if rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"not_found","what":"bot"}` {
		t.Fatalf("unknown = %d %s", rec.Code, rec.Body.String())
	}
	if got := msgIDs(t, do(h, "/api/bots/b2/messages", asUser()).Body.String()); !reflect.DeepEqual(got, []string{"m10"}) {
		t.Fatalf("deleted bot ids = %v", got)
	}
}

func TestMessagesUnboundFailsClosed(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	deps.Reset()
	if rec := do(h, "/api/bots/b1/messages", asUser()); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unbound = %d", rec.Code)
	}
}

func TestAnonymousIsRefusedWith401AndNeverReachesRust(t *testing.T) {
	h, up := messagesChain(t, messagesDB(t, ""))
	rec := do(h, "/api/bots/b1/messages", nil)
	if rec.Code != http.StatusUnauthorized || rec.Body.String() != `{"error":"missing or bad API credential"}` || len(up.Seen()) != 0 {
		t.Fatalf("anonymous = %d %s hits=%d", rec.Code, rec.Body.String(), len(up.Seen()))
	}
}

func TestMessagesPathUTF8AfterAuthorization(t *testing.T) {
	h, up := messagesChain(t, messagesDB(t, ""))
	path := "/api/bots/%FF/messages"
	rec := do(h, path, asUser())
	if rec.Code != http.StatusBadRequest || decode(t, rec.Body.String()).(map[string]any)["message"] != "Invalid URL: Invalid UTF-8 in `id`" {
		t.Fatalf("user: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(h, path, nil); rec.Code != http.StatusUnauthorized || len(up.Seen()) != 0 {
		t.Fatalf("anonymous: %d %s, forwarded %d", rec.Code, rec.Body.String(), len(up.Seen()))
	}
}

func TestMessagesFiltersPreserveQueryTextAndUseLastValue(t *testing.T) {
	h, _ := messagesChain(t, messagesDB(t, ""))
	for _, raw := range []string{"%", "x;y"} {
		t.Run(raw, func(t *testing.T) {
			base := "/api/bots/b1/messages?"
			role := do(h, base+"role="+raw, asUser())
			if role.Code != http.StatusBadRequest || decode(t, role.Body.String()).(map[string]any)["message"] != "bad role `"+raw+"`" {
				t.Errorf("role: %d %s", role.Code, role.Body.String())
			}
			turn := do(h, base+"turn_id="+raw, asUser())
			if turn.Code != http.StatusOK || len(msgIDs(t, turn.Body.String())) != 0 {
				t.Errorf("turn: %d %s", turn.Code, turn.Body.String())
			}
			before := do(h, base+"before="+raw, asUser())
			body := decode(t, before.Body.String()).(map[string]any)
			if before.Code != http.StatusNotFound || body["reason"] != "before_message_gone" || body["message_id"] != raw {
				t.Errorf("before: %d %s", before.Code, before.Body.String())
			}
		})
	}
	const base = "/api/bots/b1/messages?"
	rec := do(h, base+"role=system&role=%", asUser())
	if rec.Code != http.StatusBadRequest {
		t.Errorf("last invalid role: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(h, base+"role=%&role=system", asUser())
	if rec.Code != http.StatusOK || !reflect.DeepEqual(msgIDs(t, rec.Body.String()), []string{"m9"}) {
		t.Errorf("last valid role: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMessagePageBytesMatchWholeEncoder(t *testing.T) {
	const id = "a<&>"
	const conv = "c\"\n"
	turns := []turn{{ID: "t&1"}}
	for _, page := range [][]map[string]any{{}, {messageJSON(message{ID: id, Content: strings.Repeat("<>&\n字", 2048)}), messageJSON(message{Content: "\xff"})}} {
		got, want := httptest.NewRecorder(), httptest.NewRecorder()
		writeMessages(got, id, conv, true, page, turns, 0)
		writeJSON(want, http.StatusOK, map[string]any{"bot_id": id, "conversation_id": conv, "has_more": true, "messages": page, "turns": turns})
		if got.Code != http.StatusOK || got.Body.String() != want.Body.String() {
			t.Fatalf("page of %d messages changed wire bytes", len(page))
		}
	}
}
