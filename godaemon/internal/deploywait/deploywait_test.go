package deploywait

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/swapwindow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	testOwner = "daemon-update-kick"
	testSHA   = "abcdef1234567"
	testETA   = "2026-10-04T12:30:00.000Z"
)

var testActor = deploynow.DaemonSwapActor

type clock struct{ now time.Time }

func useClock(t *testing.T, at time.Time) *clock {
	t.Helper()
	c := &clock{now: at}
	restore := db.SetNowFunc(func() time.Time { return c.now })
	t.Cleanup(restore)
	return c
}

func (c *clock) at(d time.Duration) string {
	return c.now.Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
}

const deployWaitFaultSeed = "CREATE TABLE deploy_wait_fault (id INTEGER PRIMARY KEY); " +
	"CREATE TRIGGER deploy_wait_inbox_fault BEFORE INSERT ON supervisor_inbox WHEN NEW.kind = 'deploy_waiting' AND EXISTS (SELECT 1 FROM deploy_wait_fault) " +
	"BEGIN SELECT RAISE(ABORT, 'injected transient inbox failure'); END;"

func shadowStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type rig struct {
	t   *testing.T
	ctx context.Context
	s   *db.CoreStore
	clk *clock
	dir string
	svc *Service
	ev  []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	s := shadowStore(t, deployWaitFaultSeed)
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, ctx: ctx, s: s, clk: useClock(t, time.Date(2026, 10, 4, 12, 4, 0, 0, time.UTC)), dir: t.TempDir()}
	r.svc = &Service{Store: s, FS: localfs.New(), DataDir: r.dir, Emit: func(kind string, _ map[string]any) { r.ev = append(r.ev, kind) }}
	return r
}

func (r *rig) exec(stmt string, args ...any) {
	r.t.Helper()
	if err := r.s.Write(r.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(r.ctx, stmt, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) waiting(commit string, ago time.Duration) string {
	r.t.Helper()
	id, err := swapwindow.ApprovalFor(r.ctx, r.s, testOwner, commit, testActor, "")
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec("UPDATE supervisor_approvals SET decided_at = ? WHERE id = ?", r.clk.at(-ago), id)
	return id
}

func (r *rig) observe(id, commit string, auto bool, refused error) {
	r.t.Helper()
	r.svc.Observe(r.ctx, testOwner, id, commit, auto, refused)
}

func (r *rig) grant(id, commit string, auto bool) { r.observe(id, commit, auto, nil) }

func (r *rig) refuse(id, commit string, err error) { r.observe(id, commit, false, err) }

func (r *rig) tick() { r.svc.tickAt(r.ctx, db.Now()) }

func (r *rig) tickAt(now string) { r.svc.tickAt(r.ctx, now) }

func (r *rig) cur() *Wait {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if r.svc.cur == nil {
		return nil
	}
	w := r.svc.cur.clone()
	return &w
}

func (r *rig) setCur(f func(*Wait)) {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	f(r.svc.cur)
}

type inboxRow struct {
	Key     string
	Payload map[string]any
}

func (r *rig) inbox() []inboxRow {
	r.t.Helper()
	var rows []inboxRow
	if err := r.s.Read(func(q db.CoreConn) error {
		res, err := q.QueryContext(r.ctx, "SELECT event_key, payload_json FROM supervisor_inbox WHERE kind = 'deploy_waiting' ORDER BY rowid")
		if err != nil {
			return err
		}
		defer res.Close()
		for res.Next() {
			var key, payload string
			if err := res.Scan(&key, &payload); err != nil {
				return err
			}
			var p map[string]any
			if err := json.Unmarshal([]byte(payload), &p); err != nil {
				return err
			}
			rows = append(rows, inboxRow{Key: key, Payload: p})
		}
		return res.Err()
	}); err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *rig) keys(rows []inboxRow) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Key)
	}
	return out
}

func (r *rig) pendingKeys() []string {
	w := r.svc.load(r.ctx)
	if w == nil {
		return nil
	}
	var out []string
	for _, p := range w.PendingEvents {
		out = append(out, p.Key)
	}
	return out
}

