package cacheclock

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"
)

const bareSchema = `CREATE TABLE conversations (id TEXT PRIMARY KEY, bot_id TEXT NOT NULL);
CREATE TABLE turns (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, status TEXT NOT NULL,
                    created_at TEXT NOT NULL, completed_at TEXT, client_request_id TEXT, prompt_text TEXT, delivery TEXT NOT NULL DEFAULT 'pending', cache_ttl_secs INTEGER NOT NULL DEFAULT 300);
CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, role TEXT NOT NULL,
                       content TEXT NOT NULL, created_at TEXT NOT NULL, turn_id TEXT);
CREATE TABLE keep_warm_skip (bot_id TEXT PRIMARY KEY, since TEXT NOT NULL);
INSERT INTO conversations VALUES ('c','b');`

func openSQL(t *testing.T, schema string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	execSQL(t, conn, schema)
	return conn
}

func bareDB(t *testing.T) *sql.DB {
	t.Helper()
	return openSQL(t, bareSchema)
}

func execSQL(t *testing.T, conn *sql.DB, q string) {
	t.Helper()
	if _, err := conn.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func lastOf(t *testing.T, conn *sql.DB, botID string) *LastTurn {
	t.Helper()
	last, err := LastTurnForBot(context.Background(), conn, botID)
	if err != nil {
		t.Fatal(err)
	}
	if last == nil {
		t.Fatalf("bot %s 應有最近回合", botID)
	}
	return last
}

func TestSQLLastTurnSkipsQueuedAndPicksTheNewest(t *testing.T) {
	ctx := context.Background()
	conn := openSQL(t, `CREATE TABLE conversations (id TEXT PRIMARY KEY, bot_id TEXT NOT NULL);
CREATE TABLE turns (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, status TEXT NOT NULL,
                    created_at TEXT NOT NULL, completed_at TEXT, client_request_id TEXT, prompt_text TEXT, delivery TEXT NOT NULL DEFAULT 'pending', cache_ttl_secs INTEGER NOT NULL DEFAULT 300);
CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, role TEXT NOT NULL,
                       content TEXT NOT NULL, created_at TEXT NOT NULL, turn_id TEXT);
CREATE TABLE keep_warm_skip (bot_id TEXT PRIMARY KEY, since TEXT NOT NULL);
CREATE TABLE bots (id TEXT PRIMARY KEY, deleted_at TEXT);
INSERT INTO bots VALUES ('b1',NULL),('b7','2026-10-04T09:00:00.000Z');
INSERT INTO conversations VALUES ('c1','b1'),('c2','b2'),('c3','b3'),('c4','b4'),('c5','b5'),('c6','b6'),('c7','b7');
INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t7x','c7','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL);
INSERT INTO keep_warm_skip VALUES ('b4','2026-10-04T11:30:00.000Z');
INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t1','c1','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('t2','c1','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:04:00.000Z',NULL),
  ('t4','c2','in_flight','2026-10-04T11:50:00.000Z',NULL,NULL),
  ('t5','c3','queued','2026-10-04T11:50:00.000Z',NULL,NULL),
  ('k1','c1','completed','2026-10-04T11:20:00.000Z','2026-10-04T11:21:00.000Z','keepalive:2026-10-04T11:04:00.000Z'),
  ('k2','c1','failed','2026-10-04T11:40:00.000Z','2026-10-04T11:40:01.000Z','keepalive:x'),
  ('t3','c1','queued','2026-10-04T11:30:00.000Z',NULL,NULL),
  ('k3','c3','in_flight','2026-10-04T11:50:00.000Z',NULL,'keepalive:y'),
  ('t6','c4','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('k4','c4','completed','2026-10-04T11:20:00.000Z','2026-10-04T11:21:00.000Z','keep-warm:2026-10-04T10:05:00.000Z'),
  ('t7','c5','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('k5','c5','completed','2026-10-04T11:20:00.000Z','2026-10-04T11:21:00.000Z','keep-warm:z'),
  ('t8','c5','completed','2026-10-04T11:30:00.000Z','2026-10-04T11:31:00.000Z',NULL),
  ('t9','c6','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('k6a','c6','completed','2026-10-04T10:58:00.000Z','2026-10-04T10:59:00.000Z','keep-warm:a'),
  ('t10','c6','completed','2026-10-04T12:00:00.000Z','2026-10-04T12:01:00.000Z',NULL),
  ('k6b','c6','completed','2026-10-04T12:58:00.000Z','2026-10-04T12:59:00.000Z','keep-warm:b');
INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c2','system','主力 cache 到點壓縮：cache 年齡已 115 分鐘','2026-10-04T11:55:00.000Z'),
                            ('m2','c1','assistant','主力熱壓：不是系統訊息','2026-10-04T11:59:00.000Z'),
                            ('m3','c5','system','主力熱壓：cache 年齡已 111 分鐘','2026-10-04T11:45:00.000Z'),
                            ('m4','c6','system','主力熱壓：cache 年齡已 111 分鐘','2026-10-04T11:45:00.000Z');`)
	all, err := LastTurnsByBot(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	b1 := *done("2026-10-04T11:04:00.000Z")
	b1.KeptWarmAt = sp("2026-10-04T11:21:00.000Z")
	b1.CacheTTLSecs = ip(300)
	if !reflect.DeepEqual(all["b1"], b1) {
		t.Fatalf("b1：%+v", all["b1"])
	}
	if got := all["b2"]; got.Status != "in_flight" || got.KeptWarmAt != nil {
		t.Fatalf("b2：%+v", got)
	}
	if _, ok := all["b3"]; ok {
		t.Fatal("b3 只有 queued 回合，不該出現")
	}
	if _, ok := all["b7"]; ok {
		t.Fatal("軟刪的 bot 不算")
	}
	if b1.KeepWarmRepliedAt != nil {
		t.Fatal("b1 的 keep_warm_replied_at 應為 nil")
	}
	b4 := all["b4"]
	if b4.KeepWarmRepliedAt == nil || *b4.KeepWarmRepliedAt != "2026-10-04T11:21:00.000Z" {
		t.Fatalf("b4 keep_warm_replied_at：%v", b4.KeepWarmRepliedAt)
	}
	if b4.KeptWarmAt == nil || *b4.KeptWarmAt != "2026-10-04T11:21:00.000Z" {
		t.Fatalf("新前綴 keep-warm: 一樣算保溫時間：%v", b4.KeptWarmAt)
	}
	if !b4.KeepWarmSkip || all["b1"].KeepWarmSkip {
		t.Fatal("keep_warm_skip 表有列才算「不用保溫」")
	}
	b5 := all["b5"]
	if b5.KeepWarmRepliedAt != nil || b5.CompletedAt == nil || *b5.CompletedAt != "2026-10-04T11:31:00.000Z" {
		t.Fatalf("b5：%+v", b5)
	}
	if b5.KeptWarmAt != nil {
		t.Fatal("熱壓（11:45）比保溫（11:21）晚：熱壓後視為涼掉，保溫不再算")
	}
	if b6 := all["b6"]; b6.KeptWarmAt == nil || *b6.KeptWarmAt != "2026-10-04T12:59:00.000Z" {
		t.Fatalf("b6 kept_warm_at：%v", b6.KeptWarmAt)
	}
	one, err := LastTurnForBot(ctx, conn, "b1")
	if err != nil || !reflect.DeepEqual(*one, b1) {
		t.Fatalf("LastTurnForBot(b1)：%+v %v", one, err)
	}
	none, err := LastTurnForBot(ctx, conn, "b3")
	if err != nil || none != nil {
		t.Fatalf("LastTurnForBot(b3) 應為 nil：%+v %v", none, err)
	}
}

func TestSQLSameMillisecondTurnsAreOrderedByInsertionNotULID(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('tz','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:01:00.000Z',NULL),
  ('ta','c','failed','2026-10-04T11:00:00.000Z','2026-10-04T11:02:00.000Z',NULL);`)
	last := lastOf(t, conn, "b")
	if last.Status != "failed" || last.CompletedAt == nil || *last.CompletedAt != "2026-10-04T11:02:00.000Z" {
		t.Fatalf("同毫秒應以寫入順序（rowid）為準：%+v", last)
	}
}

func TestSQLCompactionStopsTheCountdownUntilANewTurn(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('k','c','completed','2026-10-04T11:30:00.000Z','2026-10-04T11:31:00.000Z','keep-warm:a');
INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','手動 /compact：200K tokens → 摘要 10K tokens','2026-10-04T11:00:00.000Z');`)
	last := lastOf(t, conn, "b")
	if last.CompactedAt == nil || *last.CompactedAt != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("compacted_at：%v", last.CompactedAt)
	}
	c := New(fakeWindows{}, testClock())
	run := annotateRun("r-compact", "idle")
	c.Annotate(run, "claude", last, testNowTime)
	if run["cache_compacted"] != true {
		t.Fatal("手動壓縮（11:00）晚於最後活動（10:05），保溫回合不算")
	}
	codex := annotateRun("r-compact-codex", "idle")
	c.Annotate(codex, "codex", last, testNowTime)
	if codex["cache_compacted"] != true {
		t.Fatal("codex 壓縮後 cache 也算沒了")
	}

	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES ('t1','c','completed','2026-10-04T11:10:00.000Z','2026-10-04T11:12:00.000Z',NULL)`)
	last = lastOf(t, conn, "b")
	if last.CompactedAt != nil {
		t.Fatalf("壓縮後有新回合應清掉 compacted_at：%v", *last.CompactedAt)
	}
	c.Annotate(run, "claude", last, testNowTime)
	if run["cache_compacted"] != false {
		t.Fatal("壓縮後有新回合，倒數恢復")
	}

	working := *done("2026-10-04T10:05:00.000Z")
	working.CompactedAt = sp("2026-10-04T11:00:00.000Z")
	busy := annotateRun("r-compact-busy", "working")
	c.Annotate(busy, "claude", &working, testNowTime)
	if busy["cache_compacted"] != false {
		t.Fatal("工作中不算壓縮停倒數")
	}
}

func TestSQLAWarmCompactionNoteStopsTheCountdownToo(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL);
INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','主力熱壓：cache 年齡已 58 分鐘，自動送出 /compact（熱壓）','2026-10-04T11:00:00.000Z');`)
	last := lastOf(t, conn, "b")
	if last.CompactedAt == nil || *last.CompactedAt != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("熱壓 compacted_at：%v", last.CompactedAt)
	}
	c := New(fakeWindows{}, testClock())
	run := annotateRun("r-warm", "idle")
	c.Annotate(run, "claude", last, testNowTime)
	if run["cache_compacted"] != true {
		t.Fatal("熱壓也會停倒數")
	}
}

