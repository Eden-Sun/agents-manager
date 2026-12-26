package core

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

const searchSeed = `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, deleted_at) VALUES
  ('big', 'p', 'big', 'claude', 'hb', 't', 'user', 't'),
  ('mid', 'p', 'mid', 'claude', 'hm', 't', 'user', 't');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('cbig', 'big', 't'), ('cmid', 'mid', 't');
INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES
  ('l0', 'c', 'user', 'needle live', 'web', '2026-01-01T00:00:00.000Z'),
  ('b0', 'cbig', 'user', 'needle', 'web', 't'), ('b1', 'cbig', 'user', 'needle', 'web', 't'),
  ('b2', 'cbig', 'user', 'needle', 'web', 't'), ('b3', 'cbig', 'user', 'needle', 'web', 't'),
  ('b4', 'cbig', 'user', 'needle', 'web', 't'),
  ('m0', 'cmid', 'user', 'needle', 'web', 't'), ('m1', 'cmid', 'user', 'needle', 'web', 't'),
  ('m2', 'cmid', 'user', 'needle', 'web', 't'),
  ('zz-first', 'c', 'user', 'tiehit 先寫的', 'web', '2026-01-02T00:00:00.000Z'),
  ('aa-second', 'c', 'user', 'tiehit 後寫的', 'web', '2026-01-02T00:00:00.000Z'),
  ('call:c1', 'c', 'system', '{"type":"voice_call","lines":[{"text":"spokenonly"}]}', 'system', 't'),
  ('pct', 'c', 'user', '100% done', 'web', 't'), ('plain100', 'c', 'user', '1000 done', 'web', 't');
`

type searchOut struct {
	Q    string `json:"q"`
	Bots []struct {
		BotID      string `json:"bot_id"`
		BotDeleted bool   `json:"bot_deleted"`
		Hits       int64  `json:"hits"`
		Snippet    string `json:"snippet"`
	} `json:"bots"`
}

func (e *env) search(t *testing.T, query string) searchOut {
	t.Helper()
	w := e.do(http.MethodGet, "/api/search/messages?"+query, "", asUser)
	var out searchOut
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("%s: %d %s", query, w.Code, w.Body)
	}
	return out
}

func TestSearchKeepsLiveBotsAheadOfDeletedOnes(t *testing.T) {
	e := newEnvWith(t, searchSeed)
	ids := func(o searchOut) string {
		var s []string
		for _, b := range o.Bots {
			s = append(s, b.BotID)
		}
		return strings.Join(s, ",")
	}
	two := e.search(t, "q=needle&limit=2")
	if ids(two) != "b,big" || two.Bots[0].BotDeleted || !two.Bots[1].BotDeleted {
		t.Fatalf("%+v", two)
	}
	if got := ids(e.search(t, "q=needle&limit=10")); got != "b,big,mid" {
		t.Fatal(got)
	}
	if got := ids(e.search(t, "q=needle&limit=0")); got != "b" {
		t.Fatalf("limit clamps to 1: %s", got)
	}
}

func TestSearchSnippetIsTheLastWrittenHitWhenTimestampsTie(t *testing.T) {
	e := newEnvWith(t, searchSeed)
	out := e.search(t, "q=tiehit")
	if out.Bots[0].Hits != 2 || !strings.Contains(out.Bots[0].Snippet, "後寫的") {
		t.Fatalf("%+v", out)
	}
}

func TestLikeWildcardsTypedByTheUserAreLiteral(t *testing.T) {
	if likeEscape("100%") != `100\%` || likeEscape("a_b") != `a\_b` || likeEscape(`c:\path`) != `c:\\path` || likeEscape("plain") != "plain" {
		t.Fatal("escape")
	}
	e := newEnvWith(t, searchSeed)
	out := e.search(t, "q=100%25")
	if len(out.Bots) != 1 || out.Bots[0].Hits != 1 || out.Bots[0].Snippet != "100% done" {
		t.Fatalf("%+v", out)
	}
}

