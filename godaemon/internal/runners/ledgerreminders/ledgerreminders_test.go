package ledgerreminders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `INSERT INTO projects (id,path,label,created_at,mode,deputy_bot_id) VALUES ('p1','/test/p1','p1','t','expert','dep'),('p2','/test/p2','p2','t','expert',NULL);
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES ('mgr','p1','mgr','claude','t','t','manager'),('dep','p1','dep','claude','t','t','advisor'),('boss','p2','boss','claude','t','t','manager');
INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-mgr','mgr','running','idle','t'),('r-dep','dep','running','idle','t'),('r-boss','boss','running','idle','t');`

type sent struct {
	to, text, crid string
	from           *string
	class          ports.QueueClass
}

type world struct {
	*Runner
	t      *testing.T
	store  *db.CoreStore
	clock  *portstest.FakeClock
	sent   []sent
	fail   error
	acting map[string]bool
	alerts Alerts
	down   error
}

func (w *world) PromptRelayedQueueable(_ context.Context, bot ports.BotID, text, crid string, from *string, class ports.QueueClass) (ports.PromptOut, error) {
	w.sent = append(w.sent, sent{string(bot), text, crid, from, class})
	return ports.PromptOut{}, w.fail
}

func (w *world) Acting(_ context.Context, bot string) bool { return w.acting[bot] }

func (w *world) PushOpsAlert(ctx context.Context, key string, bot *string, payload map[string]any) error {
	if w.down != nil {
		return w.down
	}
	return w.alerts.PushOpsAlert(ctx, key, bot, payload)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	s, _ := testdb.ShadowStore(t, seed)
	w := &world{t: t, store: s, clock: portstest.NewFakeClock(ports.UnixMillis(time.Now().UnixMilli())), acting: map[string]bool{}, alerts: InboxAlerts{Store: s}}
	r, err := New(Deps{Store: s, Turns: w, Deputies: w, Alerts: w, Clock: w.clock})
	if err != nil {
		t.Fatal(err)
	}
	w.Runner = r
	return w
}

func (w *world) exec(stmt string, args ...any) {
	w.t.Helper()
	if err := w.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		w.t.Fatalf("%s: %v", stmt, err)
	}
}