func TestSQLSystemCompactionMovesTheClockWithoutStoppingTheCountdown(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL);
INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','Claude 閒置壓縮：200K tokens → 摘要 10K tokens','2026-10-04T11:00:00.000Z');`)
	last := lastOf(t, conn, "b")
	if last.CompactedAt != nil {
		t.Fatal("系統壓縮不是 compacted")
	}
	if last.SystemCompactedAt == nil || *last.SystemCompactedAt != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("system_compacted_at：%v", last.SystemCompactedAt)
	}
	c := New(fakeWindows{}, testClock())
	idle := annotateRun("r-sys-idle", "idle")
	c.Annotate(idle, "claude", last, testNowTime)
	if idle["cache_compacted"] != false {
		t.Fatal("閒置系統壓縮：倒數照常")
	}
	if idle["last_api_at"] != "2026-10-04T11:00:00.000Z" {
		t.Fatalf("計時從壓縮完成起算：%v", idle["last_api_at"])
	}
}

func TestSQLAnInTurnAutoCompactionCountsFromTheTurnEnd(t *testing.T) {
	notes := []string{
		"Claude 自動壓縮（context 快滿）：180K tokens → 摘要 12K tokens",
		"Claude 壓縮了對話。",
		"Claude 閒置壓縮：200K tokens",
	}
	for _, note := range notes {
		conn := bareDB(t)
		execSQL(t, conn, fmt.Sprintf(`INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t1','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:00:10.022Z',NULL);
INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','%s','2026-10-04T11:00:10.000Z');`, note))
		last := lastOf(t, conn, "b")
		if last.CompactedAt != nil {
			t.Fatalf("%s：不是 compacted", note)
		}
		c := New(fakeWindows{}, testClock())
		run := annotateRun("r-auto", "idle")
		c.Annotate(run, "claude", last, testNowTime)
		if run["cache_compacted"] != false {
			t.Fatalf("%s：倒數不停", note)
		}
		if run["last_api_at"] != "2026-10-04T11:00:10.022Z" {
			t.Fatalf("%s：回合完成時間起算：%v", note, run["last_api_at"])
		}
	}
}