func TestAnEmptyNeedleAnswersNothingAndBadQueriesGoToRust(t *testing.T) {
	e := newEnvWith(t, searchSeed)
	want(t, e.do(http.MethodGet, "/api/search/messages?q=%20%20", "", asUser), http.StatusOK, `{"bots":[],"q":""}`)
	cases := []struct{ q, want string }{
		{"q=x&limit=abc", `{"error":"bad_request","message":"Failed to deserialize query string: limit: invalid digit found in string"}`},
		{"q=x&q=y", `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`q`" + `"}`},
		{"q=x&limit=", `{"error":"bad_request","message":"Failed to deserialize query string: limit: cannot parse integer from empty string"}`},
	}
	for _, c := range cases {
		want(t, e.do(http.MethodGet, "/api/search/messages?"+c.q, "", asUser), http.StatusBadRequest, c.want)
	}
	if w := e.do(http.MethodGet, "/api/search/messages?q=x", "", asPlain); w.Code != http.StatusForbidden {
		t.Fatalf("plain bot = %d %s", w.Code, w.Body)
	}
	if w := e.do(http.MethodGet, "/api/search/messages?q=needle", "", asAGM); w.Code != http.StatusOK {
		t.Fatalf("agm = %d %s", w.Code, w.Body)
	}
}

func TestTheSnippetIsTakenAroundTheHitNotFromTheStart(t *testing.T) {
	long := strings.Repeat("前", 80) + "命中在很後面" + strings.Repeat("後", 80)
	s := snippetAround(long, lowerString("命中"), 30)
	if !strings.Contains(s, "命中") || !strings.HasPrefix(s, "…") || utf8.RuneCountInString(s) > 34 {
		t.Fatal(s)
	}
	if s := snippetAround("資料夾選擇介面的問題", lowerString("資料夾"), 90); s != "資料夾選擇介面的問題" {
		t.Fatal(s)
	}
}

func TestAHitAfterACharThatGrowsWhenLowercasedStaysInBounds(t *testing.T) {
	content := strings.Repeat("İ", 40) + "命中"
	if s := snippetAround(content, lowerString("命中"), 90); !strings.Contains(s, "命中") {
		t.Fatal(s)
	}
	if s := snippetAround(content, lowerString("i\u0307"), 90); !strings.HasPrefix(s, "İ") {
		t.Fatal(s)
	}
	if got := string(lowerString("ΟΔΟΣ Σ")); got != "οδος σ" {
		t.Fatalf("final sigma: %q", got)
	}
}

func TestSearchSQLIsPinned(t *testing.T) {
	if searchMessagesSQL != "SELECT c.bot_id, b.deleted_at IS NOT NULL AS bot_deleted, COUNT(*) AS hits,\n                  (SELECT m2.content FROM messages m2\n                     JOIN conversations c2 ON c2.id = m2.conversation_id\n                    WHERE c2.bot_id = c.bot_id AND m2.content LIKE ?1 ESCAPE '\\' AND m2.id NOT LIKE 'call:%'\n                    ORDER BY m2.created_at DESC, m2.rowid DESC LIMIT 1) AS newest\n             FROM messages m\n             JOIN conversations c ON c.id = m.conversation_id\n             JOIN bots b ON b.id = c.bot_id\n            WHERE m.content LIKE ?1 ESCAPE '\\' AND m.id NOT LIKE 'call:%'\n            GROUP BY c.bot_id\n            ORDER BY bot_deleted ASC, hits DESC, c.bot_id\n            LIMIT ?2" {
		t.Fatal("searchMessagesSQL drifted")
	}
}

func TestTalkOfAVoiceCallIsNotASearchHit(t *testing.T) {
	e := newEnvWith(t, searchSeed)
	if got := e.search(t, "q=spokenonly&limit=10"); len(got.Bots) != 0 {
		t.Fatalf("%+v", got)
	}
}
