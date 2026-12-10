package webpush

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func snoozeEnv() (ResetSnooze, *portstest.FakeLocalFS) {
	fs := portstest.NewFakeLocalFS(nil)
	fs.Mkdir("/data")
	return ResetSnooze{FS: fs, DataDir: "/data"}, fs
}

func TestExpiredSnoozeIsPrunedAndLiveOneIsReported(t *testing.T) {
	ctx := context.Background()
	r, _ := snoozeEnv()
	if _, err := r.Set(ctx, "m4p/codex:co0", ts(t, "2026-11-19T11:00:00Z"), ts(t, "2026-11-19T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if got, ok := r.SnoozedUntil(ctx, "m4p/codex:co0", ts(t, "2026-11-19T10:30:00Z")); !ok || got != "2026-11-19T11:00:00.000Z" {
		t.Fatal(got, ok)
	}
	if _, ok := r.SnoozedUntil(ctx, "m4p/codex:co0", ts(t, "2026-11-19T11:00:00Z")); ok {
		t.Fatal("到期即失效")
	}
	if len(r.Load(ctx, ts(t, "2026-11-19T12:00:00Z"))) != 0 {
		t.Fatal("過期的已清掉")
	}
}

func TestClearRemovesAndReportsPresence(t *testing.T) {
	ctx := context.Background()
	r, _ := snoozeEnv()
	if _, err := r.Set(ctx, "codex", ts(t, "2026-11-22T10:00:00Z"), ts(t, "2026-11-19T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.Clear(ctx, "codex", ts(t, "2026-11-19T10:00:00Z")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := r.Clear(ctx, "codex", ts(t, "2026-11-19T10:00:00Z")); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestSnoozingForgetsThatKeysSeenExhaustionsAndSnoozedKeysListsLiveOnes(t *testing.T) {
	ctx := context.Background()
	r, fs := snoozeEnv()
	fs.Seed("/data/push-reset-seen.json", []byte(`{"codex|r1":1,"codex|r2":2,"claude|r1":3}`), 0o600)
	now := ts(t, "2026-11-19T10:00:00Z")
	if _, err := r.Set(ctx, "codex", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	raw, _ := fs.ReadFile(ctx, "/data/push-reset-seen.json", 0)
	var seen map[string]int64
	if err := serdejson.Unmarshal(raw, &seen); err != nil || len(seen) != 1 || seen["claude|r1"] != 3 {
		t.Fatal("暫停結束後同一次耗盡可以再推", seen, err)
	}
	if got := r.SnoozedKeys(ctx, now); len(got) != 1 || !got["codex"] {
		t.Fatal(got)
	}
	fs.SetData("/data/reset-offer-snooze.json", []byte("not json"))
	if len(r.SnoozedKeys(ctx, now)) != 0 {
		t.Fatal("讀不懂當空的")
	}
}

const coversSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','h1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','b2','claude','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c2','b2','t');
INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES
 ('m1','c1','assistant','a','hook','2026-11-19T10:00:00.000Z'),
 ('m2','c1','assistant','b','hook','2026-11-19T10:00:00.000Z'),
 ('m3','c1','assistant','c','hook','2026-11-19T10:00:05.000Z'),
 ('n1','c2','assistant','d','hook','2026-11-19T09:00:00.000Z');
`

func TestReadMarksCoverMessagesUpToTheMarkAndOnlyForThatBot(t *testing.T) {
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, coversSeed+`INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('b1','2026-11-19T10:00:00.000Z','m1');`)
	d := DBReadMarks{DB: store}
	check := func(bot, msg string, want bool, why string) {
		t.Helper()
		got, err := d.Covers(ctx, bot, msg)
		if err != nil || got != want {
			t.Fatal(why, bot, msg, got, err)
		}
	}
	check("b1", "m1", true, "標記那則本身已讀")
	check("b1", "m2", false, "同一時刻、rowid 在標記之後：未讀")
	check("b1", "m3", false, "標記之後：未讀")
	check("b2", "n1", false, "沒有標記的 bot：沒讀")
	check("b1", "n1", false, "別顆 bot 的訊息不算")
	check("b1", "nope", false, "沒有這則")

	store, _ = testdb.ShadowStore(t, coversSeed+`INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('b1','2026-11-19T10:00:00.000Z','zz-gone');`)
	d = DBReadMarks{DB: store}
	check("b1", "m2", true, "標記訊息找不到時同一時刻退回比 id")
	store, _ = testdb.ShadowStore(t, coversSeed+`INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('b1','2026-11-19T10:00:09.000Z','m3');`)
	d = DBReadMarks{DB: store}
	check("b1", "m3", true, "標記時間在後：已讀")
}
