package turnerror_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const cutLine = "API Error: Connection lost mid-response."

type captureHost struct {
	store     *db.CoreStore
	screen    string
	unread    bool
	markErr   error
	panes     []string
	added     []db.Message
	changed   []ports.TurnID
	cleared   []ports.TurnID
	claudeHit []string
	agyHit    []string
	status    int
}

func (h *captureHost) ReadRunPaneRecentUnwrapped(_ context.Context, _ db.Run, pane string, lines int) (string, bool, error) {
	h.panes = append(h.panes, pane)
	if lines != 200 {
		return "", false, errors.New("capture reads the last 200 lines")
	}
	return h.screen, !h.unread, nil
}

func (h *captureHost) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return poller.TurnEchoTexts(ctx, h.store, turn)
}

func (h *captureHost) CodexPartialReply(screen string, sent []string) (string, bool) {
	return poller.CodexPartialReply(claude.Parser{}, screen, sent)
}

func (h *captureHost) MarkClaudeLimitHit(_ context.Context, _ db.Bot, line string) error {
	h.claudeHit = append(h.claudeHit, line)
	return h.markErr
}

func (h *captureHost) MarkAgyLimitHit(_ context.Context, _ db.Bot, line string) error {
	h.agyHit = append(h.agyHit, line)
	return h.markErr
}

func (h *captureHost) ClearAgyBusyForFailedTurn(_ context.Context, t ports.TurnID) error {
	h.cleared = append(h.cleared, t)
	return nil
}

func (h *captureHost) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.added = append(h.added, m)
}

func (h *captureHost) TurnChanged(_ context.Context, t ports.TurnID) error {
	h.changed = append(h.changed, t)
	return nil
}

func (h *captureHost) EmitBotStatus(context.Context, ports.BotID) { h.status++ }

type world struct {
	t     *testing.T
	store *db.CoreStore
	raw   *sql.DB
	host  *captureHost
}

func newWorld(t *testing.T, kind, screen, turns string) world {
	t.Helper()
	store, path := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','cut','`+kind+`','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r1','b1','running','idle','pane-b1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
`+turns)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return world{t: t, store: store, raw: raw, host: &captureHost{store: store, screen: screen}}
}

const inFlight = `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','c1','r1','web','in_flight','ok','2026-10-01T00:00:00.000Z');`

func (w world) capture(run string) (bool, error) {
	return turnerror.Capture(context.Background(), w.store, w.host, "b1", run)
}

func (w world) one(query string, args ...any) string {
	w.t.Helper()
	var s sql.NullString
	if err := w.raw.QueryRow(query, args...).Scan(&s); err != nil {
		w.t.Fatal(err)
	}
	return s.String
}

func (w world) exec(query string) {
	w.t.Helper()
	if _, err := w.raw.Exec(query); err != nil {
		w.t.Fatal(err)
	}
}

func (w world) rows(query string) [][]string {
	w.t.Helper()
	rows, err := w.raw.Query(query)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out [][]string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			w.t.Fatal(err)
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			row[i] = v.String
		}
		out = append(out, row)
	}
	return out
}

func TestTheLastTurnOfARunIsTheOneWrittenLastWhenTwoShareAMillisecond(t *testing.T) {
	w := newWorld(t, "claude", "⏺ "+cutLine+"\n", `
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t-zzz-first','c1','r1','web','completed','ok','2026-10-01T00:00:00.000Z');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t-aaa-second','c1','r1','web','completed','ok','2026-10-01T00:00:00.000Z');
`)
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := w.one("SELECT turn_id FROM messages WHERE role='system'"); got != "t-aaa-second" {
		t.Fatalf("the note lands on %q", got)
	}
	if len(w.host.changed) != 0 || w.one("SELECT status FROM turns WHERE id='t-aaa-second'") != "completed" {
		t.Fatal("a completed turn is not failed again", w.host.changed)
	}
}

