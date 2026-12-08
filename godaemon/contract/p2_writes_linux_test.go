package contract

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type step struct {
	group, method, path, target, body string
	status                            int
	save                              string
}

var writeSteps = []step{
	{group: "lineage", method: "POST", path: "/api/projects/{id}/lineage", target: "/api/projects/pb/lineage", body: `{"line":"main","session_id":"s-root"}`, status: 200},
	{group: "lineage", method: "POST", path: "/api/projects/{id}/lineage", target: "/api/projects/pb/lineage", body: `{"line":"main","session_id":"s-root"}`, status: 409},
	{group: "lineage", method: "POST", path: "/api/projects/{id}/lineage/advance", target: "/api/projects/pb/lineage/advance", body: `{"line":"main","session_id":"s-two","summary":"next","context_tokens":10,"input_tokens":7}`, status: 200},
	{group: "lineage", method: "POST", path: "/api/projects/{id}/lineage/claim", target: "/api/projects/pb/lineage/claim", body: `{"line":"main","mode":"fork"}`, status: 200, save: "claim"},
	{group: "lineage", method: "PATCH", path: "/api/projects/{id}/lineage/claim/{claim_id}", target: "/api/projects/pb/lineage/claim/$claim", body: `{"work_session_id":"s-work"}`, status: 200},
	{group: "lineage", method: "POST", path: "/api/projects/{id}/lineage/claim/{claim_id}/abandon", target: "/api/projects/pb/lineage/claim/$claim/abandon", status: 200},
	{group: "lineage", method: "POST", path: "/api/projects/{id}/lineage/retire", target: "/api/projects/pb/lineage/retire", body: `{"session_id":"s-two"}`, status: 200},
	{group: "lineage", method: "POST", path: "/api/projects/{id}/lineage/claim", target: "/api/projects/nope/lineage/claim", body: `{"line":"main","mode":"fork"}`, status: 404},

	{group: "drafts", method: "PUT", path: "/api/drafts/{key}", target: "/api/drafts/bot:$BOT_B", body: `{"text":"hello","client_id":"c1"}`, status: 200},
	{group: "drafts", method: "PUT", path: "/api/drafts/{key}", target: "/api/drafts/bot:$BOT_B", body: `{"text":"hello","client_id":"c2"}`, status: 200},
	{group: "drafts", method: "PUT", path: "/api/drafts/{key}", target: "/api/drafts/bot:$BOT_B", body: `{"text":""}`, status: 200},
	{group: "drafts", method: "PUT", path: "/api/drafts/{key}", target: "/api/drafts/bot:$BOT_A", body: `{"text":"kept"}`, status: 200},
	{group: "drafts", method: "PUT", path: "/api/drafts/{key}", target: "/api/drafts/bot:gone", body: `{"text":"x"}`, status: 404},
	{group: "drafts", method: "PUT", path: "/api/drafts/{key}", target: "/api/drafts/nonsense", body: `{"text":"x"}`, status: 400},

	{group: "prefs", method: "PUT", path: "/api/identities/{name}/disabled", target: "/api/identities/cc0/disabled", body: `{"kind":"claude","disabled":true}`, status: 200},
	{group: "prefs", method: "PUT", path: "/api/identities/{name}/agy-kickstart", target: "/api/identities/ag1/agy-kickstart", body: `{"enabled":false}`, status: 200},
	{group: "prefs", method: "PUT", path: "/api/kinds/{kind}/disabled", target: "/api/kinds/grok/disabled", body: `{"disabled":true}`, status: 200},
	{group: "prefs", method: "PUT", path: "/api/identities/{name}/disabled", target: "/api/identities/cc0/disabled", body: `{"kind":"nope","disabled":true}`, status: 400},

	{group: "readmarks", method: "POST", path: "/api/bots/{id}/read", target: "/api/bots/$BOT_B/read", body: `{"message_id":"m-b"}`, status: 200},
	{group: "readmarks", method: "POST", path: "/api/bots/{id}/read", target: "/api/bots/$BOT_B/read", body: `{"at":"2020-01-01T00:00:00Z"}`, status: 200},
	{group: "readmarks", method: "POST", path: "/api/bots/{id}/read", target: "/api/bots/$BOT_B/read", body: `{"message_id":"m-none"}`, status: 400},
	{group: "readmarks", method: "POST", path: "/api/bots/{id}/read", target: "/api/bots/gone/read", body: `{}`, status: 404},

	{group: "ledger", method: "POST", path: "/api/projects/{id}/ledger", target: "/api/projects/pb/ledger", body: `{"title":"first promise","next_step":"do it"}`, status: 200, save: "item"},
	{group: "ledger", method: "POST", path: "/api/projects/{id}/ledger", target: "/api/projects/pb/ledger", body: `{"source_message_id":"m-b","items":[{"title":"part a"},{"title":"part b"}]}`, status: 200},
	{group: "ledger", method: "PATCH", path: "/api/projects/{id}/ledger/{item_id}", target: "/api/projects/pb/ledger/$item", body: `{"expected_version":1,"title":"renamed"}`, status: 200},
	{group: "ledger", method: "PATCH", path: "/api/projects/{id}/ledger/{item_id}", target: "/api/projects/pb/ledger/$item", body: `{"expected_version":1,"op":"cancel"}`, status: 409},
	{group: "ledger", method: "PATCH", path: "/api/projects/{id}/ledger/{item_id}", target: "/api/projects/pb/ledger/$item", body: `{"expected_version":2,"op":"cancel","close_reason":"done"}`, status: 200},
	{group: "ledger", method: "GET", path: "/api/projects/{id}/ledger", target: "/api/projects/pb/ledger", status: 200},

	{group: "outbox", method: "GET", path: "/api/bots/{id}/outbox", target: "/api/bots/$BOT_B/outbox", status: 200},
	{group: "outbox", method: "GET", path: "/api/bots/{id}/outbox/file", target: "/api/bots/$BOT_B/outbox/file?path=note.txt", status: 200},
	{group: "outbox", method: "DELETE", path: "/api/bots/{id}/outbox/file", target: "/api/bots/$BOT_B/outbox/file?path=note.txt", status: 204},
	{group: "outbox", method: "GET", path: "/api/bots/{id}/outbox", target: "/api/bots/$BOT_B/outbox", status: 200},
	{group: "outbox", method: "GET", path: "/api/bots/{id}/local-image", target: "/api/bots/$BOT_A/local-image?path=a.png", status: 200},

	{group: "misc", method: "PUT", path: "/api/model-mode", target: "/api/model-mode", body: `{"mode":"x"}`, status: 409},
	{group: "misc", method: "POST", path: "/api/fs/dirs", target: "/api/fs/dirs", body: `{"parent":"$HOME/browse","name":"made"}`, status: 200},
	{group: "misc", method: "POST", path: "/api/fs/dirs", target: "/api/fs/dirs", body: `{"parent":"$HOME/browse","name":"made"}`, status: 409},
	{group: "misc", method: "POST", path: "/api/fs/dirs", target: "/api/fs/dirs", body: `{"parent":"$HOME/missing","name":"x"}`, status: 400},
	{group: "misc", method: "GET", path: "/api/fs/dirs", target: "/api/fs/dirs?path=$HOME/browse", status: 200},
	{group: "misc", method: "GET", path: "/api/attachments/{id}", target: "/api/attachments/att-b", status: 200},
	{group: "misc", method: "GET", path: "/api/attachments/{id}", target: "/api/attachments/att-none", status: 404},
}