func TestSQLKeepWarmReplyThenSameMillisecondUserTurnClearsTheBadge(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('k','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:01:00.000Z','keep-warm:a'),
  ('u','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:02:00.000Z',NULL);`)
	if last := lastOf(t, conn, "b"); last.KeepWarmRepliedAt != nil {
		t.Fatalf("使用者回合在保溫回覆之後（同毫秒、rowid 較大），徽章應清掉：%v", *last.KeepWarmRepliedAt)
	}
}

func TestSQLATurnThatNeverReachedTheCLIIsNotTheLastActivity(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id, delivery) VALUES
  ('x','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T13:00:00.000Z',NULL,'ok'),
  ('y','c','failed','2026-10-04T10:05:00.000Z','2026-10-04T10:06:00.000Z',NULL,'failed');`)
	last := lastOf(t, conn, "b")
	if last.Status != "completed" || last.CompletedAt == nil || *last.CompletedAt != "2026-10-04T13:00:00.000Z" {
		t.Fatalf("未送進 CLI 的回合不算最後活動：%+v", last)
	}
	execSQL(t, conn, "UPDATE turns SET delivery = 'ok' WHERE id = 'y'")
	last = lastOf(t, conn, "b")
	if last.Status != "failed" || last.CompletedAt == nil || *last.CompletedAt != "2026-10-04T10:06:00.000Z" {
		t.Fatalf("送進去過的失敗回合照算：%+v", last)
	}
}

