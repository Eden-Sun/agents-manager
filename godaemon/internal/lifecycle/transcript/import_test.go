package transcript

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeSink struct {
	msgs    []string
	turns   []string
	resumes int
	store   *db.CoreStore
}

func (f *fakeSink) MessageAdded(_ context.Context, _ string, id string) { f.msgs = append(f.msgs, id) }
func (f *fakeSink) TurnUpdated(_ context.Context, id string)            { f.turns = append(f.turns, id) }
func (f *fakeSink) ConsumeResume(ctx context.Context, bot BotRow, run RunRow, sid string) error {
	f.resumes++
	if f.store == nil {
		return nil
	}
	return f.store.Write(ctx, func(q db.CoreConn) error {
		_, err := ConsumeResume(ctx, q, bot, run, sid)
		return err
	})
}

type fakeHost struct {
	*fakeSink
	site    Site
	home    string
	pids    map[string][]int32
	echo    []string
	runtime int
	status  int
}

func (h *fakeHost) SiteFor(context.Context, BotRow, RunRow) (Site, bool, error) {
	return h.site, true, nil
}

func (h *fakeHost) GrokHome(context.Context, BotRow) (string, error) { return h.home, nil }

func (h *fakeHost) AgyHome(context.Context, BotRow, RunRow) (string, bool, error) {
	return h.home, true, nil
}

func (h *fakeHost) ClaudeRoots(context.Context, BotRow, RunRow) ([]string, error) {
	return nil, nil
}

func (h *fakeHost) HerdrSession(context.Context, RunRow) (string, bool) { return "", false }

func (h *fakeHost) PanePIDs(_ context.Context, run RunRow) ([]int32, error) {
	return h.pids[run.ID], nil
}

func (h *fakeHost) EchoTexts(context.Context, string) ([]string, error) { return h.echo, nil }

func (h *fakeHost) RecordRuntime(context.Context, BotRow, RunRow, string) { h.runtime++ }

func (h *fakeHost) RecordStatus(context.Context, BotRow, RunRow, string) { h.status++ }

type grokFixture struct {
	env    Env
	sink   *fakeSink
	host   *fakeHost
	store  *db.CoreStore
	botID  string
	convID string
	runID  string
}

