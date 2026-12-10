package core

import (
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const searchMessagesSQL = `SELECT c.bot_id, b.deleted_at IS NOT NULL AS bot_deleted, COUNT(*) AS hits,
                  (SELECT m2.content FROM messages m2
                     JOIN conversations c2 ON c2.id = m2.conversation_id
                    WHERE c2.bot_id = c.bot_id AND m2.content LIKE ?1 ESCAPE '\'
                    ORDER BY m2.created_at DESC, m2.rowid DESC LIMIT 1) AS newest
             FROM messages m
             JOIN conversations c ON c.id = m.conversation_id
             JOIN bots b ON b.id = c.bot_id
            WHERE m.content LIKE ?1 ESCAPE '\'
            GROUP BY c.bot_id
            ORDER BY bot_deleted ASC, hits DESC, c.bot_id
            LIMIT ?2`

func init() {
	deps.RouteGroup("/api/search/messages", Group, deps.UserAndBot, http.HandlerFunc(searchMessages))
}

func singleQuery(r *http.Request, keys ...string) (map[string]*string, bool) {
	q := r.URL.Query()
	out := map[string]*string{}
	for _, k := range keys {
		v, ok := q[k]
		if !ok {
			continue
		}
		if len(v) != 1 {
			return nil, false
		}
		out[k] = &v[0]
	}
	return out, true
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func lowerRune(r rune) []rune {
	if r == 'İ' {
		return []rune{'i', '̇'}
	}
	return []rune{unicode.ToLower(r)}
}

func isCased(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) }

func lowerString(s string) []rune {
	in := []rune(s)
	var out []rune
	for i, r := range in {
		if r == 'Σ' {
			before := false
			for j := i - 1; j >= 0; j-- {
				if isCased(in[j]) {
					before = true
					break
				}
				if !unicode.Is(unicode.Mn, in[j]) {
					break
				}
			}
			after := false
			for j := i + 1; j < len(in); j++ {
				if isCased(in[j]) {
					after = true
					break
				}
				if !unicode.Is(unicode.Mn, in[j]) {
					break
				}
			}
			if before && !after {
				out = append(out, 'ς')
				continue
			}
		}
		out = append(out, lowerRune(r)...)
	}
	return out
}

func startsWithCI(hay []rune, needle []rune) bool {
	var lows []rune
	for _, c := range hay {
		if len(lows) >= len(needle) {
			break
		}
		lows = append(lows, lowerRune(c)...)
	}
	if len(lows) < len(needle) {
		return false
	}
	for i, w := range needle {
		if lows[i] != w {
			return false
		}
	}
	return true
}

func snippetAround(content string, needle []rune, width int) string {
	chars := []rune(content)
	at := 0
	for i := 0; i <= len(chars); i++ {
		if startsWithCI(chars[i:], needle) {
			at = i
			break
		}
	}
	start := max(at-width/3, 0)
	end := min(start+width, len(chars))
	var b strings.Builder
	if start > 0 {
		b.WriteRune('…')
	}
	b.WriteString(string(chars[start:end]))
	if end < len(chars) {
		b.WriteRune('…')
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func searchMessages(w http.ResponseWriter, r *http.Request) {
	q, ok := singleQuery(r, "q", "limit")
	if !ok || (q["q"] != nil && !utf8.ValidString(*q["q"])) {
		deps.Proxy(w, r)
		return
	}
	limit := int64(200)
	if raw := q["limit"]; raw != nil {
		n, err := strconv.ParseInt(*raw, 10, 64)
		if err != nil {
			deps.Proxy(w, r)
			return
		}
		limit = n
	}
	needle := ""
	if q["q"] != nil {
		needle = strings.TrimSpace(*q["q"])
	}
	if needle == "" {
		apierr.JSON(w, http.StatusOK, map[string]any{"q": "", "bots": []any{}})
		return
	}
	limit = min(max(limit, 1), 1000)
	rows, err := deps.DB().QueryContext(r.Context(), searchMessagesSQL, "%"+likeEscape(needle)+"%", limit)
	if err != nil {
		apierr.Upstream(err).Write(w)
		return
	}
	defer rows.Close()
	lower := lowerString(needle)
	bots := []map[string]any{}
	for rows.Next() {
		var bot, newest string
		var deleted bool
		var hits int64
		if err := rows.Scan(&bot, &deleted, &hits, &newest); err != nil {
			apierr.Upstream(err).Write(w)
			return
		}
		bots = append(bots, map[string]any{"bot_id": bot, "bot_deleted": deleted, "hits": hits, "snippet": snippetAround(newest, lower, 90)})
	}
	if err := rows.Err(); err != nil {
		apierr.Upstream(err).Write(w)
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"q": needle, "bots": bots})
}
