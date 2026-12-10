package projectrelocate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestEachFleetOperatorConditionAloneRefuses(t *testing.T) {
	e := newEnv(t)
	boss := e.bot("reloc-boss")
	e.ops = []string{boss}
	if err := e.r.Authorize(e.ctx, &boss); err != nil {
		t.Fatalf("a live top-level listed bot is a fleet operator: %v", err)
	}
	for name, setup := range map[string]string{
		"soft_deleted":  "UPDATE bots SET deleted_at='2026-09-15T00:00:00.000Z' WHERE id=?",
		"has_parent":    "UPDATE bots SET parent_bot_id='" + boss + "' WHERE id=?",
		"managed_child": "UPDATE bots SET managed_by='child' WHERE id=?",
	} {
		id := e.bot("reloc-" + name)
		e.exec(setup, id)
		e.ops = []string{id}
		if lc := lcOf(t, e.r.Authorize(e.ctx, &id)); lc.Kind != ports.LcForbidden || lc.Body["reason"] != "user_only" {
			t.Fatalf("%s: a listed bot must not be a fleet operator, got %v", name, lc)
		}
	}
}

func TestASoftDeletedProjectIsNotFoundAndRewritesNothing(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	bot := e.bot("reloc-dead")
	e.exec("UPDATE bots SET cwd=? WHERE id=?", e.old+"/sub", bot)
	e.exec("INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, created_at) VALUES ('att',?,'x','image/png',1,'/l',?,'local','2026-09-15T00:00:00.000Z')", bot, e.old+"/x.png")
	e.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?, 'restricted', ?, 'now')", bot, e.old+"/ws")
	key := `["local","` + e.old + `/web",["port",3000]]`
	e.exec("INSERT INTO pane_aliases (key, alias, updated_at) VALUES (?, 'web', 'now')", key)
	e.exec("UPDATE projects SET deleted_at='2026-09-15T00:00:00.000Z' WHERE id='p'")
	_, err := e.relocate(nil, nw)
	if lc := lcOf(t, err); lc.Kind != ports.LcNotFound {
		t.Fatalf("soft-deleted project = %v", err)
	}
	for q, want := range map[string]string{
		"SELECT path FROM projects WHERE id='p'":            e.old,
		"SELECT cwd FROM bots WHERE id='" + bot + "'":       e.old + "/sub",
		"SELECT agent_path FROM attachments WHERE id='att'": e.old + "/x.png",
		"SELECT workspace FROM shared_bots":                 e.old + "/ws",
		"SELECT key FROM pane_aliases":                      key,
	} {
		if got := e.strings(q); len(got) != 1 || got[0] != want {
			t.Fatalf("%s = %v, want %s", q, got, want)
		}
	}
}

func TestARemoteProjectWithoutAProberIsNotWired(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET host='m4p', path='/Users/m4p/repo' WHERE id='p'")
	_, err := e.relocate(nil, "/Users/m4p/moved")
	if lc := lcOf(t, err); lc.Kind != ports.LcUnavailable || lc.Body["reason"] != "not_wired" || lc.Body["what"] != "remote_probe" {
		t.Fatalf("remote without prober = %v", err)
	}
	if got := e.strings("SELECT path FROM projects WHERE id='p'"); got[0] != "/Users/m4p/repo" {
		t.Fatalf("path changed: %v", got)
	}
}

func TestTheSamePathOnAnotherHostIsNotTaken(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	e.exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-m4p', ?, 'elsewhere', 'm4p', '2026-09-15T00:00:00.000Z')", nw)
	rel, err := e.relocate(nil, nw)
	if err != nil || rel == nil || rel.New != nw {
		t.Fatalf("a project at the same path on another host must not block: %v %v", rel, err)
	}
}

func TestARegularFileIsNotADirectory(t *testing.T) {
	e := newEnv(t)
	file := filepath.Join(e.dir, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := e.relocate(nil, file)
	if lc := lcOf(t, err); lc.Kind != ports.LcBadValue || lc.Body["reason"] != "path_not_found" || lc.Body["path"] != file {
		t.Fatalf("regular file = %v", err)
	}
	if got := e.strings("SELECT path FROM projects WHERE id='p'"); got[0] != e.old {
		t.Fatalf("path changed: %v", got)
	}
}
