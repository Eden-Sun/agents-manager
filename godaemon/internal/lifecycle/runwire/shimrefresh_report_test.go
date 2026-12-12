package runwire

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const shimReportSeed = "INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-exp','/test/p-exp','exp','t','local','expert');\n" +
	"INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-norm','/test/p-norm','norm','t','local','normal');\n" +
	"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-exp','p-exp','b-exp','claude','t1','t');\n" +
	"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-norm','p-norm','b-norm','claude','t2','t');\n"

func fnv1a12(content []byte) string {
	var h uint64 = 0xcbf29ce484222325
	for _, b := range content {
		h ^= uint64(b)
		h *= 0x100000001b3
	}
	return fmt.Sprintf("%016x", h)[:12]
}

func shimReportHandle(t *testing.T) *sql.DB {
	t.Helper()
	live, _ := testdb.Fresh(t, shimReportSeed)
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw
}

type inboxRow struct {
	kind, botID, payload string
}

func inboxRows(t *testing.T, conn *sql.DB, eventKey string) []inboxRow {
	t.Helper()
	rows, err := conn.Query("SELECT kind, COALESCE(bot_id,''), payload_json FROM supervisor_inbox WHERE event_key = ?", eventKey)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []inboxRow
	for rows.Next() {
		var r inboxRow
		if err := rows.Scan(&r.kind, &r.botID, &r.payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func herdrContent(t *testing.T) string {
	t.Helper()
	for _, sh := range herdrshim.Shims() {
		if sh.Name == "herdr" {
			return sh.Content
		}
	}
	t.Fatal("herdr is not in the shim table")
	return ""
}

func TestAStaleShimReportsTheBotAndAnExpertBotAlsoRaisesAnOpsAlert(t *testing.T) {
	conn := shimReportHandle(t)
	store, err := db.NewCoreStore(conn)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	b := &Base{Store: store, DataDir: dataDir}

	b.reportStaleShim(context.Background(), herdrshim.LocalFailure{Who: "b-norm/herdr", Error: "permission denied"})

	hash := fnv1a12([]byte(herdrContent(t)))
	key := "bot_shim_stale:b-norm/herdr:" + hash
	rows := inboxRows(t, conn, key)
	if len(rows) != 1 {
		t.Fatalf("rows for %s = %d, want 1", key, len(rows))
	}
	if rows[0].kind != "bot_shim_stale" || rows[0].botID != "b-norm" {
		t.Fatalf("row kind/bot = %q/%q", rows[0].kind, rows[0].botID)
	}
	for _, want := range []string{
		`"bot_id":"b-norm"`,
		`"shim":"herdr"`,
		`"path":"` + filepath.Join(dataDir, "bots", "b-norm", "bin", "herdr") + `"`,
		`"embedded_hash":"` + hash + `"`,
		`"error":"permission denied"`,
		"這顆 bot 手上還是舊 shim",
	} {
		if !strings.Contains(rows[0].payload, want) {
			t.Fatalf("payload misses %s:\n%s", want, rows[0].payload)
		}
	}
	if got := inboxRows(t, conn, "expert-shim-stale:b-norm/herdr"); len(got) != 0 {
		t.Fatalf("a normal bot must not raise the expert alert: %v", got)
	}
}

func TestAStaleShimOfAnExpertBotAlsoRaisesTheExpertOpsAlert(t *testing.T) {
	conn := shimReportHandle(t)
	store, err := db.NewCoreStore(conn)
	if err != nil {
		t.Fatal(err)
	}
	b := &Base{Store: store, DataDir: t.TempDir()}

	b.reportStaleShim(context.Background(), herdrshim.LocalFailure{Who: "b-exp/herdr", Error: "read-only file system"})

	alert := inboxRows(t, conn, "expert-shim-stale:b-exp/herdr")
	if len(alert) != 1 || alert[0].kind != "ops_alert" || alert[0].botID != "b-exp" {
		t.Fatalf("expert alert rows = %v, want one ops_alert for b-exp", alert)
	}
	if !strings.Contains(alert[0].payload, "專家模式派工權限可能過期") {
		t.Fatalf("expert alert payload = %s", alert[0].payload)
	}
	if got := inboxRows(t, conn, "bot_shim_stale:b-exp/herdr:"+fnv1a12([]byte(herdrContent(t)))); len(got) != 1 {
		t.Fatalf("the stale shim itself must still be reported: %d rows", len(got))
	}
}