func TestAnAPIErrorThatCannotBeRecordedIsCapturedAgainNextTime(t *testing.T) {
	w := newWorld(t, "claude", "❯ 幫我改\n⏺ API Error: Connection lost mid-response.\n✻ done\n❯\n", inFlight)
	w.exec(`CREATE TRIGGER refuse_note BEFORE INSERT ON messages WHEN NEW.role='system'
             BEGIN SELECT RAISE(ABORT, 'injected: cannot write the error note'); END`)
	if ok, err := w.capture("r1"); err == nil || ok {
		t.Fatal("a refused note is an error", ok, err)
	}
	if w.one("SELECT status FROM turns WHERE id='t1'") != "in_flight" || w.one("SELECT turn_error FROM runs WHERE id='r1'") != "" {
		t.Fatal("the mark, the note and the turn move together")
	}
	if len(w.host.added) != 0 || len(w.host.changed) != 0 || w.host.status != 0 {
		t.Fatal("nothing is announced when nothing was written", w.host.added, w.host.changed, w.host.status)
	}
	w.exec("DROP TRIGGER refuse_note")
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if w.one("SELECT status FROM turns WHERE id='t1'") != "failed" {
		t.Fatal("captured on the next try")
	}
	if w.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='system'") != "1" {
		t.Fatal("exactly one note")
	}
	if got := w.one("SELECT turn_error FROM runs WHERE id='r1'"); got != cutLine {
		t.Fatalf("turn_error = %q", got)
	}
	if !reflect.DeepEqual(w.host.changed, []ports.TurnID{"t1"}) || w.host.status != 1 || len(w.host.added) != 1 {
		t.Fatal(w.host.changed, w.host.status, w.host.added)
	}
}

func TestCodexModelAtCapacityFailsTheTurnWithAPlainReason(t *testing.T) {
	w := newWorld(t, "codex", "› skill repo 先pull\n■ Selected model is at capacity. Please try a different model.\n\n›\n  gpt-6.1-sol medium · ~/project/agents-manager · 5h 82% left\n", inFlight)
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	reason := "模型目前滿載，請換模型或稍後再試（Selected model is at capacity. Please try a different model.）"
	if w.one("SELECT status FROM turns WHERE id='t1'") != "failed" {
		t.Fatal("failed")
	}
	if got := w.rows("SELECT content FROM messages WHERE turn_id='t1' AND role='system'"); !reflect.DeepEqual(got, [][]string{{reason}}) {
		t.Fatal(got)
	}
	if got := w.one("SELECT turn_error FROM runs WHERE id='r1'"); got != reason {
		t.Fatal(got)
	}
	if len(w.host.claudeHit)+len(w.host.agyHit) != 0 {
		t.Fatal("model at capacity is not a quota hit")
	}
}

func TestAnAgyAPIErrorThatFailsTheTurnReleasesItsBusyStatusline(t *testing.T) {
	w := newWorld(t, "agy", "› skill repo 先pull\n■ Selected model is at capacity. Please try a different model.\n────────────────────\n>\n────────────────────\n? for shortcuts   Gemini 4 Carbon · low\n", inFlight)
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if w.one("SELECT status FROM turns WHERE id='t1'") != "failed" {
		t.Fatal("failed")
	}
	if !reflect.DeepEqual(w.host.cleared, []ports.TurnID{"t1"}) {
		t.Fatal("the failed turn's busy statusLine is released", w.host.cleared)
	}
}

func TestAFailedCodexTurnKeepsItsStreamedReplyAsIncomplete(t *testing.T) {
	w := newWorld(t, "codex", "› 跑一下測試\n\n• 已找到失敗位置。\n• API Error: Connection lost mid-response.\n",
		`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, prompt_text) VALUES ('t1','c1','r1','web','in_flight','ok','2026-10-01T00:00:00.000Z','跑一下測試');`)
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if w.one("SELECT status FROM turns WHERE id='t1'") != "failed" {
		t.Fatal("failed")
	}
	want := [][]string{
		{"assistant", "已找到失敗位置。", "1", "terminal_fallback"},
		{"system", cutLine, "1", "system"},
	}
	if got := w.rows("SELECT role, content, incomplete, source FROM messages WHERE turn_id='t1' ORDER BY rowid"); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if w.one("SELECT COUNT(*) FROM messages WHERE terminal_snapshot IS NULL OR terminal_snapshot = ''") != "0" {
		t.Fatal("both messages keep the screen they came from")
	}
	if len(w.host.added) != 2 {
		t.Fatal(w.host.added)
	}
}

func TestAPartialReplyIsNotAddedWhenTheTurnAlreadyHasAnAnswer(t *testing.T) {
	w := newWorld(t, "codex", "› 跑一下測試\n\n• 已找到失敗位置。\n• API Error: Connection lost mid-response.\n",
		`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, prompt_text) VALUES ('t1','c1','r1','web','in_flight','ok','2026-10-01T00:00:00.000Z','跑一下測試');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES ('m0','c1','t1','assistant','早就回了','hook',0,'t');`)
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := w.rows("SELECT role, content FROM messages WHERE turn_id='t1' ORDER BY rowid"); !reflect.DeepEqual(got, [][]string{{"assistant", "早就回了"}, {"system", cutLine}}) {
		t.Fatal(got)
	}
}