func TestSQLUserTurnThenSameMillisecondKeepWarmReplyKeepsTheBadge(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('u','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:02:00.000Z',NULL),
  ('k','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:01:00.000Z','keep-warm:a');`)
	last := lastOf(t, conn, "b")
	if last.KeepWarmRepliedAt == nil || *last.KeepWarmRepliedAt != "2026-10-04T11:01:00.000Z" {
		t.Fatalf("保溫回覆應保留徽章：%v", last.KeepWarmRepliedAt)
	}
}

func TestSQLACompactCommandTurnWithoutANoteCountsAsCompaction(t *testing.T) {
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t0','c','completed','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z',NULL),
  ('t1','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:00:30.000Z',NULL);
INSERT INTO messages (id, conversation_id, role, content, created_at, turn_id) VALUES
  ('u1','c','user',' /compact ','2026-10-04T11:00:00.000Z','t1');`)
	if last := lastOf(t, conn, "b"); last.CompactedAt == nil || *last.CompactedAt != "2026-10-04T11:00:30.000Z" {
		t.Fatalf("agy 的 /compact 回合要算壓縮：%v", last.CompactedAt)
	}
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, client_request_id) VALUES
  ('t2','c','completed','2026-10-04T11:10:00.000Z','2026-10-04T11:12:00.000Z',NULL);
INSERT INTO messages (id, conversation_id, role, content, created_at, turn_id) VALUES
  ('u2','c','user','/compactness 是什麼','2026-10-04T11:10:00.000Z','t2');`)
	if last := lastOf(t, conn, "b"); last.CompactedAt != nil {
		t.Fatalf("不是 /compact 指令的回合不算壓縮：%v", *last.CompactedAt)
	}
}

func TestSQLACodexCompactTurnStopsTheCountdownHoweverLongItTook(t *testing.T) {
	for status, compacted := range map[string]bool{"completed": true, "completed_fallback": true, "failed": false, "in_flight": false} {
		conn := bareDB(t)
		execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, delivery, created_at, completed_at, prompt_text) VALUES
  ('t0','c','completed','ok','2026-10-04T10:00:00.000Z','2026-10-04T10:05:00.000Z','hi'),
  ('t1','c','`+status+`','ok','2026-10-04T11:00:00.000Z','2026-10-04T11:03:00.000Z','/compact');
INSERT INTO messages (id, conversation_id, role, content, created_at) VALUES ('m1','c','system','Codex 閒置壓縮：已閒置 55 分鐘，cache 過期前自動送出 /compact','2026-10-04T11:00:02.000Z');`)
		last := lastOf(t, conn, "b")
		if !last.CompactCommand || CompactedSince(sp("2026-10-04T11:03:00.000Z"), last) != compacted {
			t.Fatalf("%s: %+v", status, last)
		}
	}
	conn := bareDB(t)
	execSQL(t, conn, `INSERT INTO turns (id, conversation_id, status, created_at, completed_at, prompt_text) VALUES
  ('t0','c','completed','2026-10-04T11:00:00.000Z','2026-10-04T11:03:00.000Z','/compact'),
  ('t1','c','completed','2026-10-04T11:10:00.000Z','2026-10-04T11:11:00.000Z','explain /compact');`)
	if last := lastOf(t, conn, "b"); last.CompactCommand || last.CompactedAt != nil {
		t.Fatalf("%+v", last)
	}
}