func openState(t *testing.T, target Target) *sql.DB {
	t.Helper()
	state, err := sql.Open("sqlite", "file:"+filepath.Join(target.DataDir, "db.sqlite3")+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	return state
}

func seed(t *testing.T, target Target, state *sql.DB, mtime time.Time) {
	t.Helper()
	for _, q := range []string{
		"INSERT OR IGNORE INTO conversations(id,bot_id,created_at) VALUES('cv-b','" + target.BotB + "','2026-01-01T00:00:00.000Z')",
		"INSERT INTO messages(id,conversation_id,role,content,source,created_at) SELECT 'm-b', id, 'assistant', 'hi', 'web', '2026-01-02T00:00:00.000Z' FROM conversations WHERE bot_id = '" + target.BotB + "'",
		"INSERT INTO ledger_items(id,project_id,code_no,source_message_id,title,created_at,updated_at) VALUES('L-inbox','pb',1,'m-b','inbox item','2026-01-02T00:00:00.000Z','2026-01-02T00:00:00.000Z')",
		"INSERT INTO attachments(id,bot_id,name,mime,size,local_path,agent_path,host,created_at) VALUES('att-b','" + target.BotB + "','a.txt','text/plain',5,'" + filepath.Join(target.DataDir, "attachments", "a.txt") + "','/unused','local','2026-01-02T00:00:00.000Z')",
		"UPDATE projects SET path = '" + filepath.Join(target.DataDir, "project-a") + "' WHERE id = 'pa'",
	} {
		if _, err := state.Exec(q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := os.MkdirAll(filepath.Join(target.DataDir, "project-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target.DataDir, "project-a", "a.png"), []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(target.Home, "browse", "existing"), filepath.Join(target.DataDir, "attachments")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(target.DataDir, "attachments", "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(target.DataDir, "outbox", target.BotB)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"note.txt", "keep.txt"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("content of "+name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

var (
	stamp  = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)
	digits = regexp.MustCompile(`\d`)
	opaque = regexp.MustCompile(`\b([0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{64}|[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
	epoch  = regexp.MustCompile(`\b1[6-9]\d{8}(\d{3})?\b`)
)

type normalizer struct {
	fixed *strings.Replacer
	ids   map[string]string
}

func newNormalizer(target Target) *normalizer {
	return &normalizer{ids: map[string]string{}, fixed: strings.NewReplacer(
		target.BotA, "<bot-a>", target.BotB, "<bot-b>", target.ChildID, "<child>", target.ChildSpawn, "<spawn>",
		target.DataDir, "<data>", filepath.Dir(target.DataDir), "<root>", target.Home, "<home>",
	)}
}

func (n *normalizer) text(s string) string {
	s = n.fixed.Replace(s)
	s = stamp.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, "2026-01-0") || strings.HasPrefix(m, "2020-") {
			return m
		}
		return digits.ReplaceAllString(m, "0")
	})
	s = epoch.ReplaceAllStringFunc(s, func(m string) string { return "<epoch" + strconv.Itoa(len(m)) + ">" })
	return opaque.ReplaceAllStringFunc(s, func(m string) string {
		if n.ids[m] == "" {
			n.ids[m] = fmt.Sprintf("<id%d>", len(n.ids)+1)
		}
		return n.ids[m]
	})
}

func (n *normalizer) json(raw []byte) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return n.text(string(raw))
	}
	canonical, _ := json.Marshal(v)
	return n.text(string(canonical))
}

func (n *normalizer) events(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, message := range raw {
		var v map[string]any
		if err := json.Unmarshal([]byte(message), &v); err != nil {
			out = append(out, message)
			continue
		}
		delete(v, "seq")
		delete(v, "boot_id")
		canonical, _ := json.Marshal(v)
		out = append(out, n.text(string(canonical)))
	}
	return out
}

func (n *normalizer) dump(t *testing.T, state *sql.DB) map[string][]string {
	t.Helper()
	names, err := column(state, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, table := range names {
		cols, err := column(state, "SELECT name FROM pragma_table_info('"+table+"') ORDER BY cid")
		if err != nil {
			t.Fatal(err)
		}
		pairs := make([]string, len(cols))
		for i, c := range cols {
			pairs[i] = `'` + c + `', quote("` + c + `")`
		}
		rows, err := column(state, `SELECT json_object(`+strings.Join(pairs, ",")+`) FROM "`+table+`"`)
		if err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		sort.SliceStable(rows, func(i, j int) bool { return blind(n, rows[i]) < blind(n, rows[j]) })
		for _, row := range rows {
			out[table] = append(out[table], n.text(row))
		}
	}
	return out
}

func blind(n *normalizer, row string) string {
	return opaque.ReplaceAllString(stamp.ReplaceAllString(n.fixed.Replace(row), "<t>"), "<id>")
}

func column(state *sql.DB, query string) ([]string, error) {
	rows, err := state.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type side struct {
	target Target
	norm   *normalizer
	state  *sql.DB
	ws     *events
	saved  map[string]string
}

func (s *side) run(t *testing.T, st step) reply {
	t.Helper()
	target := st.target
	for name, value := range s.saved {
		target = strings.ReplaceAll(target, "$"+name, value)
	}
	home := strings.NewReplacer("$HOME", s.target.Home)
	r := send(t, s.target, Case{Method: st.method, Principal: "user", Target: home.Replace(target), Body: home.Replace(st.body)})
	if st.save == "" {
		return r
	}
	var body struct {
		Claim struct {
			ID string `json:"id"`
		} `json:"claim"`
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	_ = json.Unmarshal(r.body, &body)
	s.saved[st.save] = body.Claim.ID
	if st.save == "item" && len(body.Items) > 0 {
		s.saved[st.save] = body.Items[0].ID
	}
	return r
}

func TestP2WritesMatchRust(t *testing.T) {
	b := p2Bins(t)
	stepRoutes := map[string]bool{}
	for _, st := range writeSteps {
		stepRoutes[st.method+" "+st.path] = true
		if p2Routes[st.method+" "+st.path] != st.group {
			t.Errorf("step %s %s is not a %s route", st.method, st.path, st.group)
		}
	}
	for route := range p2Routes {
		if !stepRoutes[route] {
			t.Errorf("no write step covers %s", route)
		}
	}
	for _, mode := range []struct {
		name   string
		groups []string
	}{{"groups-on", allP2Groups}, {"groups-off", nil}} {
		t.Run(mode.name, func(t *testing.T) {
			mtime := time.Now().Add(-time.Minute).Truncate(time.Second)
			direct := startRust(t, b)
			behind := startRust(t, b)
			front, rec := startGo(t, b, behind, mode.groups)
			sides := [2]*side{
				{target: direct, norm: newNormalizer(direct), saved: map[string]string{}},
				{target: front, norm: newNormalizer(behind), saved: map[string]string{}},
			}
			for _, s := range sides {
				s.state = openState(t, s.target)
				seed(t, s.target, s.state, mtime)
				s.ws = listen(t, s.target)
			}
			executed, forwarded, same := map[string]int{}, map[string]int{}, map[string]int{}
			total := map[string]int{}
			for i, st := range writeSteps {
				name := fmt.Sprintf("step %d %s %s", i+1, st.method, st.target)
				want := sides[0].run(t, st)
				rec.take()
				got := sides[1].run(t, st)
				seen := rec.take()
				total[st.group]++
				sent := slices.ContainsFunc(seen, func(s string) bool { return strings.HasPrefix(s, st.method+" /api/") && s != "GET /api/healthz" })
				if sent {
					forwarded[st.group]++
				} else {
					executed[st.group]++
				}
				if sent == (mode.groups != nil) {
					t.Errorf("%s: forwarded=%v with groups %v (upstream saw %v)", name, sent, mode.groups, seen)
				}
				wantBody, gotBody := sides[0].norm.json(want.body), sides[1].norm.json(got.body)
				switch {
				case want.status != st.status:
					t.Errorf("%s: Rust answered %d %s, the step expects %d", name, want.status, want.body, st.status)
				case got.status != want.status:
					t.Errorf("%s: Rust %d %s, Go %d %s", name, want.status, want.body, got.status, got.body)
				case gotBody != wantBody:
					t.Errorf("%s: body differs\n rust %s\n go   %s", name, wantBody, gotBody)
				default:
					same[st.group]++
				}
				time.Sleep(50 * time.Millisecond)
			}
			wantEvents := sides[0].norm.events(sides[0].ws.settle())
			gotEvents := sides[1].norm.events(sides[1].ws.settle())
			if !slices.Equal(wantEvents, gotEvents) {
				t.Errorf("websocket events differ\n rust (%d):\n  %s\n go (%d):\n  %s", len(wantEvents), strings.Join(wantEvents, "\n  "), len(gotEvents), strings.Join(gotEvents, "\n  "))
			}
			wantState, gotState := sides[0].norm.dump(t, sides[0].state), sides[1].norm.dump(t, sides[1].state)
			tables := map[string]bool{}
			for table := range wantState {
				tables[table] = true
			}
			for table := range gotState {
				tables[table] = true
			}
			rowCount := 0
			for table := range tables {
				rowCount += len(wantState[table])
				if !slices.Equal(wantState[table], gotState[table]) {
					t.Errorf("table %s differs\n rust:\n  %s\n go:\n  %s", table, strings.Join(wantState[table], "\n  "), strings.Join(gotState[table], "\n  "))
				}
			}
			for _, group := range allP2Groups {
				t.Logf("%-9s steps %d, identical %d, served by Go %d, forwarded %d", group, total[group], same[group], executed[group], forwarded[group])
			}
			kinds := map[string]int{}
			for _, event := range wantEvents {
				var v struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal([]byte(event), &v)
				kinds[v.Type]++
			}
			t.Logf("websocket events %d %v; tables compared %d, rows %d", len(wantEvents), kinds, len(tables), rowCount)
		})
	}
}