func (r *rig) approval(id string) *store.Approval {
	r.t.Helper()
	a, err := store.ApprovalByID(r.ctx, r.s, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

func (r *rig) esc(id string) bool {
	r.t.Helper()
	a := r.approval(id)
	return a != nil && r.svc.UserEscalatedFor(*a)
}

func (r *rig) view() any { return r.svc.View() }

func (r *rig) startup(runningSHA string) {
	r.t.Helper()
	r.svc.RunningSHA = runningSHA
	if err := r.svc.Startup(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

func notIdle(working ...string) *ports.LcError {
	w := make([]any, 0, len(working))
	for i, name := range working {
		w = append(w, map[string]any{"bot_id": "b" + string(rune('1'+i)), "name": name, "is_supervisor": false})
	}
	return ports.NewLcConflict("not_idle", map[string]any{
		"escalates_at": testETA,
		"safety":       map[string]any{"working": w, "delivering": []any{}, "unreadable": []any{}, "held_leases": []any{}},
	})
}

func delivering(name, escalates string) *ports.LcError {
	return ports.NewLcConflict("not_idle", map[string]any{
		"escalates_at": escalates,
		"safety":       map[string]any{"working": []any{}, "delivering": []any{map[string]any{"bot_id": "d1", "name": name}}, "unreadable": []any{}, "held_leases": []any{}},
	})
}

func sameJSON(t *testing.T, got, want any) bool {
	t.Helper()
	norm := func(v any) any {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var out any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return reflect.DeepEqual(norm(got), norm(want))
}

func retryWait() *Wait {
	bot := "delivering"
	return &Wait{
		ID: "retry-first-notice", Owner: testOwner, ApprovalID: "approval", Commit: testSHA,
		Since: "2026-10-04T12:00:00.000Z", LastAttemptAt: "2026-10-04T12:03:00.000Z",
		Blockers: []Blocker{{BotID: &bot, Name: "alpha", Why: whyDelivering}},
		Phase:    PhaseWaiting, SwapAnnouncedAt: map[string]string{},
	}
}

func failDeployWaitingInserts(r *rig) {
	r.exec("INSERT INTO deploy_wait_fault (id) VALUES (1)")
}

func healDeployWaitingInserts(r *rig) {
	r.exec("DELETE FROM deploy_wait_fault")
}

func TestTheNoticeGoesOutAtThreeMinutesAndOnlyChangesUpdateIt(t *testing.T) {
	t0 := "2026-10-04T12:00:00.000Z"
	w := &Wait{
		ID: "w", Owner: testOwner, ApprovalID: "a", Commit: testSHA, Since: t0, LastAttemptAt: t0,
		Phase: PhaseWaiting, SwapAnnouncedAt: map[string]string{},
	}
	if got := evaluate(w, announceNone, "2026-10-04T12:02:59.000Z"); got != announceNone {
		t.Fatalf("2 分 59 秒還不通知，得到 %v", got)
	}
	if got := evaluate(w, announceNone, "2026-10-04T12:03:00.000Z"); got != announceFirst {
		t.Fatalf("滿 3 分鐘通知，得到 %v", got)
	}
	if got := evaluate(w, announceNone, "2026-10-04T12:03:15.000Z"); got != announceNone {
		t.Fatalf("同一次部署不再通知，得到 %v", got)
	}
	if got := evaluate(w, announceNone, "2026-10-04T12:20:00.000Z"); got != announceNone {
		t.Fatalf("同一次部署不再通知（12:20），得到 %v", got)
	}
	if got := evaluate(w, announceSwapping, "2026-10-04T12:20:15.000Z"); got != announceSwapping {
		t.Fatalf("狀態轉換才更新，得到 %v", got)
	}
	if w.Rev != 2 {
		t.Fatalf("rev 應為 2（首次通知 +1、狀態轉換 +1），得到 %d", w.Rev)
	}
	done := &Wait{Phase: PhaseSwapping, Since: t0, LastAttemptAt: t0, Owner: testOwner, ID: "w", SwapAnnouncedAt: map[string]string{}}
	if got := evaluate(done, announceSwapping, "2026-10-04T12:30:00.000Z"); got != announceNone {
		t.Fatalf("還沒通知就拿到窗口：不必告訴使用者，得到 %v", got)
	}
}

func TestAWaitUnderThreeMinutesSaysNothingAndOneOverSaysItOnce(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 120*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	if rows := r.inbox(); len(rows) != 0 {
		t.Fatalf("2 分鐘：不通知，得到 %v", rows)
	}
	if v := r.view(); v != nil {
		t.Fatalf("/api/state 也還沒有，得到 %v", v)
	}
	first := r.cur().ID

	r.exec("UPDATE supervisor_approvals SET decided_at = ? WHERE id = ?", r.clk.at(-240*time.Second), id)
	r.refuse(id, testSHA, notIdle("alpha"))
	rows := r.inbox()
	if len(rows) != 1 {
		t.Fatalf("4 分鐘應通知一則，得到 %d 則", len(rows))
	}
	if want := "deploy_waiting:" + first + ":1"; rows[0].Key != want {
		t.Fatalf("同一次部署、同一個 id：key %q，want %q", rows[0].Key, want)
	}
	text, _ := rows[0].Payload["text"].(string)
	for _, s := range []string{"abcdef12", "alpha", "4 分鐘", testETA} {
		if !strings.Contains(text, s) {
			t.Fatalf("通知文字應含 %q，實際：%s", s, text)
		}
	}
	if v := r.view().(map[string]any); v["blockers"].([]Blocker)[0].Name != "alpha" {
		t.Fatalf("web 名單應是 alpha：%v", v["blockers"])
	}
	if rows[0].Payload["wake"] != false {
		t.Fatalf("只有 working 擋著、放寬已排定：自己會好，只記錄不叫醒，得到 wake=%v", rows[0].Payload["wake"])
	}

	for range 10 {
		r.refuse(id, testSHA, notIdle("alpha"))
		r.tick()
	}
	if n := len(r.inbox()); n != 1 {
		t.Fatalf("同一次部署只通知一次，得到 %d 則", n)
	}

	r.refuse(id, testSHA, notIdle("bravo"))
	if n := len(r.inbox()); n != 1 {
		t.Fatalf("換人擋不推 inbox，得到 %d 則", n)
	}
	if v := r.view().(map[string]any); v["blockers"].([]Blocker)[0].Name != "bravo" {
		t.Fatalf("即時名單在 web header 對得上：%v", v["blockers"])
	}

	const nextSHA = "1234567abcdef"
	next := r.waiting(nextSHA, 0)
	r.grant(next, nextSHA, false)
	rows = r.inbox()
	if got, want := r.keys(rows), []string{"deploy_waiting:" + first + ":1", "deploy_waiting:" + first + ":2"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	dw := rows[1].Payload["deploy_wait"].(map[string]any)
	if dw["phase"] != "swapping" || dw["commit"] != nextSHA {
		t.Fatalf("換核准後應是 swapping 於 %s：%v", nextSHA, dw)
	}
	if rows[1].Payload["wake"] != false {
		t.Fatalf("拿到窗口等只記錄不叫醒，得到 %v", rows[1].Payload["wake"])
	}
	if secs := maint.WaitedSecs(r.cur().Since, db.Now()); secs < 240 {
		t.Fatalf("換核准不歸零：等了 %d 秒", secs)
	}
}

func TestAFailedFirstInboxInsertIsRetriedOnTheNextTickWithTheSameKeyAndWake(t *testing.T) {
	r := newRig(t)
	t3 := "2026-10-04T12:03:00.000Z"
	r.svc.mu.Lock()
	r.svc.cur = retryWait()
	r.svc.mu.Unlock()
	failDeployWaitingInserts(r)

	r.tickAt(t3)
	if rows := r.inbox(); len(rows) != 0 {
		t.Fatalf("第一次 insert 由 trigger 擋下，得到 %v", rows)
	}
	if got := r.cur().NotifiedAt; got == nil || *got != t3 {
		t.Fatalf("首次通知狀態已保存，notified_at = %v", got)
	}
	if loaded := r.svc.load(r.ctx); loaded == nil || loaded.PendingFirst == nil {
		t.Fatal("失敗時保留待送通知於狀態檔")
	}

	healDeployWaitingInserts(r)
	r.tickAt(t3)
	rows := r.inbox()
	if len(rows) != 1 {
		t.Fatalf("下一拍補上，event key 冪等：%v", rows)
	}
	if rows[0].Key != "deploy_waiting:retry-first-notice:1" {
		t.Fatalf("key = %q", rows[0].Key)
	}
	if rows[0].Payload["wake"] != true {
		t.Fatalf("送達臨界區仍需叫醒巡檢，得到 wake=%v", rows[0].Payload["wake"])
	}
	r.tickAt(t3)
	if n := len(r.inbox()); n != 1 {
		t.Fatalf("重複 tick 不會多插一筆，得到 %d 則", n)
	}
}

func TestTheFirstNoticeWakesAGMOnlyWhenWaitingWillNotClearItself(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"working 會自己好，只記錄", notIdle("alpha"), false},
		{"送達中擋著要人看", delivering("dora", testETA), true},
		{"沒有排定放寬時仍叫醒", ports.NewLcConflict("not_idle", map[string]any{
			"escalates_at": nil,
			"safety":       map[string]any{"working": []any{map[string]any{"bot_id": "b1", "name": "alpha"}}, "delivering": []any{}, "unreadable": []any{}, "held_leases": []any{}},
		}), true},
		{"別人的租約擋著要人看", ports.NewLcConflict("not_idle", map[string]any{
			"escalates_at": testETA,
			"safety": map[string]any{"working": []any{map[string]any{"bot_id": "b1", "name": "alpha"}}, "delivering": []any{}, "unreadable": []any{},
				"held_leases": []any{map[string]any{"owner": "someone", "own": false}}},
		}), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			id := r.waiting(testSHA, 240*time.Second)
			r.refuse(id, testSHA, c.err)
			rows := r.inbox()
			if len(rows) != 1 {
				t.Fatalf("inbox 照記：%v", rows)
			}
			if rows[0].Payload["wake"] != c.want {
				t.Fatalf("wake = %v, want %v", rows[0].Payload["wake"], c.want)
			}
		})
	}
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	if v := r.view().(map[string]any); v["blockers"].([]Blocker)[0].Name != "alpha" {
		t.Fatalf("web header 照常看得到：%v", v["blockers"])
	}
}