func newGrokFixture(t *testing.T, cwd *string) grokFixture {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	clock := portstest.NewFakeClock(1_700_000_000_000)
	sink := &fakeSink{store: store}
	host := &fakeHost{fakeSink: sink}
	env := Env{Store: store, Relay: agentrelay.New(clock), H: host}
	f := grokFixture{env: env, sink: sink, host: host, store: store, botID: "b1", convID: "c1", runID: "r1"}
	err := store.Write(ctx, func(q db.CoreConn) error {
		if err := db.Insert(ctx, q, &db.Project{ID: "p1", Path: "/w", Label: "w", Host: "local", CreatedAt: "t0", Mode: "parent_child", ExecutorPoolJSON: "{}", RolePolicyJSON: "{}", ExecutorGrantsJSON: "[]", SpecialistDispatch: 1}); err != nil {
			return err
		}
		bot := db.NewBot(f.botID, "p1", "b1", "grok", "h-b1", "t0")
		bot.InjectHooks = 0
		bot.Cwd = cwd
		if err := db.Insert(ctx, q, &bot); err != nil {
			return err
		}
		conv := db.NewConversation(f.convID, f.botID, "t0")
		if err := db.Insert(ctx, q, &conv); err != nil {
			return err
		}
		run := db.NewRun(f.runID, f.botID, "running", "2026-01-01T00:00:00Z")
		run.Adopted = 1
		return db.Insert(ctx, q, &run)
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f grokFixture) turn(t *testing.T, id, status string, prompt string, source string) {
	t.Helper()
	ctx := context.Background()
	err := f.store.Write(ctx, func(q db.CoreConn) error {
		tu := db.NewTurn(id, f.convID, "web", status, "2026-01-01T00:00:01Z")
		tu.RunID = &f.runID
		if err := db.Insert(ctx, q, &tu); err != nil {
			return err
		}
		_, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: f.convID, TurnID: &id, Role: "user", Content: prompt, Source: source})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f grokFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f grokFixture) text(t *testing.T, query string, args ...any) string {
	t.Helper()
	var s string
	ok, err := f.readOne(query, args, &s)
	if err != nil || !ok {
		t.Fatalf("query %q: ok=%v err=%v", query, ok, err)
	}
	return s
}

func (f grokFixture) readOne(query string, args []any, dest ...any) (bool, error) {
	var ok bool
	err := f.store.Read(func(q db.CoreConn) error {
		var err error
		ok, err = queryOne(context.Background(), q, query, args, dest...)
		return err
	})
	return ok, err
}

func (f grokFixture) sync(t *testing.T, sid string, ex ...Exchange) Synced {
	t.Helper()
	run, bot, ok, err := f.env.loadRun(context.Background(), f.runID)
	if err != nil || !ok {
		t.Fatalf("load run: %v %v", ok, err)
	}
	got, err := f.env.syncExchanges(context.Background(), bot, run, "local", sid, ex, false)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func reply(s string) *string { return &s }

func TestHooklessGrokRecordsExchangeAsExternalTurnWithReply(t *testing.T) {
	f := newGrokFixture(t, nil)
	got := f.sync(t, "sid-1", Exchange{Prompt: "問一", PromptIndex: u64p(0), Reply: reply("答一"), Closed: true})
	if got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM turns WHERE origin = 'external' AND native_turn_id = 'p0' AND native_session_id = 'sid-1'`); n != 1 {
		t.Fatalf("external turn bound to p0: %d", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE role = 'assistant' AND content = '答一' AND source = 'transcript'`); n != 1 {
		t.Fatalf("reply message: %d", n)
	}
	if len(f.sink.msgs) != 2 || len(f.sink.turns) != 1 {
		t.Fatalf("emits: msgs=%v turns=%v", f.sink.msgs, f.sink.turns)
	}
}

func TestInFlightTurnIsBoundAndCompletedByItsReply(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.turn(t, "t1", "in_flight", "問二", "web")
	got := f.sync(t, "sid-1", Exchange{Prompt: "問二", PromptIndex: u64p(1), Reply: reply("答二"), Closed: true})
	if got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	if s := f.text(t, `SELECT status FROM turns WHERE id = 't1'`); s != "completed" {
		t.Fatalf("status %q", s)
	}
	if s := f.text(t, `SELECT native_turn_id FROM turns WHERE id = 't1'`); s != "p1" {
		t.Fatalf("native id %q", s)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE turn_id = 't1' AND role = 'assistant' AND content = '答二'`); n != 1 {
		t.Fatalf("reply on the same turn: %d", n)
	}
}

func TestScrapedFallbackReplyAndTruncatedPromptAreReplacedByTheTranscript(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.turn(t, "t2", "completed_fallback", "請幫我把這個功能完整實作", "terminal_fallback")
	err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := messages.InsertTx(context.Background(), q, messages.NewMessage{ConversationID: f.convID, TurnID: strp("t2"), Role: "assistant", Content: "畫面抓的", Source: "terminal_fallback"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got := f.sync(t, "sid-1", Exchange{Prompt: "請幫我把這個功能完整實作並且補上測試", PromptIndex: u64p(2), Reply: reply("真正的答"), Closed: true})
	if got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	if s := f.text(t, `SELECT status FROM turns WHERE id = 't2'`); s != "completed" {
		t.Fatalf("status %q", s)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE turn_id = 't2' AND role = 'user' AND content = '請幫我把這個功能完整實作並且補上測試' AND source = 'transcript'`); n != 1 {
		t.Fatalf("prompt replaced with the full text: %d", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE turn_id = 't2' AND role = 'assistant' AND content = '真正的答' AND source = 'transcript'`); n != 1 {
		t.Fatalf("assistant replaced: %d", n)
	}
}

func TestTheSamePromptIsNotRecordedTwice(t *testing.T) {
	f := newGrokFixture(t, nil)
	ex := Exchange{Prompt: "問四", PromptIndex: u64p(3), Reply: reply("答四"), Closed: true}
	if got := f.sync(t, "sid-1", ex); got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	if got := f.sync(t, "sid-1", ex); got.Imported != 0 {
		t.Fatalf("second read must not record again: %+v", got)
	}
}

func TestAPromptAnotherAgentSentIsRecordedAsRelayedUser(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.env.Relay.Announce("local", "bot-other", f.runID, "請你做這件事", strp("t-other"))
	got := f.sync(t, "sid-1", Exchange{Prompt: "請你做這件事", PromptIndex: u64p(4), Reply: reply("好"), Closed: true})
	if got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	if s := f.text(t, `SELECT relay_from FROM messages WHERE role = 'user' AND content = '請你做這件事'`); s != "bot-other" {
		t.Fatalf("relay_from %q", s)
	}
}

func TestPendingExchangeAtTheEndIsReportedNotRecorded(t *testing.T) {
	f := newGrokFixture(t, nil)
	got := f.sync(t, "sid-1", Exchange{Prompt: "還在跑", PromptIndex: u64p(5)})
	if got.Imported != 0 || got.Pending == nil || *got.Pending != "還在跑" {
		t.Fatalf("%+v", got)
	}
}

func TestSyncGrokReadsTheBoundSessionFromTheLocalHome(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "sessions", "%2Fw", "sid-9"), 0o755); err != nil {
		t.Fatal(err)
	}
	history := oneHistoryExchange("本機問", "本機答")
	if err := os.WriteFile(filepath.Join(home, "sessions", "%2Fw", "sid-9", "chat_history.jsonl"), []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "active_sessions.json"), []byte(`[{"session_id":"sid-9","pid":1,"cwd":"/w"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), `UPDATE runs SET pane_id = 'pane-1' WHERE id = ?`, f.runID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	site := Site{Host: "local", Files: localfs.New(), Exec: fakeExec{}}
	f.host.site = site
	f.host.home = home
	got, err := f.env.Sync(context.Background(), f.runID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Unavailable || got.Imported != 1 || f.sink.resumes != 1 {
		t.Fatalf("%+v resumes=%d", got, f.sink.resumes)
	}
	if s := f.text(t, `SELECT native_session_id FROM runs WHERE id = ?`, f.runID); s != "sid-9" {
		t.Fatalf("bound session %q", s)
	}
}

func oneHistoryExchange(prompt, reply string) string {
	return `{"type":"user","content":[{"type":"text","text":"<user_query>\n` + prompt + `\n</user_query>"}],"prompt_index":0}` + "\n" +
		`{"type":"assistant","content":"` + reply + `"}` + "\n"
}

var _ ports.Clock = (*portstest.FakeClock)(nil)
