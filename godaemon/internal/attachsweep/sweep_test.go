package attachsweep

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type osFiles struct{}

func (osFiles) Remove(_ context.Context, p string) error { return os.Remove(p) }

type fakeHosts struct {
	mu     sync.Mutex
	remote map[string]func(string) error
	calls  map[string][]string
}

func (h *fakeHosts) IsRemote(_ context.Context, host string) bool {
	_, ok := h.remote[host]
	return ok
}

func (h *fakeHosts) Exec(_ context.Context, host, script string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.calls == nil {
		h.calls = map[string][]string{}
	}
	h.calls[host] = append(h.calls[host], script)
	return h.remote[host](script)
}

const seed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','alfa','claude','h','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');`

type env struct {
	t     *testing.T
	ctx   context.Context
	store *db.CoreStore
	dir   string
	hosts *fakeHosts
	d     Deps
}

func newEnv(t *testing.T) *env {
	store, _ := testdb.ShadowStore(t, seed)
	h := &fakeHosts{remote: map[string]func(string) error{}}
	return &env{t: t, ctx: context.Background(), store: store, dir: t.TempDir(), hosts: h, d: Deps{Store: store, Files: osFiles{}, Hosts: h}}
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(c db.CoreConn) error {
		_, err := c.ExecContext(e.ctx, q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) state(id string) (string, bool) {
	e.t.Helper()
	var s string
	err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(e.ctx, "SELECT state FROM attachments WHERE id = ?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return errors.New("no row")
		}
		return rows.Scan(&s)
	})
	return s, err == nil
}

func (e *env) row(id, state, created, host, agentPath string) string {
	e.t.Helper()
	p := filepath.Join(e.dir, id+".bin")
	if err := os.WriteFile(p, []byte("bytes "+id), 0o600); err != nil {
		e.t.Fatal(err)
	}
	if agentPath == "" {
		agentPath = p
	}
	e.exec(`INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, created_at)
		VALUES (?, 'b', ?, 'image/png', 12, ?, ?, ?, ?, ?)`, id, id+".png", p, agentPath, host, state, created)
	return p
}