func TestOnlyACodexScreenIsMinedForAPartialReply(t *testing.T) {
	w := newWorld(t, "claude", "› 跑一下測試\n\n• 已找到失敗位置。\n• API Error: Connection lost mid-response.\n",
		`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, prompt_text) VALUES ('t1','c1','r1','web','in_flight','ok','2026-10-01T00:00:00.000Z','跑一下測試');`)
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := w.one("SELECT COUNT(*) FROM messages WHERE role='assistant'"); got != "0" {
		t.Fatal("only a codex screen is mined for a partial reply", got)
	}
}

func TestNothingIsCapturedWhenItIsNotThisRunsFreshScreenError(t *testing.T) {
	cases := []struct {
		name  string
		run   string
		setup func(w world)
	}{
		{"another run", "r0", nil},
		{"run not running", "r1", func(w world) { w.exec("UPDATE runs SET state='exited' WHERE id='r1'") }},
		{"no pane", "r1", func(w world) { w.exec("UPDATE runs SET pane_id=NULL WHERE id='r1'") }},
		{"unreadable screen", "r1", func(w world) { w.host.unread = true }},
		{"no error line", "r1", func(w world) { w.host.screen = "❯ 幫我改\n⏺ 好了\n❯\n" }},
		{"already recorded", "r1", func(w world) { w.exec("UPDATE runs SET turn_error='" + cutLine + "' WHERE id='r1'") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, "claude", "⏺ "+cutLine+"\n", inFlight)
			if c.setup != nil {
				c.setup(w)
			}
			if ok, err := w.capture(c.run); err != nil || ok {
				t.Fatal(ok, err)
			}
			if w.one("SELECT COUNT(*) FROM messages") != "0" || w.one("SELECT status FROM turns WHERE id='t1'") != "in_flight" {
				t.Fatal("nothing written")
			}
			if len(w.host.added)+len(w.host.changed)+w.host.status != 0 {
				t.Fatal("nothing announced", w.host.added, w.host.changed, w.host.status)
			}
		})
	}
}

func TestTheScreenIsReadFromTheRunsOwnPane(t *testing.T) {
	w := newWorld(t, "claude", "⏺ "+cutLine+"\n", inFlight)
	if _, err := w.capture("r1"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w.host.panes, []string{"pane-b1"}) {
		t.Fatal(w.host.panes)
	}
}

func TestAQuotaLineMarksTheLimitOfItsOwnKind(t *testing.T) {
	const limit = "You've hit your session limit · resets 5pm"
	for _, kind := range []string{"claude", "agy", "codex"} {
		t.Run(kind, func(t *testing.T) {
			w := newWorld(t, kind, "⏺ "+limit+"\n", inFlight)
			if ok, err := w.capture("r1"); err != nil || !ok {
				t.Fatal(ok, err)
			}
			got := map[string]int{"claude": len(w.host.claudeHit), "agy": len(w.host.agyHit)}
			want := map[string]int{"claude": 0, "agy": 0}
			if kind != "codex" {
				want[kind] = 1
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatal(got)
			}
			if !strings.Contains(w.one("SELECT turn_error FROM runs WHERE id='r1'"), "session limit") {
				t.Fatal("the quota line is still recorded")
			}
		})
	}
}

func TestAFailedLimitMarkIsReportedAfterTheErrorIsRecorded(t *testing.T) {
	w := newWorld(t, "claude", "⏺ You've hit your session limit · resets 5pm\n", inFlight)
	w.host.markErr = errors.New("quota store down")
	ok, err := w.capture("r1")
	if ok || err == nil || err.Error() != "quota store down" {
		t.Fatal(ok, err)
	}
	if w.one("SELECT status FROM turns WHERE id='t1'") != "failed" || w.host.status != 1 {
		t.Fatal("the turn is still closed and announced; only the limit mark is owed")
	}
}

func TestACaptureForABotWithoutAConversationCreatesOne(t *testing.T) {
	w := newWorld(t, "claude", "⏺ "+cutLine+"\n", "DELETE FROM conversations;")
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	conv := w.one("SELECT id FROM conversations WHERE bot_id='b1'")
	if conv == "" || w.one("SELECT conversation_id FROM messages WHERE role='system'") != conv {
		t.Fatal("the note goes into the bot's new conversation", conv)
	}
}

func TestAnErrorBelongsToTheTurnInFlightEvenWhenANewerOneAlreadyRan(t *testing.T) {
	w := newWorld(t, "claude", "⏺ "+cutLine+"\n", inFlight+`
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t-sent-now','c1','r1','web','completed','ok','2026-10-01T00:00:09.000Z');
`)
	if ok, err := w.capture("r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := w.one("SELECT turn_id FROM messages WHERE role='system'"); got != "t1" {
		t.Fatalf("the note lands on %q", got)
	}
}
