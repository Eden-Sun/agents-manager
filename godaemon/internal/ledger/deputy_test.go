package ledger

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const deputySeed = `INSERT INTO projects (id,path,label,created_at,mode) VALUES ('p','/p','p','t','expert');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('mgr','p','mgr','claude','t','t'),('dep','p','dep','claude','t','t');`

func deputyStore(t *testing.T) *db.CoreStore {
	t.Helper()
	s, _ := testdb.ShadowStore(t, deputySeed)
	return s
}

func items(t *testing.T, s *db.CoreStore, where string, args ...any) []Item {
	t.Helper()
	var out []Item
	if err := s.Read(func(q db.CoreConn) (err error) {
		out, err = queryItems(context.Background(), q, "SELECT "+Columns+" FROM ledger_items WHERE "+where+" ORDER BY code_no", args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

type ev struct{ action, from, to, fromStatus, toStatus string }

func events(t *testing.T, s *db.CoreStore, item string) []ev {
	t.Helper()
	var out []ev
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT action, COALESCE(from_owner,''), COALESCE(to_owner,''), COALESCE(from_status,''), COALESCE(to_status,'') FROM ledger_events WHERE item_id = ? AND actor = 'daemon' ORDER BY version", item)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e ev
			if err := rows.Scan(&e.action, &e.from, &e.to, &e.fromStatus, &e.toStatus); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func exec(t *testing.T, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestARedirectWithNothingLinkedOpensOneItemForTheDeputy(t *testing.T) {
	ctx := context.Background()
	s := deputyStore(t)
	l := DeputyLedger{Store: s}
	if err := l.RedirectToDeputy(ctx, "p", "mgr", "dep", "rr1", "  "+strings.Repeat("長", 90)+"\nsecond line"); err != nil {
		t.Fatal(err)
	}
	got := items(t, s, "relay_request_id = 'rr1'")
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	it := got[0]
	if it.Title != strings.Repeat("長", 80) || it.Status != "untriaged" || it.OwnerBotID == nil || *it.OwnerBotID != "dep" || it.Version != 1 || it.CodeNo != 1 || it.AccountableRole != "manager" || it.Ordinal != 0 {
		t.Fatalf("%+v", it)
	}
	if e := events(t, s, it.ID); !slices.Equal(e, []ev{{"redirect", "mgr", "dep", "", "untriaged"}}) {
		t.Fatalf("%+v", e)
	}
	if err := l.RedirectToDeputy(ctx, "p", "mgr", "dep", "rr2", "   "); err != nil {
		t.Fatal(err)
	}
	if got := items(t, s, "relay_request_id = 'rr2'"); len(got) != 1 || got[0].Title != "代班請求" || got[0].CodeNo != 2 {
		t.Fatalf("an empty prompt gets the fallback title: %+v", got)
	}
}

func TestARedirectMovesOnlyTheManagersOpenLinkedItems(t *testing.T) {
	ctx := context.Background()
	s := deputyStore(t)
	ins := "INSERT INTO ledger_items (id, project_id, code_no, ordinal, title, status, accountable_role, owner_bot_id, relay_request_id, version, created_at, updated_at) VALUES (?, 'p', ?, ?, ?, ?, 'manager', ?, ?, 3, 't', 't')"
	exec(t, s, ins, "a", 1, 0, "mine", "following", "mgr", "rr")
	exec(t, s, ins, "b", 2, 1, "orphan", "untriaged", nil, "rr")
	exec(t, s, ins, "c", 3, 2, "deputy has it", "following", "dep", "rr")
	exec(t, s, ins, "d", 4, 3, "closed", "done", "mgr", "rr")
	exec(t, s, ins, "e", 5, 4, "other request", "following", "mgr", "zz")
	if err := (DeputyLedger{Store: s}).RedirectToDeputy(ctx, "p", "mgr", "dep", "rr", "ignored"); err != nil {
		t.Fatal(err)
	}
	owner := func(id string) (string, int64) {
		it := items(t, s, "id = ?", id)[0]
		o := ""
		if it.OwnerBotID != nil {
			o = *it.OwnerBotID
		}
		return o, it.Version
	}
	for id, want := range map[string][2]any{"a": {"dep", int64(4)}, "b": {"dep", int64(4)}, "c": {"dep", int64(3)}, "d": {"mgr", int64(3)}, "e": {"mgr", int64(3)}} {
		if o, v := owner(id); o != want[0] || v != want[1] {
			t.Errorf("%s = (%s, %d), want %v", id, o, v, want)
		}
	}
	if e := events(t, s, "b"); !slices.Equal(e, []ev{{"redirect", "", "dep", "untriaged", "untriaged"}}) {
		t.Fatalf("%+v", e)
	}
	if n := len(items(t, s, "project_id = 'p'")); n != 5 {
		t.Fatalf("a linked request opens nothing new: %d", n)
	}
}

func TestDigestGroupsAndLines(t *testing.T) {
	ctx := context.Background()
	s := deputyStore(t)
	ins := "INSERT INTO ledger_items (id, project_id, code_no, ordinal, title, status, accountable_role, owner_bot_id, next_step, version, created_at, updated_at) VALUES (?, 'p', ?, 0, ?, ?, 'manager', ?, ?, ?, 't', 't')"
	exec(t, s, ins, "a", 1, "answered", "answered", "dep", "", 1)
	exec(t, s, ins, "b", 2, "doing", "clarifying", "dep", "", 2)
	exec(t, s, ins, "c", 3, "orphan", "untriaged", nil, "call back", 5)
	exec(t, s, ins, "d", 4, "managers own", "following", "mgr", "", 1)
	exec(t, s, ins, "e", 5, "cancelled", "cancelled", "dep", "", 1)
	exec(t, s, ins, "f", 6, "closed orphan", "done", nil, "", 1)
	lines, err := (DeputyLedger{Store: s}).DigestLines(ctx, "p", "dep")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"【副已完成且已回覆】", "- L1 answered",
		"【副仍在做（承辦仍為副手，主勿重做）】", "- L2 doing",
		"【待主接手（請用 agm ledger claim L<no> --expect-version <v> 認領）】", "- L3 --expect-version 5：orphan，下一步：call back",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("%q", lines)
	}
	if got := DigestLines(DigestGroups{}); len(got) != 0 {
		t.Fatal("no groups, no lines")
	}
	var many []Item
	for i := range 12 {
		many = append(many, Item{CodeNo: int64(i + 1), Title: fmt.Sprintf("t%d", i+1)})
	}
	got := DigestLines(DigestGroups{StillDoing: many})
	if len(got) != 12 || got[10] != "- L10 t10" || got[11] != "…另 2 件" {
		t.Fatalf("%q", got)
	}
}

func TestDeputySQLIsVerbatim(t *testing.T) {
	b, err := os.ReadFile("../../../crates/am-base/src/ledger.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	strip := func(s string) string { return strings.Replace(s, "SELECT "+Columns+" ", "SELECT * ", 1) }
	for _, lit := range []string{
		`const OPEN_SQL: &str = "` + openSQL + `";`,
		`sqlx::query_scalar("` + sqlRedirectLinked + `")`,
		`"` + sqlRedirectInsert + `",`,
		`"` + strings.Replace(strip(sqlRedirectOpen), openSQL, "{OPEN_SQL}", 1) + `"`,
		`sqlx::query("` + sqlRedirectUpdate + `")`,
		`"` + strings.Replace(strip(sqlDigestGroups), openSQL, "{OPEN_SQL}", 1) + `"`,
		`sqlx::query_scalar("` + sqlNextCode + `")`,
		`let title = if t.is_empty() { "` + redirectFallback + `".to_string() } else { t };`,
		`actor: "daemon", action: "redirect", from_owner: Some(manager_id), to_owner: Some(deputy_id), from_status: None, to_status: Some("untriaged"), version: 1`,
		`actor: "daemon", action: "redirect", from_owner: cur.owner_bot_id.as_deref(), to_owner: Some(deputy_id), from_status: Some(&cur.status), to_status: Some(&cur.status), version`,
		`const MAX: usize = 10;`,
		`out.push(format!("…另 {} 件", items.len() - MAX));`,
		`section("【副已完成且已回覆】", &g.done_replied, &|it| format!("- L{} {}", it.code_no, it.title));`,
		`section("【副仍在做（承辦仍為副手，主勿重做）】", &g.still_doing, &|it| format!("- L{} {}", it.code_no, it.title));`,
		`section("【待主接手（請用 agm ledger claim L<no> --expect-version <v> 認領）】", &g.awaiting_claim, &|it| {`,
		`let next = if it.next_step.is_empty() { String::new() } else { format!("，下一步：{}", it.next_step) };
        format!("- L{} --expect-version {}：{}{}", it.code_no, it.version, it.title, next)`,
		`first.chars().take(80).collect()`,
	} {
		if !strings.Contains(src, lit) {
			t.Errorf("ledger.rs drifted: %s", lit)
		}
	}
}