func (e *env) message(id string, attachmentsJSON *string) {
	e.exec("INSERT INTO messages (id, conversation_id, role, content, source, created_at, attachments_json) VALUES (?, 'c', 'user', 'x', 'web', ?, ?)", id, db.Now(), attachmentsJSON)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (e *env) remoteHost(name string, fn func(string) error) { e.hosts.remote[name] = fn }

var errTimeout = errors.New("ssh: connect timed out")

func TestTheNamedByAMessageCheckUsesTheAttachmentMessageIndex(t *testing.T) {
	e := newEnv(t)
	var details []string
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(e.ctx, "EXPLAIN QUERY PLAN SELECT a.id FROM attachments a WHERE "+NamedByAMessage)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a, b, cc int64
			var d string
			if err := rows.Scan(&a, &b, &cc, &d); err != nil {
				return err
			}
			details = append(details, d)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	used := false
	for _, d := range details {
		if strings.Contains(d, "USING INDEX messages_with_attachments") {
			used = true
		}
		if strings.HasPrefix(d, "SCAN m") && !strings.Contains(d, "messages_with_attachments") {
			t.Fatalf("messages 全表掃：%v", details)
		}
	}
	if !used {
		t.Fatalf("%v", details)
	}
}

func TestAWriteFailureMarksTheRowFailedAndReconcileCleansItUp(t *testing.T) {
	e := newEnv(t)
	p := e.row("f1", "failed", db.Now(), "local", "")
	if got := ReconcileOrphans(e.ctx, e.d); got != 1 {
		t.Fatalf("reconcile = %d", got)
	}
	if _, ok := e.state("f1"); ok || exists(p) {
		t.Fatal("failed 列與檔案要一起清掉")
	}
	if got := ReconcileOrphans(e.ctx, e.d); got != 0 {
		t.Fatalf("second pass = %d", got)
	}
}

func TestUnreferencedReadyAttachmentsAreSweptAfterTheRetentionButReferencedOnesNever(t *testing.T) {
	e := newEnv(t)
	old := db.IsoIn(-3 * 86400)
	paths := map[string]string{
		"old-unbound":   e.row("old-unbound", "ready", old, "local", ""),
		"fresh-unbound": e.row("fresh-unbound", "ready", db.Now(), "local", ""),
		"old-bound":     e.row("old-bound", "ready", old, "local", ""),
		"old-named":     e.row("old-named", "ready", old, "local", ""),
		"old-staging":   e.row("old-staging", "staging", old, "local", ""),
	}
	e.message("bound-msg", nil)
	e.exec("UPDATE attachments SET message_id = 'bound-msg' WHERE id = 'old-bound'")
	named := `[{"id":"old-named"}]`
	e.message("named-msg", &named)
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 1 {
		t.Fatalf("swept = %d，只有 old-unbound", got)
	}
	if _, ok := e.state("old-unbound"); ok || exists(paths["old-unbound"]) {
		t.Fatal("row 與檔案都清掉")
	}
	for _, kept := range []string{"fresh-unbound", "old-bound", "old-named", "old-staging"} {
		if _, ok := e.state(kept); !ok || !exists(paths[kept]) {
			t.Fatalf("%s 不能動", kept)
		}
	}
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 0 {
		t.Fatalf("冪等：%d", got)
	}
}

func TestResolvingAnOldUploadProtectsItFromTheSweepUntilItIsBound(t *testing.T) {
	e := newEnv(t)
	p := e.row("r1", "ready", db.Now(), "local", "")
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 0 || !exists(p) {
		t.Fatalf("剛被 resolve（created_at 刷新）的附件不能當孤兒：%d", got)
	}
}

func TestStagingAndFailedRowsAreInvisibleUntilReconciledAway(t *testing.T) {
	e := newEnv(t)
	p1 := e.row("orphan-staging", "staging", db.Now(), "local", "")
	p2 := e.row("orphan-failed", "failed", db.Now(), "local", "")
	if got := ReconcileOrphans(e.ctx, e.d); got != 2 {
		t.Fatalf("reconcile = %d", got)
	}
	if exists(p1) || exists(p2) {
		t.Fatal("orphan file should be cleaned up")
	}
	if got := ReconcileOrphans(e.ctx, e.d); got != 0 {
		t.Fatalf("second = %d", got)
	}
}

func TestASweptRemoteAttachmentKeepsItsRowUntilTheRemoteFileIsReallyGone(t *testing.T) {
	e := newEnv(t)
	e.remoteHost("rh", func(string) error { return errTimeout })
	local := e.row("rsw1", "ready", db.IsoIn(-3*86400), "rh", "/remote/rsw1.png")
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 0 {
		t.Fatalf("遠端刪不掉不算清掉：%d", got)
	}
	if s, ok := e.state("rsw1"); !ok || s != "failed" {
		t.Fatalf("row 留著、標成 failed：%q %v", s, ok)
	}
	e.hosts.calls = nil
	e.remoteHost("rh", func(string) error { return nil })
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 1 {
		t.Fatalf("遠端刪成了才刪 row：%d", got)
	}
	if _, ok := e.state("rsw1"); ok {
		t.Fatal("row 應已刪除")
	}
	found := false
	for _, c := range e.hosts.calls["rh"] {
		if strings.Contains(c, "rm -f") && strings.Contains(c, "/remote/rsw1.png") {
			found = true
		}
	}
	if !found {
		t.Fatalf("遠端那份要真的 rm：%v", e.hosts.calls)
	}
	if exists(local) {
		t.Fatal("本機副本也要刪掉")
	}
}

func TestReconcileKeepsAStagingRowWhoseRemoteDeleteFailed(t *testing.T) {
	e := newEnv(t)
	e.remoteHost("rh", func(string) error { return errTimeout })
	e.row("rrc1", "staging", db.Now(), "rh", "/remote/rrc1.png")
	if got := ReconcileOrphans(e.ctx, e.d); got != 0 {
		t.Fatalf("開機不清遠端的列：%d", got)
	}
	if s, _ := e.state("rrc1"); s != "failed" {
		t.Fatalf("state = %q", s)
	}
	e.remoteHost("rh", func(string) error { return nil })
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 1 {
		t.Fatalf("swept = %d", got)
	}
	if _, ok := e.state("rrc1"); ok {
		t.Fatal("row 應已刪除")
	}
}

func TestReconcileAtStartupNeverSshesARemoteHost(t *testing.T) {
	e := newEnv(t)
	e.remoteHost("rh", func(string) error { return errTimeout })
	e.row("rs1", "staging", db.Now(), "rh", "/remote/rs1.png")
	e.row("rs2", "failed", db.Now(), "rh", "/remote/rs2.png")
	if got := ReconcileOrphans(e.ctx, e.d); got != 0 {
		t.Fatalf("reconcile = %d", got)
	}
	if n := len(e.hosts.calls["rh"]); n != 0 {
		t.Fatalf("開機路徑不能 ssh 遠端主機：%d", n)
	}
	for _, id := range []string{"rs1", "rs2"} {
		if s, _ := e.state(id); s != "failed" {
			t.Fatalf("%s state = %q", id, s)
		}
	}
	e.remoteHost("rh", func(string) error { return nil })
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 2 {
		t.Fatalf("swept = %d", got)
	}
	all := strings.Join(e.hosts.calls["rh"], "\n")
	for _, p := range []string{"/remote/rs1.png", "/remote/rs2.png"} {
		if !strings.Contains(all, p) || !strings.Contains(all, "rm -f") {
			t.Fatalf("%s 沒 rm：%s", p, all)
		}
	}
	for _, id := range []string{"rs1", "rs2"} {
		if _, ok := e.state(id); ok {
			t.Fatalf("%s 應已刪除", id)
		}
	}
}

func TestOneUnreachableHostIsTriedOncePerSweep(t *testing.T) {
	e := newEnv(t)
	e.remoteHost("dead", func(string) error { return errTimeout })
	e.remoteHost("alive", func(string) error { return nil })
	for _, id := range []string{"da1", "da2", "da3"} {
		e.row(id, "failed", db.Now(), "dead", "/remote/"+id+".png")
	}
	e.row("ua1", "failed", db.Now(), "alive", "/remote/ua1.png")
	if got := SweepUnreferenced(e.ctx, e.d, 24*3600); got != 1 {
		t.Fatalf("swept = %d", got)
	}
	if n := len(e.hosts.calls["dead"]); n != 1 {
		t.Fatalf("連不上的主機同一輪只 ssh 一次：%d", n)
	}
	for _, id := range []string{"da1", "da2", "da3"} {
		if s, _ := e.state(id); s != "failed" {
			t.Fatalf("%s 留著：%q", id, s)
		}
	}
	if _, ok := e.state("ua1"); ok {
		t.Fatal("ua1 應已刪除")
	}
}

func TestARowWhoseHostIsNoLongerConfiguredIsCleanedAtOnce(t *testing.T) {
	e := newEnv(t)
	e.row("rgh1", "staging", db.Now(), "zz-no-such-host", "/remote/rgh1.png")
	if got := ReconcileOrphans(e.ctx, e.d); got != 1 {
		t.Fatalf("reconcile = %d", got)
	}
	if _, ok := e.state("rgh1"); ok {
		t.Fatal("row 應已刪除")
	}
}

func TestRemoteRemoveScriptRefusesSymlinkedDirs(t *testing.T) {
	got := RemoteRemoveScript("/home/u/proj/.agents-manager/attachments/a b.png")
	want := "d1='/home/u/proj/.agents-manager'; d2='/home/u/proj/.agents-manager/attachments'; p='/home/u/proj/.agents-manager/attachments/a b.png'\nif [ ! -L \"$d1\" ] && [ ! -L \"$d2\" ]; then rm -f \"$p\"; fi\n"
	if got != want {
		t.Fatalf("%q", got)
	}
	if parentOf("x") != "." || parentOf("/x") != "/" {
		t.Fatal("parentOf")
	}
}

func TestSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	src, err := os.ReadFile("../../../crates/am-base/src/attach.rs")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, q := range []string{sqlListOrphans, sqlStagingFailed, sqlDeleteOrphan, sqlDeleteFailed, sqlListFailed, NamedByAMessage} {
		if !strings.Contains(s, q) {
			t.Errorf("attach.rs 裡找不到逐字的 %q", q)
		}
	}
	for _, frag := range []string{
		"SELECT a.id, a.local_path, a.agent_path, a.host FROM attachments a\n          WHERE a.state = 'ready' AND a.message_id IS NULL AND {created} <= ? AND {named}",
		"UPDATE attachments AS a SET state = 'failed' WHERE a.id = ? AND a.state = 'ready' AND a.message_id IS NULL AND {created} <= ? AND {named}",
		`format!("COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', {col}), {col})")`,
	} {
		if !strings.Contains(s+mustRead(t, "../../../crates/am-base/src/db.rs"), frag) {
			t.Errorf("Rust 來源裡找不到 %q", frag)
		}
	}
	if !strings.Contains(sqlCandidates, createdAt) || createdAt != strings.ReplaceAll("COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', {col}), {col})", "{col}", "a.created_at") {
		t.Error("created_at 正規化與 db::ts_sql 不一致")
	}
}

func mustRead(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
