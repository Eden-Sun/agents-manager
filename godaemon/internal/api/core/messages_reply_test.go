package core

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func convBot(conv string) string {
	if bot, ok := strings.CutSuffix(conv, "-conv"); ok {
		return bot
	}
	return "b"
}

func (e *env) message(t *testing.T, id, conv, role, content, created string, extra string) {
	t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "INSERT OR IGNORE INTO conversations (id, bot_id, created_at) VALUES (?, ?, 't')", conv, convBot(conv))
		if err != nil {
			return err
		}
		_, err = q.ExecContext(context.Background(), "INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,?,?,?,'web',?)", id, conv, role, content, created)
		if err == nil && extra != "" {
			_, err = q.ExecContext(context.Background(), "UPDATE messages SET "+extra+" WHERE id=?", id)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAQuotedPromptCarriesTheResolvedQuote(t *testing.T) {
	e := newEnv(t)
	e.f.tz = "Asia/Taipei"
	e.message(t, "ma", "c", "assistant", "先把 API 拆開", "2026-12-04T01:54:00Z", "")
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"好","reply_quote":{"message_id":"ma","quote":"  先把\tAPI\u0007 拆開 "}}`, asUser)
	if w.Code != http.StatusOK || len(e.f.relays) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := e.f.relays[0].ReplyJSON
	want := `{"message_id":"ma","who":"assistant","when":"2026-12-04 09:54","quote":"先把 API 拆開"}`
	if got == nil || *got != want {
		t.Fatalf("reply = %v", got)
	}
}

func TestReplyQuoteRefusalsMatchRust(t *testing.T) {
	e := newEnv(t)
	e.message(t, "ms", "c", "system", "note", "2026-12-04T01:54:00Z", "")
	e.message(t, "mb", "c", "assistant", "   ", "2026-12-04T01:54:00Z", "")
	e.message(t, "mr", "c", "user", "x", "2026-12-04T01:54:00Z", "rewound_at='t'")
	e.message(t, "mt", "c", "user", "x", "not-a-time", "")
	e.message(t, "mo", "cx-conv", "assistant", "x", "2026-12-04T01:54:00Z", "")
	e.message(t, "mi", "c", "assistant", "x", "2026-12-04T01:54:00Z", "incomplete=1")
	for _, c := range []struct{ body, reason string }{
		{`{"text":"x","submit_draft":true,"expect_draft_token":"d","reply_quote":{"message_id":"ms","quote":"q"}}`, "reply_quote_with_submit_draft"},
		{`{"text":"  /clear","reply_quote":{"message_id":"ms","quote":"q"}}`, "reply_quote_with_command"},
		{`{"text":"x","reply_quote":{"message_id":"ms","quote":" \n\t "}}`, "reply_quote_empty"},
		{`{"text":"x","reply_quote":{"message_id":"ms","quote":"` + strings.Repeat("字", maxQuoteChars+1) + `"}}`, "reply_quote_too_long"},
		{`{"text":"x","reply_quote":{"message_id":"nope","quote":"q"}}`, "reply_target_not_found"},
		{`{"text":"x","reply_quote":{"message_id":"mr","quote":"q"}}`, "reply_target_not_found"},
		{`{"text":"x","reply_quote":{"message_id":"mo","quote":"q"}}`, "reply_target_not_found"},
		{`{"text":"x","reply_quote":{"message_id":"mi","quote":"q"}}`, "reply_target_not_found"},
		{`{"text":"x","reply_quote":{"message_id":"ms","quote":"q"}}`, "reply_target_not_quotable"},
		{`{"text":"x","reply_quote":{"message_id":"mb","quote":"q"}}`, "reply_target_not_quotable"},
		{`{"text":"x","reply_quote":{"message_id":"mt","quote":"q"}}`, "reply_target_not_quotable"},
	} {
		w := e.do(http.MethodPost, "/api/bots/b/prompt", c.body, asUser)
		if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != `{"error":"bad_request","reason":"`+c.reason+`","sent":false}` {
			t.Fatalf("%s: %d %s", c.reason, w.Code, w.Body)
		}
	}
	e.calls(t, "")
}

func TestQuoteHelpersAreAmBaseRules(t *testing.T) {
	if got, why := cleanQuote("  a\tb\u0007c\r\nd  "); got != "a bc\nd" || why != "" {
		t.Fatalf("%q %q", got, why)
	}
	if got, why := cleanQuote(strings.Repeat("字", maxQuoteChars)); why != "" || len([]rune(got)) != maxQuoteChars {
		t.Fatal(why)
	}
	loc, _ := time.LoadLocation("Asia/Taipei")
	now := time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC)
	if got := whenLabel(time.Date(2026, 12, 5, 1, 54, 0, 0, time.UTC), now, loc); got != "09:54" {
		t.Fatal(got)
	}
	if got := whenLabel(time.Date(2026, 12, 4, 1, 54, 0, 0, time.UTC), now, loc); got != "2026-12-04 09:54" {
		t.Fatal(got)
	}
	if _, ok := whoForRole("system"); ok {
		t.Fatal("system")
	}
}

func TestReplyQuoteSQLIsRustsWordForWord(t *testing.T) {
	if replyTargetSQL != "SELECT m.role, m.content, m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id\n          WHERE m.id = ? AND c.bot_id = ? AND m.rewound_at IS NULL AND m.incomplete = 0" {
		t.Fatal("replyTargetSQL drifted")
	}
}

func TestAQuotedMessageTimeIsReadTheWayChronoReadsIt(t *testing.T) {
	e := newEnv(t)
	e.f.tz = "Asia/Taipei"
	for i, c := range []struct{ created, when string }{
		{"2026-12-04 01:54:00+00:00", "2026-12-04 09:54"},
		{"2026-12-04 01:54:00.123+0000", "2026-12-04 09:54"},
		{"2026-12-04 01:54:00 UTC", "2026-12-04 09:54"},
		{"2026-12-04 09:54:00 −08:00", "2026-12-05 01:54"},
		{"2016-12-31 15:59:60.5Z", "2016-12-31 23:59"},
		{"+12026-12-04 01:54:00Z", "+12026-12-04 09:54"},
	} {
		id := fmt.Sprintf("m%d", i)
		e.message(t, id, "c", "assistant", "x", c.created, "")
		w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"好","reply_quote":{"message_id":"`+id+`","quote":"x"}}`, asUser)
		if w.Code != http.StatusOK || len(e.f.relays) != i+1 {
			t.Fatalf("%s: %d %s", c.created, w.Code, w.Body)
		}
		want := `{"message_id":"` + id + `","who":"assistant","when":"` + c.when + `","quote":"x"}`
		if got := e.f.relays[i].ReplyJSON; got == nil || *got != want {
			t.Fatalf("%s: reply = %v", c.created, *got)
		}
	}
}

