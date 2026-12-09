package transcript

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func loadFixture(t *testing.T, f grokFixture) (RunRow, BotRow) {
	t.Helper()
	run, bot, ok, err := f.env.loadRun(context.Background(), f.runID)
	if err != nil || !ok {
		t.Fatalf("load run: %v %v", ok, err)
	}
	return run, bot
}

func turnFixture(t *testing.T, f grokFixture, id string) TurnRow {
	t.Helper()
	var tr TurnRow
	err := f.store.Read(func(q db.CoreConn) error {
		var err error
		var ok bool
		tr, ok, err = TurnByID(context.Background(), q, id)
		if err == nil && !ok {
			t.Fatalf("turn %s missing", id)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestClaudeFirstReadTakesTheBaselineAndRecordsOnlyNewerExchanges(t *testing.T) {
	f := newGrokFixture(t, nil)
	ctx := context.Background()
	run, bot := loadFixture(t, f)
	bot.Kind = "claude"
	at := func(s string) *string { return &s }
	old := []Exchange{{Prompt: "舊的", Reply: reply("舊答"), Closed: true, At: at("2026-01-01T00:00:05Z")}}
	got, err := f.env.syncExchanges(ctx, bot, run, "local", "sid-c", old, true)
	if err != nil || got.Imported != 0 {
		t.Fatalf("first read imported %+v err=%v", got, err)
	}
	if s := f.text(t, `SELECT transcript_baseline_at FROM runs WHERE id = ?`, f.runID); s != "2026-01-01T00:00:05Z" {
		t.Fatalf("baseline %q", s)
	}
	run, _ = loadFixture(t, f)
	next := []Exchange{
		{Prompt: "更舊", Reply: reply("答"), Closed: true, At: at("2026-01-01T00:00:03Z")},
		{Prompt: "新的", Reply: reply("新答"), Closed: true, At: at("2026-01-01T00:00:09Z")},
	}
	got, err = f.env.syncExchanges(ctx, bot, run, "local", "sid-c", next, true)
	if err != nil || got.Imported != 1 {
		t.Fatalf("second read imported %+v err=%v", got, err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE content = '新答' AND role = 'assistant'`); n != 1 {
		t.Fatalf("newer exchange not recorded: %d", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE content = '答' AND role = 'assistant'`); n != 0 {
		t.Fatalf("exchange at or before the baseline was recorded: %d", n)
	}
}

func TestAgyLoadBindsTheKnownConversationAndRecordsItsTurns(t *testing.T) {
	f := newGrokFixture(t, nil)
	ctx := context.Background()
	home := t.TempDir()
	conv := "conv-1"
	p := AgyTranscriptPath(home, conv)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, agyUser(0, "代理問一")+"\n"+agyStep(1, "PLANNER_RESPONSE", "DONE", "代理答一")+"\n"+agyUser(2, "代理問二")+"\n")
	if err := f.store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, `UPDATE bots SET kind = 'agy' WHERE id = ?`, f.botID); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `UPDATE runs SET native_session_id = ? WHERE id = ?`, conv, f.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.host.site = Site{Host: "local", Files: localfs.New(), Exec: fakeExec{}}
	f.host.home = home
	got, err := f.env.Sync(ctx, f.runID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Unavailable || got.Imported != 1 || got.Pending == nil || *got.Pending != "代理問二" {
		t.Fatalf("%+v", got)
	}
	if f.host.status != 1 || f.sink.resumes != 1 {
		t.Fatalf("status=%d resumes=%d", f.host.status, f.sink.resumes)
	}
	if s := f.text(t, `SELECT transcript_path FROM runs WHERE id = ?`, f.runID); s != p {
		t.Fatalf("bound path %q", s)
	}
}

func TestSettleKeepsTurnInFlightWhilePendingEchoIsOnScreen(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.turn(t, "tx", "in_flight", "問七", "web")
	run, _ := loadFixture(t, f)
	turn := turnFixture(t, f, "tx")
	f.host.echo = []string{"問七"}
	answer, known := f.env.settle(context.Background(), run, turn, strp("問七"))
	if answer || !known {
		t.Fatalf("settle = (%v, %v)", answer, known)
	}
}

func TestSettleFallsBackWhenNothingWasSentAndNothingIsPending(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.turn(t, "tx", "in_flight", "問八", "web")
	run, _ := loadFixture(t, f)
	turn := turnFixture(t, f, "tx")
	answer, known := f.env.settle(context.Background(), run, turn, nil)
	if !answer || !known {
		t.Fatalf("settle = (%v, %v)", answer, known)
	}
	if s := f.text(t, `SELECT status FROM turns WHERE id = 'tx'`); s != "completed_fallback" {
		t.Fatalf("status %q", s)
	}
	if len(f.sink.turns) != 1 {
		t.Fatalf("turn update not emitted: %v", f.sink.turns)
	}
}