func (w *world) item(in ledger.NewItem) ledger.Item {
	w.t.Helper()
	var out ledger.Item
	if err := w.store.Write(context.Background(), func(q db.CoreConn) (err error) {
		out, err = ledger.CommitInTx(context.Background(), q.(*sql.Tx), "p1", "user", nil, in)
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *world) ago(d time.Duration) *string {
	s := w.clock.Now().Add(-d).UTC().Format("2006-01-02T15:04:05.000Z")
	return &s
}

func (w *world) column(query string) (out []string) {
	w.t.Helper()
	if err := w.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *world) marks() string {
	return strings.Join(w.column("SELECT code_no||':'||COALESCE(last_reminded_version,'-')||'/'||COALESCE(last_reminded_stage,'-')||'/'||last_reminded_count||'/'||(last_reminded_at IS NOT NULL) FROM ledger_items ORDER BY code_no"), " ")
}

func (w *world) sweep() []sent {
	w.sent = nil
	w.Sweep(context.Background())
	return w.sent
}

func (w *world) to() string {
	var out []string
	for _, s := range w.sweep() {
		out = append(out, s.to)
	}
	return strings.Join(out, ",")
}

func ptr(s string) *string { return &s }

func TestAnOrphanRemindsTheManagerOncePerVersion(t *testing.T) {
	w := newWorld(t)
	item := w.item(ledger.NewItem{Title: "追蹤 CI", Status: ptr("following"), NextStep: "  看 log \n"})
	want := sent{to: "mgr", from: ptr("daemon"), class: ports.QueueClassDaemonNotice, text: "承諾帳本提醒（系統排的，不是使用者訊息）：以下事項需要你處理\n" +
		"- L1（沒有承辦人，請認領：agm ledger claim L1 --expect-version 1）追蹤 CI\n  下一步：看 log\n逐件處理：回覆使用者、更新狀態，或交回給對的人。"}
	got := w.sweep()
	if len(got) != 1 || !strings.HasPrefix(got[0].crid, "ledger-reminder:") || len(got[0].crid) != len("ledger-reminder:")+16 {
		t.Fatalf("%+v", got)
	}
	want.crid = got[0].crid
	if !reflect.DeepEqual(got[0], want) {
		t.Fatalf("got %+v\nwant %+v", got[0], want)
	}
	if again := w.sweep(); len(again) != 0 {
		t.Fatalf("same version, same stage: %+v", again)
	}
	w.exec("UPDATE ledger_items SET version=version+1 WHERE id=?", item.ID)
	next := w.sweep()
	if len(next) != 1 || next[0].crid == want.crid || !strings.Contains(next[0].text, "--expect-version 2") {
		t.Fatalf("a new version is a new reminder: %+v", next)
	}
	if got := w.marks(); got != "1:2/orphaned/1/1" {
		t.Fatal(got)
	}
}

func TestAReminderWithADueDateCarriesTheNextStep(t *testing.T) {
	w := newWorld(t)
	note := "使用者不確定是否完成：請複查完成度並附驗證證據（commit、測試、截圖或實測結果）後再交件"
	w.item(ledger.NewItem{Title: "修 CI", Status: ptr("following"), OwnerBotID: ptr("mgr"), NextStep: note, DueAt: w.ago(0)})
	got := w.sweep()
	if len(got) != 1 || got[0].to != "mgr" || !strings.Contains(got[0].text, "\n- L1（已到期）修 CI\n  下一步："+note+"\n") {
		t.Fatalf("%+v", got)
	}
}

func TestOneNoticePerManagerListsFiveAndCountsTheRest(t *testing.T) {
	w := newWorld(t)
	for i := range 7 {
		w.item(ledger.NewItem{Title: fmt.Sprintf("第%d件", i+1), OwnerBotID: ptr("mgr"), DueAt: w.ago(0)})
	}
	w.item(ledger.NewItem{Title: "副手的", OwnerBotID: ptr("dep"), DueAt: w.ago(0)})
	w.exec("UPDATE ledger_items SET status='untriaged', created_at=? WHERE code_no=1", *w.ago(time.Hour))
	got := w.sweep()
	if len(got) != 2 || got[0].to != "dep" || got[1].to != "mgr" {
		t.Fatalf("%+v", got)
	}
	lines := strings.Split(got[1].text, "\n")
	if len(lines) != 8 || lines[1] != "- L1（待分流）第1件" || lines[5] != "- L5（已到期）第5件" || lines[6] != "…另 2 件" {
		t.Fatalf("%q", lines)
	}
	if strings.Contains(got[0].text, "另") || strings.Count(got[0].text, "\n- L") != 1 {
		t.Fatal(got[0].text)
	}
	if again := w.sweep(); len(again) != 0 {
		t.Fatalf("the unlisted two were reminded as well: %+v", again)
	}
}

func TestTheRequestIDIsTheRustDefaultHasherOverItemVersionStageCountAndText(t *testing.T) {
	for want, items := range map[string][]ledger.Reminder{
		"c93779f99c1cf2bc": {{ItemID: "li1", Version: 1, Stage: "orphaned"}},
		"250bd1db01c7492f": {{ItemID: "li1", Version: 2, Stage: "orphaned"}},
	} {
		if got := fmt.Sprintf("%016x", hashOf(items, "")); got != want {
			t.Errorf("%+v: %s want %s", items, got, want)
		}
	}
	if hashOf([]ledger.Reminder{{ItemID: "li1", Version: 1, Stage: "orphaned", Count: 1}}, "") ==
		hashOf([]ledger.Reminder{{ItemID: "li1", Version: 1, Stage: "orphaned", Count: 2}}, "") {
		t.Error("the reminder count must change the request id")
	}
	if hashOf([]ledger.Reminder{{ItemID: "li1", Version: 1, Stage: "orphaned", Count: 1}}, "a") ==
		hashOf([]ledger.Reminder{{ItemID: "li1", Version: 1, Stage: "orphaned", Count: 1}}, "b") {
		t.Error("the notice text must change the request id")
	}
}

func TestAStuckItemGoesUpToAGMOnceInsteadOfNaggingTheManager(t *testing.T) {
	w := newWorld(t)
	item := w.item(ledger.NewItem{Title: "卡住的", OwnerBotID: ptr("mgr"), DueAt: w.ago(0)})
	stuck := func() {
		w.exec("UPDATE ledger_items SET last_reminded_version=version, last_reminded_stage='due', last_reminded_count=5, last_reminded_at='2020-01-01T00:00:00.000Z'")
	}
	stuck()
	alerts := func() []string {
		return w.column("SELECT event_key||' '||COALESCE(bot_id,'-')||' '||payload_json FROM supervisor_inbox WHERE kind='ops_alert'")
	}
	w.down = errors.New("inbox is gone")
	before := w.marks()
	if got := w.sweep(); len(got) != 0 || len(alerts()) != 0 || w.marks() != before {
		t.Fatalf("an alert that could not be pushed is tried again later: %+v %s", got, w.marks())
	}
	w.down = nil
	if got := w.sweep(); len(got) != 0 {
		t.Fatalf("five reminders are enough for the manager: %+v", got)
	}
	want := "ops_alert:daemon:ledger_stuck:" + item.ID + ":1:due mgr " +
		`{"action":"查管理者為什麼沒處理（是否卡在回合、離線或不知道怎麼做），必要時告訴使用者；項目版本或階段一變就會重新計次","detail":"承諾帳本 L1「卡住的」已提醒管理者 5 次仍沒前進（已到期）","item_id":"` + item.ID +
		`","owner_bot_id":"mgr","project_id":"p1","reason":"ledger_stuck","reminders":5,"source":"daemon","stage":"due","subject":"L1","version":1}`
	if got := alerts(); len(got) != 1 || got[0] != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := w.column("SELECT last_reminded_count FROM ledger_items"); len(got) != 1 || got[0] != "6" {
		t.Fatalf("going up counts as the sixth: %q", got)
	}
	w.clock.Advance(1000 * time.Hour)
	if got := w.sweep(); len(got) != 0 || len(alerts()) != 1 {
		t.Fatalf("once: %+v %v", got, alerts())
	}
	w.exec("UPDATE ledger_items SET version=version+1, due_at=?", *w.ago(0))
	if got := w.to(); got != "mgr" || len(alerts()) != 1 {
		t.Fatalf("progress starts the count over: %q %v", got, alerts())
	}
}

func TestAnOrphanThatIsStuckIsReportedWithoutAnOwner(t *testing.T) {
	w := newWorld(t)
	w.item(ledger.NewItem{Title: "孤兒"})
	w.exec("UPDATE ledger_items SET last_reminded_version=version, last_reminded_stage='orphaned', last_reminded_count=5, last_reminded_at='2020-01-01T00:00:00.000Z'")
	w.exec("UPDATE runs SET state='stopped'")
	if got := w.sweep(); len(got) != 0 {
		t.Fatal(got)
	}
	got := w.column("SELECT COALESCE(bot_id,'-')||' '||payload_json FROM supervisor_inbox")
	if len(got) != 1 || !strings.HasPrefix(got[0], "- ") || !strings.Contains(got[0], `"owner_bot_id":null`) || !strings.Contains(got[0], "（沒有承辦人）") {
		t.Fatal("the manager being offline is the very reason to go up", got)
	}
}

func TestADeputysOverdueItemMovesUpToTheManagerAndNeverBouncesBack(t *testing.T) {
	w := newWorld(t)
	w.item(ledger.NewItem{Title: "副手的到期事", OwnerBotID: ptr("dep"), DueAt: w.ago(30*time.Minute - time.Second)})
	if got := w.to(); got != "dep" {
		t.Fatalf("just due is the deputy's own: %q", got)
	}
	overdue := func() { w.exec("UPDATE ledger_items SET version=version+1, due_at=?", *w.ago(30 * time.Minute)) }
	overdue()
	if got := w.to(); got != "mgr" {
		t.Fatalf("half an hour late goes to the manager: %q", got)
	}
	w.exec("UPDATE runs SET agent_status='working' WHERE bot_id='mgr'")
	w.acting["dep"] = true
	overdue()
	if got := w.to(); got != "mgr" {
		t.Fatalf("not back to the deputy who let it slip, even while acting for a busy manager: %q", got)
	}
	w.exec("UPDATE ledger_items SET version=version+1, status='untriaged', created_at=?", *w.ago(time.Hour))
	if got := w.to(); got != "dep" {
		t.Fatalf("only a due item moves up: %q", got)
	}
}

func TestAnOrphanGoesToTheActingDeputyOnlyWhileTheManagerIsBusy(t *testing.T) {
	for _, c := range []struct {
		name, setup, want string
		acting            bool
	}{
		{"an idle manager", "SELECT 1", "mgr", true},
		{"a busy manager", "UPDATE runs SET agent_status='working' WHERE bot_id='mgr'", "dep", true},
		{"a busy manager whose deputy is not acting", "UPDATE runs SET agent_status='working' WHERE bot_id='mgr'", "mgr", false},
		{"a busy manager whose deputy is offline", "UPDATE runs SET agent_status='working', state=CASE bot_id WHEN 'dep' THEN 'stopped' ELSE state END", "mgr", true},
		{"a stopped manager", "UPDATE runs SET state='stopped' WHERE bot_id='mgr'", "", true},
		{"no manager at all", "UPDATE bots SET deleted_at='t' WHERE id='mgr'", "", true},
	} {
		w := newWorld(t)
		w.acting["dep"] = c.acting
		w.item(ledger.NewItem{Title: "孤兒"})
		w.exec(c.setup)
		if got := w.to(); got != c.want {
			t.Errorf("%s: %q want %q", c.name, got, c.want)
		}
		if c.want == "" && w.marks() != "1:-/-/0/0" {
			t.Errorf("%s: nothing was sent, so nothing counts: %s", c.name, w.marks())
		}
	}
}

func TestAReminderThatCouldNotBeQueuedGivesTheCountBack(t *testing.T) {
	for name, fail := range map[string]error{
		"the queue is taken": ports.NewLcConflict("queue_slot_taken", nil),
		"the pane is gone":   errors.New("herdr is gone"),
	} {
		w := newWorld(t)
		w.item(ledger.NewItem{Title: "一"})
		w.item(ledger.NewItem{Title: "二"})
		w.fail = fail
		for range 7 {
			if got := w.sweep(); len(got) != 1 || strings.Count(got[0].text, "\n- L") != 2 {
				t.Fatalf("%s: it is tried again every time: %+v", name, got)
			}
			if got := w.marks(); got != "1:-/-/0/0 2:-/-/0/0" {
				t.Fatalf("%s: %s", name, got)
			}
		}
		if got := w.column("SELECT id FROM supervisor_inbox"); len(got) != 0 {
			t.Fatalf("%s: failures to send are not reminders: %v", name, got)
		}
		w.fail = nil
		if got := w.to(); got != "mgr" || w.marks() != "1:1/orphaned/1/1 2:1/orphaned/1/1" {
			t.Fatalf("%s: %q %s", name, got, w.marks())
		}
	}
}

func TestASweepFirstTakesItemsBackFromAnyoneNoLongerManaging(t *testing.T) {
	w := newWorld(t)
	w.item(ledger.NewItem{Title: "副手的", OwnerBotID: ptr("dep")})
	if got := w.to(); got != "" {
		t.Fatal(got)
	}
	w.exec("UPDATE projects SET deputy_bot_id=NULL WHERE id='p1'")
	if got := w.sweep(); len(got) != 1 || got[0].to != "mgr" || !strings.Contains(got[0].text, "claim L1 --expect-version 2") {
		t.Fatalf("%+v", got)
	}
}

func TestRepeatRemindersEachGetTheirOwnRequestIDButARetryReusesItsOwn(t *testing.T) {
	w := newWorld(t)
	w.item(ledger.NewItem{Title: "卡住的", OwnerBotID: ptr("mgr"), DueAt: w.ago(0)})
	var crids []string
	delivered := func() string {
		got := w.sweep()
		if len(got) != 1 || got[0].to != "mgr" {
			t.Fatalf("one reminder to the manager: %+v", got)
		}
		crids = append(crids, got[0].crid)
		return got[0].crid
	}
	first := delivered()
	w.clock.Advance(31 * time.Minute)
	second := delivered()
	if second == first {
		t.Fatal("the second reminder reuses the first request id and is swallowed as a replay")
	}
	w.fail = errors.New("herdr is gone")
	w.clock.Advance(2*time.Hour + time.Minute)
	failedAttempt := w.sweep()
	if len(failedAttempt) != 1 {
		t.Fatalf("the third reminder is attempted: %+v", failedAttempt)
	}
	retry := w.sweep()
	if len(retry) != 1 || retry[0].crid != failedAttempt[0].crid {
		t.Fatalf("a retry of the same reminder must reuse its request id: %+v vs %+v", retry, failedAttempt)
	}
	w.fail = nil
	if got := delivered(); got != failedAttempt[0].crid {
		t.Fatalf("the delivered retry keeps the failed attempt's request id: %q vs %q", got, failedAttempt[0].crid)
	}
	seen := map[string]bool{}
	for _, c := range crids {
		if seen[c] {
			t.Fatalf("duplicate request id delivered: %v", crids)
		}
		seen[c] = true
	}
	if got := w.marks(); got != "1:1/due/3/1" {
		t.Fatal(got)
	}
}

func TestTheRunnerNeedsEveryPart(t *testing.T) {
	w := newWorld(t)
	for i, cut := range []func(*Deps){
		func(d *Deps) { d.Store = nil }, func(d *Deps) { d.Turns = nil }, func(d *Deps) { d.Deputies = nil }, func(d *Deps) { d.Alerts = nil }, func(d *Deps) { d.Clock = nil },
	} {
		d := w.d
		cut(&d)
		if r, err := New(d); err == nil || r != nil {
			t.Errorf("%d: %v", i, err)
		}
	}
}