func TestAFarFutureQuoteUsesChronoTzsLastOffset(t *testing.T) {
	for _, c := range []struct{ tz, created, when string }{
		{"America/New_York", "+12026-07-01 12:00:00 UTC", "+12026-07-01 07:00"},
		{"America/New_York", "2100-07-01 12:00:00Z", "2100-07-01 07:00"},
		{"America/New_York", "2099-07-01 12:00:00Z", "2099-07-01 08:00"},
		{"America/New_York", "2099-11-01 05:59:59Z", "2099-11-01 01:59"},
		{"America/New_York", "2099-11-01 06:00:00Z", "2099-11-01 01:00"},
		{"Australia/Sydney", "2100-07-01 12:00:00Z", "2100-07-01 23:00"},
		{"Australia/Sydney", "2099-07-01 12:00:00Z", "2099-07-01 22:00"},
	} {
		e := newEnv(t)
		e.f.tz = c.tz
		e.message(t, "m", "c", "assistant", "x", c.created, "")
		w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"好","reply_quote":{"message_id":"m","quote":"x"}}`, asUser)
		want := `{"message_id":"m","who":"assistant","when":"` + c.when + `","quote":"x"}`
		if w.Code != http.StatusOK || len(e.f.relays) != 1 || e.f.relays[0].ReplyJSON == nil || *e.f.relays[0].ReplyJSON != want {
			t.Fatalf("%s %s: %d %s %v", c.tz, c.created, w.Code, w.Body, e.f.relays)
		}
	}
}

func TestTheSameDayCheckAlsoUsesChronoTzForNow(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2100, 7, 1, 3, 0, 0, 0, time.UTC)
	now := time.Date(2100, 7, 1, 4, 30, 0, 0, time.UTC)
	if got := whenLabel(at, now, loc); got != "22:00" {
		t.Fatal(got)
	}
}

func TestAQuotedPromptWithoutTheUsersTimeZoneIsRefusedNotLabelledInTheDefault(t *testing.T) {
	e := newEnv(t)
	e.f.agentsErr = notWired("ConfigReader")
	e.message(t, "ma", "c", "assistant", "先把 API 拆開", "2026-12-04T01:54:00Z", "")
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"好","reply_quote":{"message_id":"ma","quote":"先把"}}`, asUser)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"what":"ConfigReader"`) || len(e.f.relays) != 0 {
		t.Fatalf("an unreadable [agents] config must refuse the quote like an unwired port, got %d %s relays=%d", w.Code, w.Body, len(e.f.relays))
	}
}

func TestAnUnknownTimeZoneNameStillFallsBackToTaipeiLikeRust(t *testing.T) {
	e := newEnv(t)
	e.f.tz = "Mars/Olympus"
	e.message(t, "ma", "c", "assistant", "先把 API 拆開", "2026-12-04T01:54:00Z", "")
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"好","reply_quote":{"message_id":"ma","quote":"先把"}}`, asUser)
	if w.Code != http.StatusOK || len(e.f.relays) != 1 || e.f.relays[0].ReplyJSON == nil || !strings.Contains(*e.f.relays[0].ReplyJSON, `"when":"2026-12-04 09:54"`) {
		t.Fatalf("%d %s %v", w.Code, w.Body, e.f.relays)
	}
}
