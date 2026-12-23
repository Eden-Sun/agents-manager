package historyretention

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var now = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) string { return now.Add(-d).Format(isoLayout) }

const day = 24 * time.Hour

type stepClock struct {
	*portstest.FakeClock
	onSleep func()
}

func (c stepClock) Sleep(ctx context.Context, _ time.Duration) error {
	if c.onSleep != nil {
		c.onSleep()
	}
	return ctx.Err()
}

type fixture struct {
	t     *testing.T
	store *db.CoreStore
	sweep Sweeper
	clock *stepClock
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/p1','p1','2026-01-01T00:00:00.000Z');")
	clock := &stepClock{FakeClock: portstest.NewFakeClock(ports.UnixMillis(now.UnixMilli()))}
	return &fixture{t: t, store: store, clock: clock, sweep: NewSweeper(clock, store)}
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
}

func (f *fixture) count(query string, args ...any) int64 {
	f.t.Helper()
	var n int64
	if err := f.store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer r.Close()
		if !r.Next() {
			return r.Err()
		}
		return r.Scan(&n)
	}); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
	return n
}

type botSpec struct {
	id        string
	managedBy string
	parent    any
	deletedAt any
	runState  string
	turns     int
}

func (f *fixture) bot(s botSpec) {
	f.t.Helper()
	if s.runState == "" {
		s.runState = "stopped"
	}
	if s.turns == 0 {
		s.turns = 2
	}
	f.exec("INSERT INTO bots (id, project_id, name, kind, managed_by, parent_bot_id, hook_token, deleted_at, created_at) VALUES (?,'p1',?,'claude',?,?,?,?,'2026-01-01T00:00:00.000Z')",
		s.id, s.id, s.managedBy, s.parent, "tok-"+s.id, s.deletedAt)
	f.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,'2026-01-01T00:00:00.000Z')", "c-"+s.id, s.id)
	f.exec("INSERT INTO runs (id, bot_id, state, started_at) VALUES (?,?,?,'2026-01-01T00:00:00.000Z')", "r-"+s.id, s.id, s.runState)
	f.exec("INSERT INTO runs (id, bot_id, state, started_at) VALUES (?,?,'exited','2025-12-31T00:00:00.000Z')", "r0-"+s.id, s.id)
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		for i := 0; i < s.turns; i++ {
			turn := fmt.Sprintf("t-%s-%d", s.id, i)
			if _, err := q.ExecContext(context.Background(), "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,'web','completed','ok','2026-01-01T00:00:00.000Z')", turn, "c-"+s.id, "r-"+s.id); err != nil {
				return err
			}
			for _, role := range []string{"user", "assistant"} {
				if _, err := q.ExecContext(context.Background(), "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,?,'text','web','2026-01-01T00:00:00.000Z')", "m-"+turn+"-"+role, "c-"+s.id, turn, role); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	f.exec("INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,?,'system','note','system','2026-01-01T00:00:00.000Z')", "m-"+s.id+"-system", "c-"+s.id)
	f.exec("INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, message_id, created_at) VALUES (?,?,'a.png','image/png',1,'/x','/x','local',?,'2026-01-01T00:00:00.000Z')",
		"a-"+s.id, s.id, "m-t-"+s.id+"-0-user")
}

type rows struct{ messages, turns, runs, conversations int64 }

func (f *fixture) rowsOf(bot string) rows {
	f.t.Helper()
	return rows{
		messages:      f.count("SELECT COUNT(*) FROM messages WHERE conversation_id = ?", "c-"+bot),
		turns:         f.count("SELECT COUNT(*) FROM turns WHERE conversation_id = ?", "c-"+bot),
		runs:          f.count("SELECT COUNT(*) FROM runs WHERE bot_id = ?", bot),
		conversations: f.count("SELECT COUNT(*) FROM conversations WHERE bot_id = ?", bot),
	}
}

func (f *fixture) run() Result {
	f.t.Helper()
	res, err := f.sweep.Sweep(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

var full = rows{messages: 5, turns: 2, runs: 2, conversations: 1}

func TestOnlyChildBotsDeletedLongerThanTheKeepWindowLoseTheirHistory(t *testing.T) {
	f := newFixture(t)
	const keep = 30 * day
	survivors := []botSpec{
		{id: "live-top", managedBy: "user"},
		{id: "live-child", managedBy: "child", parent: "live-top"},
		{id: "deleted-top", managedBy: "user", deletedAt: ago(60 * day)},
		{id: "deleted-supervisor", managedBy: "supervisor", deletedAt: ago(60 * day)},
		{id: "deleted-top-with-parent", managedBy: "user", parent: "live-top", deletedAt: ago(60 * day)},
		{id: "deleted-child-without-parent", managedBy: "child", deletedAt: ago(60 * day)},
		{id: "child-29-days", managedBy: "child", parent: "live-top", deletedAt: ago(29 * day)},
		{id: "child-just-inside", managedBy: "child", parent: "live-top", deletedAt: ago(keep - time.Second)},
		{id: "child-bad-timestamp", managedBy: "child", parent: "live-top", deletedAt: "not a time"},
		{id: "child-empty-timestamp", managedBy: "child", parent: "live-top", deletedAt: ""},
		{id: "child-still-running", managedBy: "child", parent: "live-top", deletedAt: ago(60 * day), runState: "running"},
		{id: "child-still-stopping", managedBy: "child", parent: "live-top", deletedAt: ago(60 * day), runState: "stopping"},
	}
	purged := []botSpec{
		{id: "child-60-days", managedBy: "child", parent: "live-top", deletedAt: ago(60 * day)},
		{id: "child-just-outside", managedBy: "child", parent: "live-top", deletedAt: ago(keep + time.Second)},
		{id: "child-of-deleted-top", managedBy: "child", parent: "deleted-top", deletedAt: ago(31 * day)},
		{id: "child-seconds-timestamp", managedBy: "child", parent: "live-top", deletedAt: now.Add(-40 * day).Format("2006-01-02T15:04:05Z")},
	}
	for _, s := range append(append([]botSpec{}, survivors...), purged...) {
		f.bot(s)
	}
	botsBefore := f.count("SELECT COUNT(*) FROM bots")

	res := f.run()

	for _, s := range survivors {
		if got := f.rowsOf(s.id); got != full {
			t.Errorf("%s must keep its whole history, got %+v", s.id, got)
		}
		if n := f.count("SELECT COUNT(*) FROM attachments WHERE id = ? AND message_id IS NOT NULL", "a-"+s.id); n != 1 {
			t.Errorf("%s must keep its attachment link", s.id)
		}
	}
	for _, s := range purged {
		if got := f.rowsOf(s.id); got != (rows{}) {
			t.Errorf("%s must lose its history, still has %+v", s.id, got)
		}
		if n := f.count("SELECT COUNT(*) FROM attachments WHERE id = ? AND message_id IS NULL", "a-"+s.id); n != 1 {
			t.Errorf("%s: the attachment row must stay, detached from the removed message", s.id)
		}
	}
	if got := f.count("SELECT COUNT(*) FROM bots"); got != botsBefore {
		t.Fatalf("bot rows must never be removed: %d -> %d", botsBefore, got)
	}
	n := int64(len(purged))
	if want := (Result{Bots: n, Messages: 5 * n, Turns: 2 * n, Runs: 2 * n, Conversations: n}); res != want {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
	if again := f.run(); !again.Empty() {
		t.Fatalf("a second sweep must find nothing left: %+v", again)
	}
}

func TestEveryBatchIsBoundedAndTheWholeBacklogStillGoes(t *testing.T) {
	f := newFixture(t)
	f.bot(botSpec{id: "top", managedBy: "user"})
	turns := 2*BatchRows + 7
	f.bot(botSpec{id: "old", managedBy: "child", parent: "top", deletedAt: ago(45 * day), turns: turns})
	pauses := 0
	largest := int64(0)
	last := f.rowsOf("old")
	f.clock.onSleep = func() {
		pauses++
		cur := f.rowsOf("old")
		for _, d := range []int64{last.messages - cur.messages, last.turns - cur.turns, last.runs - cur.runs} {
			largest = max(largest, d)
		}
		last = cur
	}
	res := f.run()
	if got := f.rowsOf("old"); got != (rows{}) {
		t.Fatalf("backlog left behind: %+v", got)
	}
	if want := (Result{Bots: 1, Messages: int64(2*turns + 1), Turns: int64(turns), Runs: 2, Conversations: 1}); res != want {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
	if largest != BatchRows {
		t.Fatalf("one write transaction removed %d rows, the bound is %d", largest, BatchRows)
	}
	if pauses < 6 {
		t.Fatalf("the sweep must yield between full batches, paused %d times", pauses)
	}
	if got := f.rowsOf("top"); got != full {
		t.Fatalf("the live parent lost rows: %+v", got)
	}
}

func TestABotRestoredHalfwayKeepsWhatIsLeft(t *testing.T) {
	f := newFixture(t)
	f.bot(botSpec{id: "top", managedBy: "user"})
	f.bot(botSpec{id: "old", managedBy: "child", parent: "top", deletedAt: ago(45 * day), turns: 2 * BatchRows})
	restored := false
	f.clock.onSleep = func() {
		if !restored {
			restored = true
			f.exec("UPDATE bots SET deleted_at = NULL WHERE id = 'old'")
		}
	}
	res := f.run()
	got := f.rowsOf("old")
	if want := int64(4*BatchRows + 1 - BatchRows); got.messages != want || res.Messages != BatchRows {
		t.Fatalf("after the restore no further message may go: left %d, want %d (removed %d)", got.messages, want, res.Messages)
	}
	if got.turns != int64(2*BatchRows) || got.runs != 2 || got.conversations != 1 {
		t.Fatalf("turns, runs and the conversation of a restored bot must stay: %+v", got)
	}
}

func TestRowsOtherBotsStillPointAtAreLeftInPlace(t *testing.T) {
	f := newFixture(t)
	f.bot(botSpec{id: "top", managedBy: "user"})
	f.bot(botSpec{id: "old", managedBy: "child", parent: "top", deletedAt: ago(45 * day)})
	f.exec("UPDATE turns SET run_id = 'r-old' WHERE id = 't-top-0'")
	f.exec("UPDATE messages SET turn_id = 't-old-1' WHERE id = 'm-top-system'")
	res, err := f.sweep.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := f.count("SELECT COUNT(*) FROM runs WHERE id = 'r-old'"); n != 1 {
		t.Fatal("a run another bot's turn points at must stay")
	}
	if n := f.count("SELECT COUNT(*) FROM turns WHERE id = 't-old-1'"); n != 1 {
		t.Fatal("a turn another bot's message points at must stay")
	}
	if got := f.rowsOf("top"); got != full {
		t.Fatalf("the live bot lost rows: %+v", got)
	}
	if got := f.rowsOf("old"); got != (rows{turns: 1, runs: 1, conversations: 1}) {
		t.Fatalf("old child rows = %+v", got)
	}
	if res.Messages != 5 || res.Turns != 1 || res.Runs != 1 || res.Conversations != 0 {
		t.Fatalf("result = %+v", res)
	}
	if again := f.run(); !again.Empty() {
		t.Fatalf("rows that cannot go must not keep the sweep busy: %+v", again)
	}
}

func TestRowsThatCascadeFromARemovedTurnOrRunFollowTheSchema(t *testing.T) {
	f := newFixture(t)
	f.bot(botSpec{id: "top", managedBy: "user"})
	f.bot(botSpec{id: "old", managedBy: "child", parent: "top", deletedAt: ago(45 * day)})
	f.exec("INSERT INTO child_done_sources (child_id, turn_id) VALUES ('old','t-old-0')")
	f.exec("INSERT INTO child_credentials (spawn_id, token_hash, parent_bot_id, child_name, host, herdr_session, pane_id, child_bot_id, run_id, state, created_at, expires_at) VALUES ('s1','h1','top','old','local','ses','pane1','old','r-old','active','2026-01-01T00:00:00.000Z','2027-01-01T00:00:00.000Z')")
	f.run()
	if n := f.count("SELECT COUNT(*) FROM child_done_sources WHERE child_id = 'old'"); n != 0 {
		t.Fatal("rows that cascade from a removed turn must go with it")
	}
	if n := f.count("SELECT COUNT(*) FROM child_credentials WHERE spawn_id = 's1' AND state = 'revoked'"); n != 1 {
		t.Fatal("a credential bound to a removed run must end up revoked")
	}
}

func TestJudgeShadowKeepsRecentAndPendingRows(t *testing.T) {
	f := newFixture(t)
	insert := func(id, at string, errText any) {
		f.exec("INSERT INTO judge_shadow (id, at, bot_id, run_id, kind, matched_line, composer_idle, regex_verdict, error) VALUES (?,?,'b','r','claude','line',1,'limit_hit',?)", id, at, errText)
	}
	const keep = 30 * day
	insert("old", ago(60*day), nil)
	insert("old-failed", ago(60*day), "timeout")
	insert("just-outside", ago(keep+time.Second), nil)
	insert("old-pending", ago(60*day), "pending")
	insert("just-inside", ago(keep-time.Second), nil)
	insert("29-days", ago(29*day), nil)
	insert("today", ago(time.Hour), "timeout")
	insert("bad-timestamp", "not a time", nil)
	insert("empty-timestamp", "", nil)
	for i := 0; i < BatchRows+3; i++ {
		insert(fmt.Sprintf("bulk-%d", i), ago(90*day), nil)
	}
	res := f.run()
	if want := int64(BatchRows + 3 + 3); res.JudgeRows != want || res != (Result{JudgeRows: want}) {
		t.Fatalf("result = %+v, want %d judge rows only", res, want)
	}
	var left []string
	if err := f.store.Read(func(q db.CoreConn) error {
		var err error
		left, err = ids(context.Background(), q, "SELECT id FROM judge_shadow ORDER BY id")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(left, ","), "29-days,bad-timestamp,empty-timestamp,just-inside,old-pending,today"; got != want {
		t.Fatalf("rows left = %s, want %s", got, want)
	}
}

func TestSelectionStartsFromBotsAndUsesTheHistoryIndexes(t *testing.T) {
	f := newFixture(t)
	plan := func(query string, args ...any) string {
		t.Helper()
		var steps []string
		if err := f.store.Read(func(q db.CoreConn) error {
			r, err := q.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				return err
			}
			defer r.Close()
			for r.Next() {
				var id, parent, unused int
				var detail string
				if err := r.Scan(&id, &parent, &unused, &detail); err != nil {
					return err
				}
				steps = append(steps, detail)
			}
			return r.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return strings.Join(steps, " | ")
	}
	for name, p := range map[string]string{
		"messages": plan(sqlMessageBatch, "b", "c", 1),
		"turns":    plan(sqlDeleteTurns, "b", "c", 1),
		"runs":     plan(sqlDeleteRuns, "b", "c", 1),
	} {
		for _, table := range []string{"messages", "turns", "runs", "conversations", "bots"} {
			if strings.Contains(p, "SCAN "+table) {
				t.Errorf("%s batch scans %s: %s", name, table, p)
			}
		}
	}
}

func TestRunWaitsBeforeTheFirstSweepAndStopsOnCancel(t *testing.T) {
	f := newFixture(t)
	f.bot(botSpec{id: "top", managedBy: "user"})
	f.bot(botSpec{id: "old", managedBy: "child", parent: "top", deletedAt: ago(45 * day)})
	clock := portstest.NewFakeClock(ports.UnixMillis(now.UnixMilli()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewSweeper(clock, f.store).Run(ctx)
	}()
	clock.BlockUntilWaiters(1)
	if got := f.rowsOf("old"); got != full {
		t.Fatalf("nothing may be removed before the first wait is over: %+v", got)
	}
	clock.AdvanceWithWaiters(FirstAfter, 1)
	clock.BlockUntilWaiters(1)
	if got := f.rowsOf("old"); got != (rows{}) {
		t.Fatalf("the first sweep must run after the wait: %+v", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}

func TestABatchThatNeverFitsTheWriteBudgetGivesUpInsteadOfSpinning(t *testing.T) {
	f := newFixture(t)
	f.bot(botSpec{id: "top", managedBy: "user"})
	f.bot(botSpec{id: "old", managedBy: "child", parent: "top", deletedAt: ago(45 * day)})
	_, err := f.sweep.Sweep(db.WithWriteTxBudget(context.Background(), time.Nanosecond))
	if !errors.Is(err, db.ErrWriteTxBudget) {
		t.Fatalf("err = %v, want the write budget error", err)
	}
	if got := f.rowsOf("old"); got != full {
		t.Fatalf("a batch that was rolled back must leave every row: %+v", got)
	}
	if res := f.run(); res.Bots != 1 {
		t.Fatalf("the next round with a normal budget must finish the job: %+v", res)
	}
}
