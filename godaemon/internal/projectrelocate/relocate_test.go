package projectrelocate

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestOnlyAnExactPrefixIsSwapped(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"/a/wt", "/b/wt", true},
		{"/a/wt/sub/x", "/b/wt/sub/x", true},
		{"/a/wt2", "", false},
		{"/a/wt2/x", "", false},
		{"/a", "", false},
	} {
		got, ok := SwapPrefix(c.in, "/a/wt", "/b/wt")
		if got != c.want || ok != c.ok {
			t.Fatalf("SwapPrefix(%q) = %q %v", c.in, got, ok)
		}
	}
}

func TestTildeInstructionPathsKeepTheirTilde(t *testing.T) {
	home := "/Users/m4p"
	old := "/Users/m4p/project/hermes-agents/projects/wt"
	nw := "/Users/m4p/project/wt"
	for _, c := range []struct {
		path, new, want string
		ok              bool
	}{
		{"~/project/hermes-agents/projects/wt/AGENTS.md", nw, "~/project/wt/AGENTS.md", true},
		{"/Users/m4p/project/hermes-agents/projects/wt/CLAUDE.md", nw, "/Users/m4p/project/wt/CLAUDE.md", true},
		{"~/project/hermes-agents/projects/wt2/AGENTS.md", nw, "", false},
		{"~/notes.md", nw, "", false},
		{"~/project/hermes-agents/projects/wt/A.md", "/srv/wt", "/srv/wt/A.md", true},
	} {
		got, ok := RewriteMDPath(c.path, old, c.new, home)
		if got != c.want || ok != c.ok {
			t.Fatalf("RewriteMDPath(%q) = %q %v", c.path, got, ok)
		}
	}
}

func TestAliasKeysAndPathsAreNormalized(t *testing.T) {
	key := `["m4p","/a/wt/web",["port",3000]]`
	if got, ok := RewriteAliasKey(key, "m4p", "/a/wt", "/b/wt"); !ok || got != `["m4p","/b/wt/web",["port",3000]]` {
		t.Fatalf("same host = %q %v", got, ok)
	}
	if _, ok := RewriteAliasKey(key, "local", "/a/wt", "/b/wt"); ok {
		t.Fatal("other host")
	}
	if _, ok := RewriteAliasKey(`["m4p","/a/wt2",["command","x"]]`, "m4p", "/a/wt", "/b/wt"); ok {
		t.Fatal("sibling prefix")
	}
	if p, err := NormalizePath(" /a/b/ "); err != nil || p != "/a/b" {
		t.Fatalf("NormalizePath = %q %v", p, err)
	}
	for _, b := range []string{"a/b", "/", "/a/../b", "/a//b", "/a/./b", "~/x"} {
		if _, err := NormalizePath(b); err == nil {
			t.Fatalf("%q must be refused", b)
		}
	}
}

type env struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	dir     string
	old     string
	ops     []string
	r       Relocator
	counter int
}

func canon(t *testing.T, p string) string {
	t.Helper()
	c, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := canon(t, t.TempDir())
	old := filepath.Join(dir, "repo")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	live, ro := testdb.Fresh(t, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','"+old+"','proj','local','2026-09-15T00:00:00.000Z');")
	_ = ro.Close()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ctx: context.Background(), store: s, dir: dir, old: old}
	e.r = Relocator{Store: s, Locks: portstest.NewFakeBotLock(), FleetOperators: func(context.Context) []string { return e.ops }, LocalHome: func() string { return "/home/test" }}
	return e
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(e.ctx, stmt, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) bot(name string) string {
	e.counter++
	id := "bot-" + name
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p',?,'claude','t','2026-09-15T00:00:00.000Z')", id, name)
	return id
}

func (e *env) moved() string {
	p := filepath.Join(e.dir, "moved-here")
	if err := os.MkdirAll(p, 0o755); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) strings(query string, args ...any) []string {
	e.t.Helper()
	var out []string
	if err := e.store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(e.ctx, query, args...)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var s sql.NullString
			if err := r.Scan(&s); err != nil {
				return err
			}
			out = append(out, s.String)
		}
		return r.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) relocate(caller *string, path string) (*core.Relocation, error) {
	if err := e.r.Authorize(e.ctx, caller); err != nil {
		return nil, err
	}
	rel, err := e.r.Prepare(e.ctx, "p", path)
	if err != nil || rel == nil {
		return rel, err
	}
	defer rel.Release()
	return rel, e.r.RewriteDB(e.ctx, "p", *rel)
}

func lcOf(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want LcError, got %v", err)
	}
	return lc
}

