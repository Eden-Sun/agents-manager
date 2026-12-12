package resumegate

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

type emitted struct {
	mu   sync.Mutex
	msgs []db.Message
}

func (e *emitted) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	e.mu.Lock()
	e.msgs = append(e.msgs, m)
	e.mu.Unlock()
}

func at(t *testing.T, iso string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func ptr(s string) *string { return &s }

func botAndRun(startedAt string) (db.Bot, db.Run) {
	return db.Bot{ID: "b", Name: "gate", Kind: "claude", InjectHooks: 1},
		db.Run{ID: "r", BotID: "b", State: "running", AgentStatus: "idle", StartedAt: startedAt, ResumeSessionID: ptr("s-1")}
}

func TestOnlyAnUnconfirmedClaudeResumeWithHooksWaitsAndOnlyForTheWindow(t *testing.T) {
	t.Parallel()
	bot, run := botAndRun("2026-09-18T08:00:00.000Z")
	soon := at(t, "2026-09-18T08:00:30Z")
	if got := Decide(bot, run, soon); got != (Gate{Kind: Waiting, Expected: "s-1", Left: 90 * time.Second}) {
		t.Fatalf("%+v", got)
	}
	expired := Gate{Kind: Expired, Expected: "s-1"}
	if got := Decide(bot, run, at(t, "2026-09-18T08:02:00Z")); got != expired {
		t.Fatalf("剛好到期：%+v", got)
	}
	if got := Decide(bot, run, at(t, "2026-09-18T09:00:00Z")); got != expired {
		t.Fatalf("%+v", got)
	}
	decided := run
	decided.ResumeOutcome = ptr("verified")
	if got := Decide(bot, decided, soon); got != (Gate{}) {
		t.Fatalf("已經有結論：%+v", got)
	}
	decided.ResumeOutcome = ptr("mismatch")
	if got := Decide(bot, decided, soon); got != (Gate{}) {
		t.Fatalf("對不上也是結論：%+v", got)
	}
	fresh := run
	fresh.ResumeSessionID = nil
	if got := Decide(bot, fresh, soon); got != (Gate{}) {
		t.Fatalf("沒要求接回：%+v", got)
	}
	fresh.ResumeSessionID = ptr("  ")
	if got := Decide(bot, fresh, soon); got != (Gate{}) {
		t.Fatalf("%+v", got)
	}
	hookless := bot
	hookless.InjectHooks = 0
	if got := Decide(hookless, run, soon); got != (Gate{}) {
		t.Fatalf("沒有 hook 就沒有驗證來源：%+v", got)
	}
	for _, kind := range []string{"codex", "grok"} {
		other := bot
		other.Kind = kind
		if got := Decide(other, run, soon); got != (Gate{}) {
			t.Fatalf("%s 要等第一個回合才回報，不在這裡等：%+v", kind, got)
		}
	}
	garbled := run
	garbled.StartedAt = "not a time"
	if got := Decide(bot, garbled, soon); got != expired {
		t.Fatalf("讀不懂就走退路，不要永遠卡住：%+v", got)
	}
}

func TestAPaneWaitingOnAHumanDoesNotBurnTheVerifyWindow(t *testing.T) {
	t.Parallel()
	bot, run := botAndRun("2026-09-23T16:00:00.000Z")
	longAfter := at(t, "2026-09-23T16:10:00Z")
	expired := Gate{Kind: Expired, Expected: "s-1"}
	if got := Decide(bot, run, longAfter); got != expired {
		t.Fatalf("沒卡住、狀態也沒變過：照原本的期限：%+v", got)
	}
	blocked := run
	blocked.AgentStatus = "blocked"
	if got := Decide(bot, blocked, longAfter); got != (Gate{Kind: Waiting, Expected: "s-1", Left: UnblockGrace}) {
		t.Fatalf("還在等人按信任提示：不可能有回報，不算到期：%+v", got)
	}
	unblocked := run
	unblocked.AgentStatusSince = ptr("2026-09-23T16:09:50.000Z")
	if got := Decide(bot, unblocked, longAfter); got != (Gate{Kind: Waiting, Expected: "s-1", Left: 50 * time.Second}) {
		t.Fatalf("剛按掉：再等一輪掃描：%+v", got)
	}
	unblocked.AgentStatusSince = ptr("2026-09-23T16:08:30.000Z")
	if got := Decide(bot, unblocked, longAfter); got != expired {
		t.Fatalf("寬限也過了：照樣走退路：%+v", got)
	}
	garbled := run
	garbled.AgentStatusSince = ptr("not a time")
	if got := Decide(bot, garbled, longAfter); got != expired {
		t.Fatalf("讀不懂不延：%+v", got)
	}
}

func seeded(t *testing.T, session, startedAt string) (*Service, *db.CoreStore, *emitted, db.Bot, db.Run) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','gate','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, resume_session_id)
 VALUES ('r','b','running','idle','ws-1','pane-1','agent','test','`+startedAt+`','`+session+`');`)
	out := &emitted{}
	s, err := New(Deps{Store: store, Clock: apibotcore.NewLiveClock(), Messages: out})
	if err != nil {
		t.Fatal(err)
	}
	bot, run := botAndRun(startedAt)
	run.ResumeSessionID = ptr(session)
	return s, store, out, bot, run
}

func scalars(t *testing.T, store *db.CoreStore, q string) []string {
	t.Helper()
	var out []string
	if err := store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v *string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			if v == nil {
				out = append(out, "<nil>")
			} else {
				out = append(out, *v)
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnExpiredWaitIsRecordedOnceWithAVisibleNoteAndThenReleased(t *testing.T) {
	t.Parallel()
	longAgo := time.Now().UTC().Add(-600 * time.Second).Format("2006-01-02T15:04:05.000Z")
	s, store, out, bot, run := seeded(t, "s-late", longAgo)
	if g := s.Gate(testCtx, bot, run, "c"); g != (Gate{}) {
		t.Fatalf("%+v", g)
	}
	if _, _, waiting := s.Check(testCtx, bot, run, "c"); waiting {
		t.Fatal("拿舊的 run 快照再問一次")
	}
	if got := scalars(t, store, "SELECT resume_outcome FROM runs WHERE id='r'"); got[0] != "unverified" {
		t.Fatal(got)
	}
	if got := scalars(t, store, "SELECT resume_session_id FROM runs WHERE id='r'"); got[0] != "s-late" {
		t.Fatalf("之後才到的 SessionStart 還要能比對：要接的 session 不清掉：%v", got)
	}
	notes := scalars(t, store, "SELECT content FROM messages WHERE conversation_id='c' AND role='system'")
	if len(notes) != 1 {
		t.Fatalf("只說一次：%v", notes)
	}
	if !strings.Contains(notes[0], "s-late") || !strings.Contains(notes[0], "確認不了") {
		t.Fatal(notes[0])
	}
	if len(out.msgs) != 1 || out.msgs[0].Content != notes[0] {
		t.Fatalf("the note must be emitted once: %+v", out.msgs)
	}
}

func TestAWaitInsideTheWindowWritesNothing(t *testing.T) {
	t.Parallel()
	s, store, out, bot, run := seeded(t, "s-now", db.Now())
	expected, left, waiting := s.Check(testCtx, bot, run, "c")
	if !waiting || expected != "s-now" || left <= 0 {
		t.Fatalf("%q %v %v", expected, left, waiting)
	}
	if got := scalars(t, store, "SELECT resume_outcome FROM runs WHERE id='r'"); got[0] != "<nil>" {
		t.Fatal(got)
	}
	if got := scalars(t, store, "SELECT content FROM messages WHERE conversation_id='c'"); len(got) != 0 || len(out.msgs) != 0 {
		t.Fatal(got)
	}
}

func TestSQLAndNoteMatchTheRustSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/resume_gate.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, GiveUpSQL) {
		t.Fatalf("SQL 與 Rust 原始碼不一致：%q", GiveUpSQL)
	}
	note := Note("{expected}", 0)
	note = strings.Replace(note, "0 秒內", "{waited} 秒內", 1)
	joined := strings.ReplaceAll(src, "\\\n         ", "")
	if !strings.Contains(joined, note) {
		t.Fatalf("說明文字與 Rust 不一致：%q", note)
	}
	if _, err := New(Deps{}); err != ErrMissingDeps {
		t.Fatal(err)
	}
}
