package bgstuck

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	t0   = int64(1791115200000)
	seed = `INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','p','t');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b1','p','worker','claude','tok','t');
INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r1','b1','running','idle','t');`
)

type sent struct {
	bot, text, crid string
	attachments     []string
	relay           prompt.RelaySrc
	sendNow         bool
	clearDraft      *string
}

type fakes struct {
	status    []string
	statusErr error
	prompts   []sent
	promptErr error
	order     []string
}

func (f *fakes) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	f.status = append(f.status, bot)
	f.order = append(f.order, "status")
	return f.statusErr
}

func (f *fakes) PromptFromAPIQueueIfBusy(_ context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	f.prompts = append(f.prompts, sent{bot, text, crid, attachments, relay, sendNow, clearDraft})
	f.order = append(f.order, "prompt")
	return ports.PromptOut{}, f.promptErr
}

type failingStore struct{}

func (failingStore) Read(func(db.CoreConn) error) error { return errors.New("db down") }

func fixture(t *testing.T) (*Notifier, *fakes, *portstest.FakeClock, *lcaux.BackgroundCounts) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	clock := portstest.NewFakeClock(t0)
	counts := lcaux.NewBackgroundCounts(clock)
	f := &fakes{}
	return New(Deps{Clock: clock, Counts: counts, Store: store, Status: f, Prompter: f}), f, clock, counts
}

func TestAStuckBackgroundJobNotifiesItsBotOnce(t *testing.T) {
	n, f, clock, counts := fixture(t)
	counts.Record("r1", 2)
	clock.Advance(time.Duration(lcaux.BackgroundStuckAfterSecs)*time.Second - time.Millisecond)
	n.NotifyDue(context.Background())
	if len(f.prompts) != 0 || len(f.status) != 0 {
		t.Fatalf("under an hour is not stuck: %+v", f.prompts)
	}
	clock.Advance(time.Millisecond)
	n.NotifyDue(context.Background())
	if len(f.status) != 1 || f.status[0] != "b1" || strings.Join(f.order, ",") != "status,prompt" {
		t.Fatalf("bot_status is pushed before the notice: %v %v", f.status, f.order)
	}
	if len(f.prompts) != 1 {
		t.Fatalf("prompts = %+v", f.prompts)
	}
	got := f.prompts[0]
	wantText := "[daemon 通知，不是新請求] 你有 2 個背景工作已持續超過 60 分鐘。請確認還需不需要：不需要就停掉（Claude 用 TaskStop；其他 CLI 用自己記下的 PID kill）；要長駐的請改放 herdr shell pane。AG Man 不會替你停，這一段只提醒這一次。"
	if got.bot != "b1" || got.text != wantText || got.crid != "bg-stuck:r1:1791115200000" {
		t.Fatalf("notice = %+v", got)
	}
	if len(got.attachments) != 0 || got.sendNow || got.clearDraft != nil {
		t.Fatalf("a plain queued notice: %+v", got)
	}
	r := got.relay
	if r.From == nil || *r.From != "daemon" || r.QueueClass != ports.QueueClassDaemonNotice || !r.Daemon || r.Unverified || r.Auth != nil || r.CacheTTL != nil || r.ReplyJSON != nil {
		t.Fatalf("relay = %+v", r)
	}
	clock.Advance(time.Hour)
	n.NotifyDue(context.Background())
	if len(f.prompts) != 1 {
		t.Fatal("each stretch of background work is reported once")
	}
	counts.Record("r1", 0)
	counts.Record("r1", 1)
	clock.Advance(time.Duration(lcaux.BackgroundStuckAfterSecs) * time.Second)
	n.NotifyDue(context.Background())
	if len(f.prompts) != 2 || !strings.Contains(f.prompts[1].text, "你有 1 個背景工作") || f.prompts[1].crid == got.crid {
		t.Fatalf("a new stretch is reported again under its own request id: %+v", f.prompts)
	}
}

