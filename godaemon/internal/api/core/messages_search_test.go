package core

import (
	"encoding/json"
	"net/http"
	"os"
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
	for _, q := range []string{"q=x&limit=abc", "q=x&q=y", "q=x&limit="} {
		if w := e.do(http.MethodGet, "/api/search/messages?"+q, "", asUser); w.Code != http.StatusTeapot {
			t.Fatalf("%s: %d", q, w.Code)
		}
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

func TestSearchSQLIsRustsWordForWord(t *testing.T) {
	src, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), searchMessagesSQL) {
		t.Fatal("searchMessagesSQL drifted from daemon/src/api.rs search_messages")
	}
}

func TestLowercasingFollowsRustForDottedIAndSigmaBetweenLetters(t *testing.T) {
	if got := string(lowerString("İ")); got != "i̇" {
		t.Fatalf("dotted I: %q", got)
	}
	if got := string(lowerString("AΣB")); got != "aσb" {
		t.Fatalf("sigma between letters: %q", got)
	}
	if got := string(lowerString("AΣ")); got != "aς" {
		t.Fatalf("final sigma: %q", got)
	}
}

func TestAHaystackShorterThanTheNeedleIsNotAMatch(t *testing.T) {
	if startsWithCI([]rune("ab"), []rune("abc")) {
		t.Fatal("short haystack matched")
	}
	if !startsWithCI([]rune("ABC"), []rune("abc")) {
		t.Fatal("case-insensitive prefix missed")
	}
}