func TestTheUserRelocatesTheDBRows(t *testing.T) {
	e := newEnv(t)
	old := e.old
	nw := e.moved()
	a := e.bot("reloc-a")
	b := e.bot("reloc-b")
	e.exec("UPDATE bots SET cwd=? WHERE id=?", old+"/sub", a)
	e.exec("UPDATE bots SET cwd=? WHERE id=?", old+"2", b)
	for _, at := range [][2]string{{"att-in", old + "/x.png"}, {"att-out", old + "2/x.png"}} {
		e.exec("INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, created_at) VALUES (?,?,'x','image/png',1,'/l',?,'local','2026-09-15T00:00:00.000Z')", at[0], a, at[1])
	}
	e.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?, 'restricted', ?, 'now')", a, old+"/ws")
	inKey := `["local","` + old + `/web",["port",3000]]`
	outKey := `["local","` + old + `2",["port",3001]]`
	for _, k := range []string{inKey, outKey} {
		e.exec("INSERT INTO pane_aliases (key, alias, updated_at) VALUES (?, 'web', 'now')", k)
	}
	rel, err := e.relocate(nil, nw+"/")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Old != old || rel.New != nw || rel.Host != "local" || rel.Label != "proj" || rel.Home != "/home/test" {
		t.Fatalf("relocation = %+v", rel)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", a); got[0] != nw+"/sub" {
		t.Fatalf("cwd a = %v", got)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", b); got[0] != old+"2" {
		t.Fatalf("sibling prefix untouched: %v", got)
	}
	if got := e.strings("SELECT agent_path FROM attachments ORDER BY id"); got[0] != nw+"/x.png" || got[1] != old+"2/x.png" {
		t.Fatalf("attachments = %v", got)
	}
	if got := e.strings("SELECT workspace FROM shared_bots WHERE bot_id=?", a); got[0] != nw+"/ws" {
		t.Fatalf("workspace = %v", got)
	}
	keys := e.strings("SELECT key FROM pane_aliases")
	want := []string{`["local","` + nw + `/web",["port",3000]]`, outKey}
	sort.Strings(keys)
	sort.Strings(want)
	if len(keys) != 2 || keys[0] != want[0] || keys[1] != want[1] {
		t.Fatalf("alias keys = %v, want %v", keys, want)
	}
}

func TestOnlyTheUserOrAFleetOperatorMayRelocate(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	other := e.bot("reloc-plain")
	_, err := e.relocate(&other, nw)
	if lc := lcOf(t, err); lc.Kind != ports.LcForbidden || lc.Body["reason"] != "user_only" {
		t.Fatalf("plain bot = %v", err)
	}
	e.ops = []string{other}
	if _, err := e.relocate(&other, nw); err != nil {
		t.Fatalf("fleet operator: %v", err)
	}
	child := e.bot("reloc-child")
	e.exec("UPDATE bots SET parent_bot_id=?, managed_by='child' WHERE id=?", other, child)
	e.ops = []string{child}
	if lc := lcOf(t, e.r.Authorize(e.ctx, &child)); lc.Kind != ports.LcForbidden {
		t.Fatal("a listed child is still not a fleet operator")
	}
}

func TestARunningBotATakenPathOrAMissingDirRefuses(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	bot := e.bot("reloc-running")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1',?,'running','idle','2026-09-15T00:00:00.000Z')", bot)
	_, err := e.relocate(nil, nw)
	lc := lcOf(t, err)
	if lc.Kind != ports.LcConflict || lc.Body["reason"] != "bots_running" {
		t.Fatalf("running = %v", err)
	}
	if first := lc.Body["bots"].([]any)[0].(map[string]any); first["id"] != bot || first["name"] != "reloc-running" {
		t.Fatalf("bots = %v", lc.Body["bots"])
	}
	e.exec("UPDATE runs SET state='exited', ended_at='2026-09-15T00:01:00.000Z' WHERE bot_id=?", bot)
	e.exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-taken', ?, 'taken', 'local', '2026-09-15T00:00:00.000Z')", nw)
	if lc := lcOf(t, func() error { _, err := e.relocate(nil, nw); return err }()); lc.Kind != ports.LcConflict || lc.Body["reason"] != "path_taken" {
		t.Fatalf("taken = %v", lc)
	}
	missing := filepath.Join(e.dir, "not-there")
	if lc := lcOf(t, func() error { _, err := e.relocate(nil, missing); return err }()); lc.Kind != ports.LcBadValue || lc.Body["reason"] != "path_not_found" {
		t.Fatalf("missing = %v", lc)
	}
	if got := e.strings("SELECT path FROM projects WHERE id='p'"); got[0] != e.old {
		t.Fatalf("project path changed: %v", got)
	}
}

func TestASoftDeletedBotMovesWithTheProject(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	gone := e.bot("reloc-gone")
	e.exec("UPDATE bots SET cwd=?, deleted_at='2026-09-15T00:00:00.000Z' WHERE id=?", e.old+"/sub", gone)
	if _, err := e.relocate(nil, nw); err != nil {
		t.Fatal(err)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", gone); got[0] != nw+"/sub" {
		t.Fatalf("cwd = %v", got)
	}
}