func TestAMissingOrUnreadableRunIsSkipped(t *testing.T) {
	n, f, clock, counts := fixture(t)
	counts.Record("ghost", 1)
	clock.Advance(time.Duration(lcaux.BackgroundStuckAfterSecs) * time.Second)
	n.NotifyDue(context.Background())
	if len(f.prompts) != 0 || len(f.status) != 0 {
		t.Fatalf("a run that no longer exists gets nothing: %+v", f.prompts)
	}
	counts.Record("r1", 1)
	clock.Advance(time.Duration(lcaux.BackgroundStuckAfterSecs) * time.Second)
	n.d.Store = failingStore{}
	n.NotifyDue(context.Background())
	if len(f.prompts) != 0 || len(f.status) != 0 {
		t.Fatalf("an unreadable run gets nothing: %+v", f.prompts)
	}
}

func TestFailuresDoNotStopTheOtherNotices(t *testing.T) {
	n, f, clock, counts := fixture(t)
	if err := n.d.Store.(*db.CoreStore).Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r2','b1','exited','idle','t')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.statusErr = errors.New("projection down")
	f.promptErr = errors.New("queue full")
	counts.Record("r1", 1)
	counts.Record("r2", 3)
	clock.Advance(time.Duration(lcaux.BackgroundStuckAfterSecs) * time.Second)
	n.NotifyDue(context.Background())
	if len(f.prompts) != 2 || len(f.status) != 2 {
		t.Fatalf("every stuck run is tried: %+v", f.prompts)
	}
}

func TestTheLoopSleepsBeforeTheFirstPassAndLeavesOnShutdown(t *testing.T) {
	n, f, clock, counts := fixture(t)
	counts.Record("r1", 1)
	clock.Advance(time.Duration(lcaux.BackgroundStuckAfterSecs) * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		n.Run(ctx)
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(Poll - time.Millisecond)
	clock.BlockUntilWaiters(1)
	if len(f.prompts) != 0 {
		t.Fatal("nothing before the first minute")
	}
	clock.AdvanceWithWaiters(time.Millisecond, 1)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop must leave on shutdown")
	}
	if len(f.prompts) != 1 {
		t.Fatalf("one pass after the first minute: %+v", f.prompts)
	}
}

func TestSQLAndTextAreVerbatim(t *testing.T) {
	store, _ := testdb.ShadowStore(t, seed)
	var stmts []string
	if err := store.Read(func(q db.CoreConn) error {
		_, err := db.Fetch[db.Run](context.Background(), recording{q, &stmts}, "r1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(stmts) != 1 || !strings.HasPrefix(stmts[0], "SELECT ") || !strings.HasSuffix(strings.ReplaceAll(stmts[0], `"`, ""), " FROM runs WHERE id = ?") {
		t.Fatalf("run lookup drifted: %q", stmts)
	}
	if !strings.Contains(read(t, "../../../../crates/am-base/src/db.rs"), `"SELECT * FROM runs WHERE id = ?"`) {
		t.Error("db::run drifted")
	}
	src := read(t, "../../../../daemon/src/runners/background_stuck.rs")
	for _, lit := range []string{
		`const POLL: Duration = Duration::from_secs(60);`,
		`crate::background_loop::spawn_restartable(&app, "background stuck notice", {`,
		`_ = app.shutdown.cancelled() => return,
                        _ = tokio::time::sleep(POLL) => {}
                    }
                    notify_due(&app).await;`,
		`Ok(None) => continue,`,
		`app.emit_bot_status(&bot_id).await;`,
		`"` + strings.Replace(noticeText, "%d", "{n}", 1) + `"`,
		`&format!("` + strings.NewReplacer("%s", "{run_id}", "%d", "{since}").Replace(noticeCRID) + `"),
            &[],
            lifecycle::RelaySrc::daemon_notice(Some("` + noticeFrom + `")),
            false,
            None,`,
	} {
		if !strings.Contains(src, lit) {
			t.Errorf("background_stuck.rs drifted: %s", lit)
		}
	}
	if Poll != 60*time.Second {
		t.Error("poll interval drifted")
	}
}

type recording struct {
	db.CoreConn
	stmts *[]string
}

func (r recording) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	*r.stmts = append(*r.stmts, query)
	return r.CoreConn.QueryContext(ctx, query, args...)
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
