package live

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const relayText = "請再打一次臺產，看 errorCode 的值是多少"

const relaySeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, fast) VALUES ('b','p','bot-b','claude','h1','t','user',0);
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, fast) VALUES ('s','p','bot-s','claude','h2','t','user',0);
INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb','b','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('cs','s','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','sess','t');
`

func claudeComposer(text string) string {
	rule := strings.Repeat("─", 40)
	return rule + "\n❯ " + text + "\n" + rule + "\n  hunta | agents-manager | 5h:78%\n"
}

type relayHooks struct {
	tui    *scriptedTUI
	gone   bool
	mu     sync.Mutex
	events []string
}

func (h *relayHooks) record(e string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, e)
}

func (h *relayHooks) LockBot(context.Context, string) func() { return func() {} }

func (h *relayHooks) EmitMessageAdded(context.Context, string, db.Message) { h.record("emit") }

func (h *relayHooks) TurnChanged(context.Context, string) { h.record("turn") }

func (h *relayHooks) ArmProgress(context.Context, string, string, string) { h.record("progress") }

func (h *relayHooks) MarkRunExited(context.Context, string, string) { h.record("exited") }

func (h *relayHooks) SweepDeadPanes(context.Context) { h.record("sweep") }

func (h *relayHooks) PaneGone(context.Context, db.Run) bool { return h.gone }

func (h *relayHooks) ScreensFor(context.Context, db.Run) (Screens, string, bool) {
	return h.tui, "pane", true
}

func (h *relayHooks) DismissCompletion(context.Context, Screens, string, string, string, string) (bool, error) {
	return true, nil
}

func (h *relayHooks) SessionForHost(context.Context, string) (string, bool) { return "sess", true }

func (h *relayHooks) IsSlashCommand(string) bool { return false }

func newRelayFixture(t *testing.T, screens ...string) (*Relay, *db.CoreStore, *relayHooks) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, relaySeed)
	steps := make([]readStep, 0, len(screens))
	for _, s := range screens {
		steps = append(steps, readStep{text: s})
	}
	h := &relayHooks{tui: &scriptedTUI{reads: map[string][]readStep{"pane": steps}}}
	return NewRelay(store, h, appstate.NewBackground()), store, h
}

func relayExec(t *testing.T, store *db.CoreStore, query string, args ...any) {
	t.Helper()
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func relayScalar(t *testing.T, store *db.CoreStore, query string, args ...any) string {
	t.Helper()
	var out string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&out)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func openRelayTurn(t *testing.T, r *Relay, store *db.CoreStore, from, text string) string {
	t.Helper()
	run, err := fetchRun(context.Background(), store, "r")
	if err != nil || run == nil {
		t.Fatal(err)
	}
	turn, err := r.tryOpenTurn(context.Background(), *run, from, "", text)
	if err != nil || turn == "" {
		t.Fatalf("open turn: turn=%q err=%v", turn, err)
	}
	return turn
}

func TestTheSenderTurnIsTheOneRunningWhenItSent(t *testing.T) {
	r, store, _ := newRelayFixture(t)
	relayExec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, completed_at) VALUES ('turn-old','cs','web','completed','ok','2026-10-09T10:00:00.000Z','2026-10-09T10:05:00.000Z')")
	relayExec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('turn-open','cs','web','in_flight','ok','2026-10-09T10:10:00.000Z')")
	ctx := context.Background()
	if got, ok, _ := r.SenderTurnAt(ctx, "s", "2026-10-09T10:02:00.000Z"); !ok || got != "turn-old" {
		t.Fatalf("at 10:02 got %q", got)
	}
	if got, ok, _ := r.SenderTurnAt(ctx, "s", "2026-10-09T10:20:00.000Z"); !ok || got != "turn-open" {
		t.Fatalf("at 10:20 got %q", got)
	}
	if _, ok, _ := r.SenderTurnAt(ctx, "s", "2026-10-09T10:07:00.000Z"); ok {
		t.Fatal("between two turns there is no running turn")
	}
}

func TestAQueuedTurnIsNeverTheSendersRunningTurn(t *testing.T) {
	r, store, _ := newRelayFixture(t)
	ctx := context.Background()
	relayExec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('turn-running','cs','web','in_flight','ok','2026-10-09T10:00:00.000Z')")
	relayExec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('turn-queued','cs','web','queued','ok','2026-10-09T10:02:00.000Z')")
	if got, _, _ := r.SenderTurnAt(ctx, "s", "2026-10-09T10:04:00.000Z"); got != "turn-running" {
		t.Fatalf("queued turn is not running yet: got %q", got)
	}
	relayExec(t, store, "UPDATE turns SET status = 'completed', completed_at = '2026-10-09T10:05:00.000Z' WHERE id = 'turn-running'")
	relayExec(t, store, "UPDATE turns SET status = 'in_flight', delivered_at = '2026-10-09T10:05:01.000Z' WHERE id = 'turn-queued'")
	if got, _, _ := r.SenderTurnAt(ctx, "s", "2026-10-09T10:04:00.000Z"); got != "turn-running" {
		t.Fatalf("at report time the running turn was turn-running: got %q", got)
	}
	if got, _, _ := r.SenderTurnAt(ctx, "s", "2026-10-09T10:06:00.000Z"); got != "turn-queued" {
		t.Fatalf("later the delivered one: got %q", got)
	}
}

func TestAnAnnounceOpensAnInFlightTurnMarkedWithItsSender(t *testing.T) {
	r, store, _ := newRelayFixture(t)
	ctx := context.Background()
	turn := openRelayTurn(t, r, store, "s", relayText)
	if status := relayScalar(t, store, "SELECT status FROM turns WHERE id=?", turn); status != "in_flight" {
		t.Fatalf("status = %s", status)
	}
	if got := relayScalar(t, store, "SELECT content || '|' || relay_from FROM messages WHERE turn_id=? AND role='user'", turn); got != relayText+"|s" {
		t.Fatalf("message = %q", got)
	}
	run, _ := fetchRun(ctx, store, "r")
	if second, err := r.tryOpenTurn(ctx, *run, "s", "", "第二句"); err != nil || second != "" {
		t.Fatalf("a turn is already in flight: second=%q err=%v", second, err)
	}
	if got, _ := r.Resolve(ctx, "s", "r"); got == nil || got.ID != "r" {
		t.Fatal("the run id resolves")
	}
	if got, _ := r.Resolve(ctx, "s", "pane"); got != nil {
		t.Fatal("a pane address is not the run identity")
	}
	if got, _ := r.Resolve(ctx, "s", "沒有這個人"); got != nil {
		t.Fatal("an unknown name resolves to nothing")
	}
}

func TestResolveIgnoresATargetWhoseProjectWasHandedOff(t *testing.T) {
	r, store, _ := newRelayFixture(t)
	ctx := context.Background()
	relayExec(t, store, "UPDATE projects SET handed_off_to = 'elsewhere' WHERE id = 'p'")
	if got, _ := r.Resolve(ctx, "s", "r"); got != nil {
		t.Fatal("a handed-off project belongs to another daemon")
	}
	handed, err := r.HandedOffTarget(ctx, "s", "r")
	if err != nil || !handed {
		t.Fatalf("handed off target is recognised for the log: handed=%v err=%v", handed, err)
	}
}

func relayWatchFor(run string, turn string, started time.Time) *Watch {
	return &Watch{RunID: run, BotID: "b", Text: relayText, TurnID: turn, Started: started, MayFail: true}
}

func TestAnOpenExternalTurnRearmsItsComposerWatchAfterRestart(t *testing.T) {
	r, store, h := newRelayFixture(t, claudeComposer(relayText))
	ctx := context.Background()
	turn := openRelayTurn(t, r, store, "s", relayText)
	watches, err := r.restoreOpenWatches(ctx, "local")
	if err != nil || len(watches) != 1 {
		t.Fatalf("startup must reconstruct the open external turn from SQLite: %d err=%v", len(watches), err)
	}
	w := &watches[0]
	if w.TurnID != turn {
		t.Fatalf("turn = %s", w.TurnID)
	}
	t0 := time.Now()
	if got := r.Step(ctx, w, t0); got != StepWaiting {
		t.Fatalf("first observe the restored composer: %v", got)
	}
	if got := r.Step(ctx, w, t0.Add(NudgeAfter)); got != StepNudged {
		t.Fatalf("a prompt left in the composer must still receive Enter: %v", got)
	}
	if keys := h.tui.keys(); len(keys) != 1 || keys[0] != "key Enter" {
		t.Fatalf("keys = %v", keys)
	}
}

func TestARestoredWatchForAnOldTurnNeverFailsItAsUndelivered(t *testing.T) {
	r, store, h := newRelayFixture(t, claudeComposer(""))
	ctx := context.Background()
	turn := openRelayTurn(t, r, store, "s", relayText)
	relayExec(t, store, "UPDATE turns SET created_at = ? WHERE id = ?", time.Now().Add(-600*time.Second).UTC().Format(time.RFC3339Nano), turn)
	watches, err := r.restoreOpenWatches(ctx, "local")
	if err != nil || len(watches) != 1 {
		t.Fatalf("still restored: %d err=%v", len(watches), err)
	}
	w := &watches[0]
	if got := r.Step(ctx, w, time.Now().Add(GiveUpAfter+time.Second)); got != StepDone {
		t.Fatalf("期限到了只收工: %v", got)
	}
	if status := relayScalar(t, store, "SELECT status FROM turns WHERE id=?", turn); status != "in_flight" {
		t.Fatalf("不判沒送達：留給 hook／stuck_turns 收: %s", status)
	}
	if notes := relayScalar(t, store, "SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system'", turn); notes != "0" {
		t.Fatalf("system notes = %s", notes)
	}
	if len(h.tui.keys()) != 0 {
		t.Fatalf("no Enter for an old turn past its deadline: %v", h.tui.keys())
	}
}

func TestARestoredWatchForAFreshTurnKeepsItsOriginalDeadline(t *testing.T) {
	r, store, _ := newRelayFixture(t, claudeComposer(""))
	ctx := context.Background()
	turn := openRelayTurn(t, r, store, "s", relayText)
	relayExec(t, store, "UPDATE turns SET created_at = ? WHERE id = ?", time.Now().Add(-60*time.Second).UTC().Format(time.RFC3339Nano), turn)
	watches, err := r.restoreOpenWatches(ctx, "local")
	if err != nil || len(watches) != 1 {
		t.Fatalf("restore: %d err=%v", len(watches), err)
	}
	w := &watches[0]
	t0 := time.Now()
	if got := r.Step(ctx, w, t0.Add(15*time.Second)); got != StepWaiting {
		t.Fatalf("60+15 秒：還沒到 90: %v", got)
	}
	if got := r.Step(ctx, w, t0.Add(40*time.Second)); got != StepGaveUp {
		t.Fatalf("60+40 秒：照原本的期限判沒送達: %v", got)
	}
	if status := relayScalar(t, store, "SELECT status FROM turns WHERE id=?", turn); status != "failed" {
		t.Fatalf("status = %s", status)
	}
}

func TestRearmingAHostTwiceDoesNotDoubleWatchATurn(t *testing.T) {
	r, store, _ := newRelayFixture(t, claudeComposer(""))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	openRelayTurn(t, r, store, "s", relayText)
	r.RearmHost(ctx, "local")
	r.RearmHost(ctx, "local")
	if n := r.registryLen(); n != 1 {
		t.Fatalf("同一筆回合只盯一條: %d", n)
	}
	stop()
	waitRegistryEmpty(t, r)
	r.RearmHost(ctx, "local")
	if n := r.registryLen(); n != 0 {
		t.Fatalf("a cancelled context does not keep a watch: %d", n)
	}
}

func (r *Relay) registryLen() int {
	r.registry.mu.Lock()
	defer r.registry.mu.Unlock()
	return len(r.registry.open)
}

func waitRegistryEmpty(t *testing.T, r *Relay) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for r.registryLen() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("watchers leave promptly at shutdown")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAWorkingAgentIsNeverNudged(t *testing.T) {
	r, store, h := newRelayFixture(t, claudeComposer(relayText))
	ctx := context.Background()
	relayExec(t, store, "UPDATE runs SET agent_status = 'working' WHERE id = 'r'")
	w := relayWatchFor("r", "", time.Now())
	if got := r.Step(ctx, w, time.Now().Add(time.Hour)); got != StepDone {
		t.Fatalf("a working agent ends the watch: %v", got)
	}
	if len(h.tui.keys()) != 0 {
		t.Fatalf("no Enter to a working agent: %v", h.tui.keys())
	}
}

func TestWhatTheUserTypedIsNeverSubmitted(t *testing.T) {
	r, _, h := newRelayFixture(t, claudeComposer("別的草稿"))
	ctx := context.Background()
	w := relayWatchFor("r", "", time.Now())
	t0 := time.Now()
	for _, at := range []time.Duration{0, NudgeAfter, 2 * NudgeAfter} {
		if got := r.Step(ctx, w, t0.Add(at)); got == StepNudged {
			t.Fatalf("the user's own draft is never submitted at %s", at)
		}
	}
	if len(h.tui.keys()) != 0 {
		t.Fatalf("keys = %v", h.tui.keys())
	}
}

func TestAnUndeliveredPromptFailsItsTurnAndAClosedTurnEndsTheWatch(t *testing.T) {
	r, store, _ := newRelayFixture(t, claudeComposer(""))
	ctx := context.Background()
	turn := openRelayTurn(t, r, store, "s", relayText)
	w := &Watch{RunID: "r", BotID: "b", Text: relayText, TurnID: turn, Started: time.Now().Add(-100 * time.Second), MayFail: true}
	if got := r.Step(ctx, w, time.Now()); got != StepGaveUp {
		t.Fatalf("an undelivered prompt gives up: %v", got)
	}
	if status := relayScalar(t, store, "SELECT status FROM turns WHERE id=?", turn); status != "failed" {
		t.Fatalf("status = %s", status)
	}
	if notes := relayScalar(t, store, "SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system'", turn); notes != "1" {
		t.Fatalf("system notes = %s", notes)
	}
	closed := &Watch{RunID: "r", BotID: "b", Text: relayText, TurnID: "gone-turn", Started: time.Now(), MayFail: true}
	if got := r.Step(ctx, closed, time.Now()); got != StepDone {
		t.Fatalf("a closed turn ends the watch: %v", got)
	}
}