func TestASymlinkedTargetIsStoredCanonical(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	link := filepath.Join(e.dir, "link-to-moved")
	if err := os.Symlink(nw, link); err != nil {
		t.Fatal(err)
	}
	bot := e.bot("reloc-link")
	e.exec("UPDATE bots SET cwd=? WHERE id=?", e.old+"/sub", bot)
	rel, err := e.relocate(nil, link)
	if err != nil {
		t.Fatal(err)
	}
	if rel.New != nw {
		t.Fatalf("new = %s, want %s", rel.New, nw)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", bot); got[0] != nw+"/sub" {
		t.Fatalf("cwd = %v", got)
	}
}

func TestTheSamePathIsANoOpAndAHandedOffProjectRefuses(t *testing.T) {
	e := newEnv(t)
	rel, err := e.r.Prepare(e.ctx, "p", e.old+"/")
	if err != nil || rel != nil {
		t.Fatalf("same path = %v %v", rel, err)
	}
	e.exec("UPDATE projects SET handed_off_to='m4p' WHERE id='p'")
	if lc := lcOf(t, func() error { _, err := e.r.Prepare(e.ctx, "p", e.moved()); return err }()); lc.Kind != ports.LcConflict || lc.Body["reason"] != "handed_off" {
		t.Fatalf("handed off = %v", lc)
	}
}

func TestRelocationSQLIsRustsVerbatim(t *testing.T) {
	for name, c := range map[string][2]string{
		"cwd": {rewriteCwdSQL, "UPDATE bots SET cwd = ? || substr(cwd, ?) WHERE project_id = ? AND (cwd = ? OR substr(cwd, 1, ?) = ?)"},
		"attachments": {rewriteAttachmentsSQL, "UPDATE attachments SET agent_path = ? || substr(agent_path, ?)\n" +
			"         WHERE bot_id IN (SELECT id FROM bots WHERE project_id = ?) AND (agent_path = ? OR substr(agent_path, 1, ?) = ?)"},
		"has_shared": {hasSharedSQL, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'shared_bots')"},
		"shared": {rewriteSharedSQL, "UPDATE shared_bots SET workspace = ? || substr(workspace, ?)\n" +
			"             WHERE bot_id IN (SELECT id FROM bots WHERE project_id = ?) AND (workspace = ? OR substr(workspace, 1, ?) = ?)"},
		"alias_keys": {aliasKeysSQL, "SELECT key FROM pane_aliases"},
		"move_alias": {moveAliasSQL, "UPDATE OR REPLACE pane_aliases SET key = ? WHERE key = ?"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s drifted from Rust:\n%q", name, c[0])
		}
	}
}

func TestWindowsCaseInsensitiveRewriteStaysInsideTheExactPrefix(t *testing.T) {
	e := newEnv(t)
	rel := core.Relocation{Old: `C:\Old\Wt`, New: `D:\New\Wt`}
	a := e.bot("ci-a")
	b := e.bot("ci-b")
	e.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('q','/q','q','local','2026-09-15T00:00:00.000Z')")
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('ci-c','q','ci-c','claude','t','2026-09-15T00:00:00.000Z')")
	e.exec("UPDATE bots SET cwd=? WHERE id=?", `c:\old\wt\sub`, a)
	e.exec("UPDATE bots SET cwd=? WHERE id=?", `C:\OLD\WT2\sub`, b)
	e.exec("UPDATE bots SET cwd=? WHERE id='ci-c'", `c:\old\wt\sub`)
	e.exec("INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, created_at) VALUES ('ci-att',?,'x','image/png',1,'/l',?,'local','2026-09-15T00:00:00.000Z')", a, `C:\OLD\WT\x.png`)
	e.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?, 'restricted', ?, 'now')", a, `c:\old\wt\ws`)
	cwdSQL, attachmentsSQL, sharedSQL, from, prefix := rewriteSQLs(true, rel)
	args := []any{rel.New, from, "p", rel.Old, from, prefix}
	for _, stmt := range []string{cwdSQL, attachmentsSQL, sharedSQL} {
		e.exec(stmt, args...)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", a); got[0] != `D:\New\Wt\sub` {
		t.Fatalf("mixed-case cwd = %v", got)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", b); got[0] != `C:\OLD\WT2\sub` {
		t.Fatalf("sibling prefix must stay untouched: %v", got)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id='ci-c'"); got[0] != `c:\old\wt\sub` {
		t.Fatalf("other project must stay untouched: %v", got)
	}
	if got := e.strings("SELECT agent_path FROM attachments WHERE id='ci-att'"); got[0] != `D:\New\Wt\x.png` {
		t.Fatalf("attachment = %v", got)
	}
	if got := e.strings("SELECT workspace FROM shared_bots WHERE bot_id=?", a); got[0] != `D:\New\Wt\ws` {
		t.Fatalf("shared workspace = %v", got)
	}
}
