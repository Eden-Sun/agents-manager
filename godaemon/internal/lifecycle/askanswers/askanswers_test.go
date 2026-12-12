package askanswers

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const seed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO projects (id, path, label, host, created_at) VALUES ('r','/r','r','remote1','t');`

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func qs() []any {
	return []any{
		map[string]any{"question": "拋單怎麼處理？", "header": "拋單倉庫", "multiSelect": false, "options": []any{map[string]any{"label": "保留拋單"}, map[string]any{"label": "拿掉拋單"}}},
		map[string]any{"question": "go API 放哪？", "header": "go API", "multiSelect": false, "options": []any{map[string]any{"label": "stock-server"}}},
	}
}

func ask(id string) string {
	return mustJSON(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": id, "name": "AskUserQuestion", "input": map[string]any{"questions": qs()}}}}})
}

func answered(id, at string, answers map[string]any) string {
	return mustJSON(map[string]any{"type": "user", "timestamp": at,
		"message":       map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "Your questions have been answered: …"}}},
		"toolUseResult": map[string]any{"questions": qs(), "answers": answers, "annotations": map[string]any{}}})
}

type env struct {
	t       *testing.T
	store   *db.CoreStore
	raw     *sql.DB
	fs      *portstest.FakeLocalFS
	svc     *Service
	allowed map[string]bool
	epoch   *int64
}

func setup(t *testing.T) *env {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	e := &env{t: t, store: store, raw: raw, fs: portstest.NewFakeLocalFS(nil), allowed: map[string]bool{}}
	e.svc = New(Deps{
		Store: store, Sink: portstest.NewFakeEventSink(nil), Clock: portstest.NewFakeClock(1_800_000_000_000), FS: e.fs,
		LocalTranscriptAllowed: func(_ context.Context, _ db.Bot, path string) bool { return e.allowed[path] },
		HostEpoch: func(context.Context, db.Bot) (int64, bool) {
			if e.epoch == nil {
				return 0, false
			}
			return *e.epoch, true
		},
	})
	return e
}

func (e *env) exec(sqlText string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sqlText, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
}

func (e *env) ddl(sqlText string) {
	e.t.Helper()
	if _, err := e.raw.Exec(sqlText); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
}

func (e *env) count(sqlText string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), sqlText, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) bot(project, kind string) string {
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,?,?,?,?,'t')", id, project, "b-"+id, kind, "h-"+id)
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,'t')", "c-"+id, id)
	return id
}

func (e *env) run(bot string) string {
	id := db.NewULID()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','idle',?)", id, bot, db.Now())
	return id
}

func (e *env) turn(bot, run, status string) string {
	id := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,'web',?,'ok',?)", id, "c-"+bot, run, status, db.Now())
	return id
}

func (e *env) answers(bot, marker string) int {
	return e.count("SELECT COUNT(*) FROM messages WHERE conversation_id=? AND content LIKE ?", "c-"+bot, "%"+marker+"%")
}

func stop(bot string, payload map[string]any) hookrecv.HookBody {
	payload["hook_event_name"] = "Stop"
	return hookrecv.HookBody{BotID: bot, Provider: "claude", Payload: payload}
}

func carried(answer string) []any {
	return []any{map[string]any{"id": "q-" + answer, "at": nil, "items": []any{map[string]any{"question": "q?", "answer": answer}}}}
}

func TestForeignTranscriptPathIsRejectedOnStop(t *testing.T) {
	e := setup(t)
	bot := e.bot("p", "claude")
	run := e.run(bot)
	turn := e.turn(bot, run, "completed")
	outside := "/tmp/scratch/foreign.jsonl"
	e.fs.Seed(outside, []byte(ask("foreign-tool-id")+"\n"+answered("foreign-tool-id", db.Now(), map[string]any{"拋單怎麼處理？": "FOREIGN-ANSWER-3187"})), 0o600)
	if err := e.svc.AfterTurnEnd(context.Background(), stop(bot, map[string]any{"transcript_path": outside}), &run, turn); err != nil {
		t.Fatal(err)
	}
	if n := e.answers(bot, "FOREIGN-ANSWER-3187"); n != 0 {
		t.Fatalf("a foreign JSONL's answers must not enter a local bot's conversation, got %d", n)
	}
	if e.count("SELECT COUNT(*) FROM turns WHERE id=?", turn) != 1 {
		t.Fatal("the turn must stay")
	}
}

func TestFallbackClosedTurnRecordsAnswersFromTheRunTranscript(t *testing.T) {
	e := setup(t)
	bot := e.bot("p", "claude")
	run := e.run(bot)
	turn := e.turn(bot, run, "completed_fallback")
	path := "/home/u/.claude/projects/p/t.jsonl"
	e.allowed[path] = true
	e.fs.Seed(path, []byte(ask("fallback-tool-id")+"\n"+answered("fallback-tool-id", db.Now(), map[string]any{"拋單怎麼處理？": "FALLBACK-ANSWER-2238"})), 0o600)
	e.exec("UPDATE runs SET transcript_path=? WHERE id=?", path, run)
	if err := e.svc.AfterFallback(context.Background(), bot, run, turn); err != nil {
		t.Fatal(err)
	}
	if n := e.answers(bot, "FALLBACK-ANSWER-2238"); n != 1 {
		t.Fatalf("a fallback close also records the answered questions, got %d", n)
	}
	if err := e.svc.AfterFallback(context.Background(), bot, run, turn); err != nil {
		t.Fatal(err)
	}
	if n := e.answers(bot, "FALLBACK-ANSWER-2238"); n != 1 {
		t.Fatalf("a repeat does not write again, got %d", n)
	}
}

func TestStaleStopDoesNotAttachCarriedAnswersToTheCurrentRun(t *testing.T) {
	e := setup(t)
	bot := e.bot("p", "claude")
	old := e.run(bot)
	e.exec("UPDATE runs SET state='stopped' WHERE id=?", old)
	current := e.run(bot)
	turn := e.turn(bot, current, "completed")
	body := stop(bot, map[string]any{"agm_asks": carried("STALE-RUN-ANSWER-1317")})
	body.RunID = &old
	for _, run := range []*string{&old, nil} {
		if err := e.svc.AfterTurnEnd(context.Background(), body, run, turn); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.answers(bot, "STALE-RUN-ANSWER-1317"); n != 0 {
		t.Fatalf("stale Stop answers must not be attached to the current run's turn, got %d", n)
	}
	if e.count("SELECT COUNT(*) FROM turns WHERE id=?", turn) != 1 {
		t.Fatal("the turn must stay")
	}
}

func TestCarriedAnswersLandOnceAndAFailedWriteIsReportedForRetry(t *testing.T) {
	e := setup(t)
	bot := e.bot("r", "claude")
	run := e.run(bot)
	turn := e.turn(bot, run, "completed")
	body := stop(bot, map[string]any{"agm_asks": carried("ANSWER-1319")})
	e.ddl(`CREATE TRIGGER fail_ask_answer BEFORE INSERT ON messages WHEN NEW.content LIKE '%ANSWER-1319%'
             BEGIN SELECT RAISE(ABORT, 'injected answer write failure'); END`)
	if err := e.svc.AfterTurnEnd(context.Background(), body, &run, turn); err == nil {
		t.Fatal("a failed answer write must be reported so the durable inbox retries")
	}
	e.ddl("DROP TRIGGER fail_ask_answer")
	for range 2 {
		if err := e.svc.AfterTurnEnd(context.Background(), body, &run, turn); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count("SELECT COUNT(*) FROM messages WHERE conversation_id=? AND turn_id=? AND content LIKE '%ANSWER-1319%'", "c-"+bot, turn); n != 1 {
		t.Fatalf("the retry records the answer once on the original turn, got %d", n)
	}
}

func TestOnlyALiveClaudeStopOnTheSameHostGenerationRecords(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cases := map[string]func(bot, run string) (hookrecv.HookBody, *string){
		"codex": func(bot, run string) (hookrecv.HookBody, *string) {
			b := stop(bot, map[string]any{"agm_asks": carried("NO-codex")})
			b.Provider = "codex"
			return b, &run
		},
		"prompt": func(bot, run string) (hookrecv.HookBody, *string) {
			b := stop(bot, map[string]any{"agm_asks": carried("NO-prompt")})
			b.Payload.(map[string]any)["hook_event_name"] = "UserPromptSubmit"
			return b, &run
		},
		"deleted": func(bot, run string) (hookrecv.HookBody, *string) {
			e.exec("UPDATE bots SET deleted_at='t' WHERE id=?", bot)
			return stop(bot, map[string]any{"agm_asks": carried("NO-deleted")}), &run
		},
		"moved": func(bot, run string) (hookrecv.HookBody, *string) {
			e.exec("UPDATE runs SET host_generation=3 WHERE id=?", run)
			seven := int64(7)
			e.epoch = &seven
			return stop(bot, map[string]any{"agm_asks": carried("NO-moved")}), &run
		},
	}
	for name, mk := range cases {
		e.epoch = nil
		bot := e.bot("p", "claude")
		run := e.run(bot)
		turn := e.turn(bot, run, "completed")
		body, r := mk(bot, run)
		if err := e.svc.AfterTurnEnd(ctx, body, r, turn); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := e.answers(bot, "NO-"+name); n != 0 {
			t.Errorf("%s must record nothing, got %d", name, n)
		}
	}
	bot := e.bot("p", "claude")
	run := e.run(bot)
	turn := e.turn(bot, run, "completed")
	e.exec("UPDATE runs SET host_generation=7 WHERE id=?", run)
	body := stop(bot, map[string]any{"agm_asks": carried("YES-same")})
	body.Payload.(map[string]any)["hook_event_name"] = "StopFailure"
	if err := e.svc.AfterTurnEnd(ctx, body, &run, turn); err != nil {
		t.Fatal(err)
	}
	if n := e.answers(bot, "YES-same"); n != 1 {
		t.Fatalf("a StopFailure on the same generation records, got %d", n)
	}
}

func TestTheSQLIsTakenVerbatimFromRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(raw)), " "), sqlHostGenOfRun) {
		t.Errorf("not in Rust: %s", sqlHostGenOfRun)
	}
}
