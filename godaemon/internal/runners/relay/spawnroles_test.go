package relay

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestSpawnAuthorityFollowsTheRustRoleRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	roles := StoreRoles{Store: e.store}
	denied := func(bot string) *SpawnDenied {
		t.Helper()
		var d *SpawnDenied
		if err := roles.SpawnAuthority(e.ctx, bot); !errors.As(err, &d) {
			t.Fatalf("%s: %v", bot, err)
		}
		return d
	}
	top := e.bot("top", "claude")
	if err := roles.SpawnAuthority(e.ctx, top); err != nil {
		t.Fatalf("a top-level bot in a parent-child project may spawn: %v", err)
	}
	if d := denied("no-such-bot"); d.Reason != "" || d.Error() != "forbidden" {
		t.Fatal(d)
	}
	kid := e.bot("kid", "claude")
	e.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", top, kid)
	if d := denied(kid); d.Reason != ReasonChildCannotSpawn || d.Message != "" || d.Error() != "forbidden: child_cannot_spawn" {
		t.Fatal(d)
	}
	managed := e.bot("managed", "claude")
	e.exec("UPDATE bots SET managed_by='child' WHERE id=?", managed)
	if d := denied(managed); d.Reason != ReasonChildCannotSpawn {
		t.Fatal(d)
	}
	e.exec("UPDATE projects SET mode='expert' WHERE id=?", e.pid)
	if d := denied(top); d.Reason != ReasonExpertNoChild || d.Message != ExpertNoChild {
		t.Fatal(d)
	}
	if d := denied(kid); d.Reason != ReasonChildCannotSpawn {
		t.Fatalf("the child rule is checked before the expert rule: %v", d)
	}
	e.exec("UPDATE projects SET mode='parent_child', deleted_at='2026-01-01T00:00:00.000Z' WHERE id=?", e.pid)
	if d := denied(top); d.Reason != "" {
		t.Fatalf("a deleted project forbids without a reason: %v", d)
	}
	if d := denied(kid); d.Reason != "" {
		t.Fatalf("the project is checked before the child rule: %v", d)
	}
	e.exec("UPDATE projects SET deleted_at=NULL WHERE id=?", e.pid)
	e.exec("UPDATE bots SET deleted_at='2026-01-01T00:00:00.000Z' WHERE id=?", top)
	if d := denied(top); d.Reason != "" {
		t.Fatal(d)
	}
	e.exec("UPDATE bots SET deleted_at=NULL WHERE id=?", top)
	e.deps.Roles = roles
	e.exec("UPDATE projects SET mode='expert' WHERE id=?", e.pid)
	if e.deps.roleAllows(e.ctx, top) || e.deps.roleAllows(e.ctx, kid) {
		t.Fatal("the spawn gate reads a denial as not allowed")
	}
	e.exec("UPDATE projects SET mode='parent_child' WHERE id=?", e.pid)
	if !e.deps.roleAllows(e.ctx, top) {
		t.Fatal("allowed again")
	}
}

func TestSpawnAuthorityReadErrorsAreNotDenials(t *testing.T) {
	t.Parallel()
	store, path := testdb.ShadowStore(t, "INSERT INTO projects(id,path,label,created_at) VALUES('p1','/tmp/p1','p1','2026-01-01T00:00:00.000Z');"+
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('top','p1','top','claude','tok','2026-01-01T00:00:00.000Z');")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	ctx := context.Background()
	rename := func(from, to string) {
		t.Helper()
		if _, err := raw.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
			t.Fatal(err)
		}
	}
	var d *SpawnDenied
	if err := (StoreRoles{}).SpawnAuthority(ctx, "top"); !errors.Is(err, ErrSpawnRolesNotReady) {
		t.Fatal(err)
	}
	roles := StoreRoles{Store: store}
	if err := roles.SpawnAuthority(ctx, "top"); err != nil {
		t.Fatal(err)
	}
	rename("projects", "hidden_projects")
	if err := roles.SpawnAuthority(ctx, "top"); err == nil || errors.As(err, &d) {
		t.Fatalf("an unreadable project table is an upstream error: %v", err)
	}
	rename("hidden_projects", "projects")
	rename("bots", "hidden_bots")
	if err := roles.SpawnAuthority(ctx, "top"); err == nil || errors.As(err, &d) {
		t.Fatalf("an unreadable bot table is an upstream error: %v", err)
	}
	if (&Deps{Roles: roles}).roleAllows(ctx, "top") || (&Deps{}).roleAllows(ctx, "top") {
		t.Fatal("an error or a missing roles port is never an allowance")
	}
}

func TestSpawnAuthorityMatchesTheRustHandlerVerbatim(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../../../daemon/src/expert_peers.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(b)
	for _, want := range []string{
		`"reason":"` + ReasonChildCannotSpawn + `"`, `"reason":"` + ReasonExpertNoChild + `","message":EXPERT_NO_CHILD`, `"` + ExpertNoChild + `"`,
		`bot.parent_bot_id.is_some() || bot.managed_by == "child"`, `project.mode == "expert"`,
	} {
		if !strings.Contains(rust, want) {
			t.Errorf("no longer in the Rust handler: %q", want)
		}
	}
	child, expert := strings.Index(rust, `"reason":"child_cannot_spawn"`), strings.Index(rust, `"reason":"expert_no_child","message":EXPERT_NO_CHILD`)
	if child < 0 || expert < child {
		t.Fatal("the child rule comes first in the Rust handler")
	}
}
