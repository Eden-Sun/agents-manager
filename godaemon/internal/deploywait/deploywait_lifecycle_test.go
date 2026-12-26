package deploywait

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	testLaterSHA = "fedcba9876543"
	testMuchLate = "2099-01-01T00:00:00.000Z"
)

func (r *rig) forget() {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	r.svc.cur = nil
}

func (r *rig) reloadFromFile() {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	r.svc.cur = r.svc.load(r.ctx)
}

func (r *rig) stale() time.Duration { return -time.Duration(StaleSecs+1) * time.Second }

func TestNowPleaseRelaxesOnlyThisDeployment(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	w := r.cur()
	if r.esc(id) {
		t.Fatal("4 分鐘：還沒放寬")
	}
	if _, err := r.svc.Escalate(r.ctx, "not-this-one", false); !isLcKind(err, ports.LcNotFound) {
		t.Fatalf("未知的等待 id 應回 not_found，得到 %v", err)
	}
	v, err := r.svc.Escalate(r.ctx, w.ID, false)
	if err != nil || v["user_escalated"] != true {
		t.Fatalf("escalate: %v %v", v, err)
	}
	if !r.esc(id) {
		t.Fatal("按了「現在換版」：這次部署的核准放寬")
	}

	outcome, err := store.CreateApproval(r.ctx, r.s, store.ApprovalRequest{
		Requester: "ops", Purpose: "restart", Scope: "AGM 核的", TargetCommit: strPtr("aaaaaaa1"), ExpiresAt: strPtr(r.clk.at(time.Hour)),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DecideApprovalFrom(r.ctx, r.s, outcome.Approval.ID, "pending", "approved", "AGM", nil, nil); err != nil {
		t.Fatal(err)
	}
	if r.esc(outcome.Approval.ID) {
		t.Fatal("別人的核准不受影響")
	}

	r.grant(id, testSHA, false)
	if r.cur().Phase != PhaseSwapping {
		t.Fatalf("phase = %s", r.cur().Phase)
	}
	if !r.esc(id) {
		t.Fatal("拿到窗口後複查：放寬還在")
	}
	r.refuse(id, testSHA, notIdle("alpha"))
	if !r.esc(id) {
		t.Fatal("同一次部署重試：放寬還在")
	}

	r.grant(id, testSHA, false)
	r.setCur(func(w *Wait) { w.Phase = PhaseDone })
	if r.esc(id) {
		t.Fatal("這次部署結束，放寬跟著結束")
	}
	r.setCur(func(w *Wait) { w.LastAttemptAt = r.clk.at(r.stale()) })
	fresh := r.waiting(testLaterSHA, 10*time.Second)
	r.refuse(fresh, testLaterSHA, notIdle("alpha"))
	n := r.cur()
	if n.ID == w.ID {
		t.Fatal("新的一次部署")
	}
	if n.UserEscalated {
		t.Fatal("新的一次部署不繼承使用者放寬")
	}
	if r.esc(fresh) {
		t.Fatal("下一次部署不繼承「現在換版」")
	}
}

func TestWaitForNowHidesTheNoticeWithoutRelaxingAnything(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	w := r.cur()
	v, err := r.svc.Dismiss(r.ctx, w.ID)
	if err != nil || v["dismissed"] != true {
		t.Fatalf("dismiss: %v %v", v, err)
	}
	if got := r.view().(map[string]any)["dismissed"]; got != true {
		t.Fatalf("/api/state 對得上：dismissed = %v", got)
	}
	if r.esc(id) {
		t.Fatal("先等不放寬")
	}
}

func TestTheNewDaemonReportsWhetherTheSwapLanded(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	r.grant(id, testSHA, false)
	wid := r.cur().ID
	r.forget()
	r.startup(testSHA[:7])
	w := r.cur()
	if w.ID != wid || w.Phase != PhaseDone {
		t.Fatalf("id %s phase %s, want %s done", w.ID, w.Phase, wid)
	}
	rows := r.inbox()
	if got := rows[len(rows)-1].Payload["deploy_wait"].(map[string]any)["phase"]; got != "done" {
		t.Fatalf("最後一則 phase = %v", got)
	}

	r.setCur(func(w *Wait) { w.Phase = PhaseSwapping })
	r.svc.mu.Lock()
	r.svc.save(r.ctx, r.svc.cur)
	r.svc.mu.Unlock()
	r.forget()
	r.startup("0000000")
	if got := r.cur().Phase; got != PhaseAbandoned {
		t.Fatalf("換版前的 SHA 與線上不符：phase = %s，want abandoned", got)
	}
}

func TestSaveReplacesTheFileAtomically(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	w := r.cur()
	w.Rev = 7
	r.svc.save(r.ctx, w)
	w.Rev = 8
	r.svc.save(r.ctx, w)
	raw, err := os.ReadFile(filepath.Join(r.dir, File))
	if err != nil {
		t.Fatal(err)
	}
	var back Wait
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Rev != 8 {
		t.Fatalf("讀回的是第二份：rev = %d", back.Rev)
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != File {
		t.Fatalf("不留暫存檔：%v", names)
	}
}

func TestACorruptStateFileIsKeptAsideAndLoggedNotSilentlyDropped(t *testing.T) {
	r := newRig(t)
	half := []byte(`{"commit":"abc`)
	path := filepath.Join(r.dir, File)
	if err := os.WriteFile(path, half, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	r.startup("abc")
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("壞檔不留在原名：%v", err)
	}
	asides, err := filepath.Glob(filepath.Join(r.dir, File+".corrupt-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(asides) != 1 {
		t.Fatalf("改名保留證據：%v", asides)
	}
	got, err := os.ReadFile(asides[0])
	if err != nil || !bytes.Equal(got, half) {
		t.Fatalf("內容等於原本那份半份：%q %v", got, err)
	}
	if r.cur() != nil {
		t.Fatal("壞檔不載入")
	}
	if !bytes.Contains(logs.Bytes(), []byte("corrupt")) {
		t.Fatalf("壞檔要記 log：%s", logs.String())
	}
}

func TestAnUnreadableStateFileIsNotOverwritten(t *testing.T) {
	r := newRig(t)
	path := filepath.Join(r.dir, File)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	r.startup("abc")
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		t.Fatalf("讀不了的不動它：%v %v", info, err)
	}
	if r.cur() != nil {
		t.Fatal("讀不了就不載入")
	}
}

func TestAWaitNobodyRetriesIsGivenUpAndSaysSoOnce(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	r.setCur(func(w *Wait) { w.LastAttemptAt = r.clk.at(r.stale()) })
	r.tick()
	r.tick()
	rows := r.inbox()
	if len(rows) != 2 {
		t.Fatalf("len = %d", len(rows))
	}
	if got := rows[1].Payload["deploy_wait"].(map[string]any)["phase"]; got != "abandoned" {
		t.Fatalf("phase = %v", got)
	}
}

func TestTheRecheckAfterTakingTheWindowKeepsTheUsersGoAhead(t *testing.T) {
	r := newRig(t)
	now := db.Now()
	r.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", now)
	r.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('busy','p','busy','claude','tok-busy',?)", now)
	r.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('busy','busy','running','working',?)", now)
	r.exec("INSERT INTO conversations (id,bot_id,created_at) VALUES ('busy','busy',?)", now)
	r.exec("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('busy','busy','busy','web','in_flight','ok',?)", now)

	d := maint.Deps{Store: r.s, Account: deployAccount{LocalAccountView: nil, svc: r.svc, st: r.s}}
	id := r.waiting(testSHA, 30*time.Second)
	acquire := func() error {
		_, err := d.Acquire(r.ctx, maint.AcquireRequest{Resource: "restart", Owner: testOwner, ApprovalID: id, Commit: strPtr(testSHA), TTLSecs: 900, RequireIdle: true})
		return err
	}
	recheck := func() map[string]any {
		t.Helper()
		owner := testOwner
		v, err := d.Safety(r.ctx, nil, &id, &owner)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := func(list any) map[string]any { return list.([]any)[0].(map[string]any) }

	refused := acquire()
	if refused == nil {
		t.Fatal("working 擋著，acquire 應拒絕")
	}
	r.refuse(id, testSHA, asConflict(refused))
	if got := recheck()["safe"]; got != false {
		t.Fatalf("沒放寬時 working 照擋：safe = %v", got)
	}

	if _, err := r.svc.Escalate(r.ctx, r.cur().ID, false); err != nil {
		t.Fatal(err)
	}
	if err := acquire(); err != nil {
		t.Fatalf("放寬後 acquire 應成功：%v", err)
	}
	r.grant(id, testSHA, false)
	if r.cur().Phase != PhaseSwapping {
		t.Fatalf("phase = %s", r.cur().Phase)
	}
	s := recheck()
	if s["safe"] != true || s["escalated"] != true {
		t.Fatalf("複查不能推翻 acquire 給的放寬：%v", s)
	}
	if first(s["working"])["bot_id"] != "busy" {
		t.Fatalf("working 還在，只是不擋：%v", s["working"])
	}

	r.exec("UPDATE turns SET delivery='pending', created_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id='busy'")
	s = recheck()
	if s["safe"] != false {
		t.Fatalf("放寬了，送達臨界區仍然要擋：%v", s)
	}
	if first(s["delivering"])["bot_id"] != "busy" {
		t.Fatalf("delivering：%v", s["delivering"])
	}
}

type deployAccount struct {
	ports.LocalAccountView
	svc *Service
	st  *db.CoreStore
}

func (a deployAccount) DeployUserEscalated(approvalID string) bool {
	ap, err := store.ApprovalByID(context.Background(), a.st, approvalID)
	return err == nil && ap != nil && a.svc.UserEscalatedFor(*ap)
}

func (a deployAccount) DeployUserInterruptCall(approvalID string) bool {
	ap, err := store.ApprovalByID(context.Background(), a.st, approvalID)
	return err == nil && ap != nil && a.svc.UserInterruptCallFor(*ap)
}

func asConflict(err error) error {
	var m *maint.Error
	if errors.As(err, &m) && m.Kind == "conflict" {
		return ports.NewLcConflict(m.Msg, m.Detail)
	}
	return err
}

func TestAbortCycleIsThrottledToAtMostOncePerThirtyMinutes(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	if len(r.inbox()) != 1 {
		t.Fatal("初次通知已等 4 分鐘")
	}
	wid := r.cur().ID

	r.grant(id, testSHA, false)
	rows := r.inbox()
	if len(rows) != 2 {
		t.Fatalf("len = %d", len(rows))
	}
	if want := "deploy_waiting:" + wid + ":2"; rows[1].Key != want {
		t.Fatalf("key %q want %q", rows[1].Key, want)
	}
	if rows[1].Payload["deploy_wait"].(map[string]any)["phase"] != "swapping" || rows[1].Payload["wake"] != false {
		t.Fatalf("swapping 且不叫醒：%v", rows[1].Payload)
	}

	r.refuse(id, testSHA, notIdle("alpha"))
	if r.cur().Phase != PhaseWaiting {
		t.Fatalf("交還後回 waiting，得到 %s", r.cur().Phase)
	}
	if len(r.inbox()) != 2 {
		t.Fatal("3a ABORT 交還不推 inbox")
	}

	r.grant(id, testSHA, false)
	if r.cur().Phase != PhaseSwapping {
		t.Fatalf("phase = %s", r.cur().Phase)
	}
	if len(r.inbox()) != 2 {
		t.Fatal("30 分鐘內再次拿到窗口被節流，不推 inbox")
	}
	r.refuse(id, testSHA, notIdle("alpha"))
	if len(r.inbox()) != 2 {
		t.Fatal("節流期間的交還也不推")
	}

	r.setCur(func(w *Wait) { w.SwapAnnouncedAt[testSHA] = r.clk.at(-1801 * time.Second) })
	r.grant(id, testSHA, false)
	rows = r.inbox()
	if len(rows) != 3 {
		t.Fatalf("滿 30 分鐘後可以再次發出 swapping 通知，len = %d", len(rows))
	}
	if want := "deploy_waiting:" + wid + ":3"; rows[2].Key != want {
		t.Fatalf("key %q want %q", rows[2].Key, want)
	}
	if rows[2].Payload["deploy_wait"].(map[string]any)["phase"] != "swapping" || rows[2].Payload["wake"] != false {
		t.Fatalf("第三則：%v", rows[2].Payload)
	}

	r.refuse(id, testSHA, notIdle("alpha"))
	const otherSHA = "1234567abcdef"
	r.grant(id, otherSHA, false)
	if n := len(r.inbox()); n != 4 {
		t.Fatalf("新 sha 不受前一顆的節流影響，len = %d", n)
	}
	r.refuse(id, otherSHA, notIdle("alpha"))
	r.grant(id, testSHA, false)
	if n := len(r.inbox()); n != 4 {
		t.Fatalf("換過其他 sha 也不能洗掉原 sha 的節流，len = %d", n)
	}
}

func TestAutoEscalationNotifiesOnceWithoutWake(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	if len(r.inbox()) != 1 {
		t.Fatal("初次通知已發出")
	}

	escalated := ports.NewLcConflict("not_idle", map[string]any{"escalates_at": nil, "safety": map[string]any{
		"working": []any{map[string]any{"bot_id": "b1", "name": "alpha", "is_supervisor": false}}, "escalated": true,
		"delivering": []any{}, "unreadable": []any{}, "held_leases": []any{},
	}})
	raced := ports.NewLcConflict("not_idle", map[string]any{"raced": true})
	r.refuse(id, testSHA, raced)
	before := r.cur()
	if before.AutoEscalated {
		t.Fatal("race 回覆不自動放寬")
	}
	if before.Blockers[0].Name != "alpha" {
		t.Fatal("沒有 safety 快照時保留最後一份名單")
	}
	if before.EscalatesAt == nil || *before.EscalatesAt != testETA {
		t.Fatalf("沒有 safety 快照時保留 ETA：%v", before.EscalatesAt)
	}
	if len(r.inbox()) != 1 {
		t.Fatal("race 回覆不是狀態轉換")
	}

	r.refuse(id, testSHA, escalated)
	rows := r.inbox()
	if len(rows) != 2 {
		t.Fatalf("自動放寬生效推一則，len = %d", len(rows))
	}
	if rows[1].Payload["deploy_wait"].(map[string]any)["auto_escalated"] != true {
		t.Fatalf("auto_escalated：%v", rows[1].Payload)
	}
	if rows[1].Payload["wake"] != false {
		t.Fatal("只記錄類的 deploy_waiting 不設 wake")
	}
	if text, _ := rows[1].Payload["text"].(string); !contains(text, "已自動放寬") {
		t.Fatalf("文字：%s", text)
	}

	for range 5 {
		r.refuse(id, testSHA, escalated)
	}
	if len(r.inbox()) != 2 {
		t.Fatal("自動放寬生效不重複推")
	}

	r.grant(id, testSHA, true)
	rows = r.inbox()
	if len(rows) != 3 {
		t.Fatalf("拿到窗口是下一個狀態轉換，len = %d", len(rows))
	}
	dw := rows[2].Payload["deploy_wait"].(map[string]any)
	if dw["phase"] != "swapping" || dw["auto_escalated"] != true {
		t.Fatalf("第三則：%v", dw)
	}
	if text, _ := rows[2].Payload["text"].(string); !contains(text, "已自動放寬") {
		t.Fatalf("文字：%s", text)
	}
	if rows[2].Payload["wake"] != false {
		t.Fatal("wake 應為 false")
	}
}

func TestUserDispatchActionsPushRecordsWithoutWake(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	if len(r.inbox()) != 1 {
		t.Fatal("初次通知")
	}
	wid := r.cur().ID

	if _, err := r.svc.Escalate(r.ctx, wid, false); err != nil {
		t.Fatal(err)
	}
	rows := r.inbox()
	if len(rows) != 2 {
		t.Fatalf("len = %d", len(rows))
	}
	if rows[1].Payload["deploy_wait"].(map[string]any)["user_escalated"] != true {
		t.Fatalf("user_escalated：%v", rows[1].Payload)
	}
	if rows[1].Payload["wake"] != false {
		t.Fatal("使用者操作不叫醒巡檢")
	}

	if _, err := r.svc.Dismiss(r.ctx, wid); err != nil {
		t.Fatal(err)
	}
	rows = r.inbox()
	if len(rows) != 3 {
		t.Fatalf("len = %d", len(rows))
	}
	if rows[2].Payload["deploy_wait"].(map[string]any)["dismissed"] != true {
		t.Fatalf("dismissed：%v", rows[2].Payload)
	}
	if rows[2].Payload["wake"] != false {
		t.Fatal("先等記錄不叫醒巡檢")
	}
}

func TestPendingFirstSurvivesReloadAndKeepsItsPayloadEvenAfterStateChanges(t *testing.T) {
	for _, wake := range []bool{false, true} {
		r := newRig(t)
		w := retryWait()
		if !wake {
			w.Blockers[0].Why = whyWorking
			eta := "2026-10-04T12:05:00.000Z"
			w.EscalatesAt = &eta
		}
		if got := evaluate(w, announceNone, "2026-10-04T12:03:00.000Z"); got != announceFirst {
			t.Fatalf("wake=%v: evaluate = %v", wake, got)
		}
		pending := w.PendingFirst
		if pending == nil || pending.Payload["wake"] != wake {
			t.Fatalf("wake=%v: pending payload %v", wake, pending)
		}
		r.svc.save(r.ctx, w)
		reloaded := r.svc.load(r.ctx)
		if !sameJSON(t, reloaded.PendingFirst, pending) {
			t.Fatalf("wake=%v: 重載後的待送通知不同", wake)
		}
		reloaded.Rev = 2
		reloaded.Blockers = []Blocker{}
		reloaded.UserEscalated = true
		r.svc.mu.Lock()
		r.svc.cur = reloaded
		r.svc.mu.Unlock()
		r.tickAt("2026-10-04T12:03:15.000Z")
		rows := r.inbox()
		if len(rows) != 1 || rows[0].Key != "deploy_waiting:retry-first-notice:1" || !sameJSON(t, rows[0].Payload, pending.Payload) {
			t.Fatalf("wake=%v: rows %v", wake, rows)
		}
		if r.cur().PendingFirst != nil || r.svc.load(r.ctx).PendingFirst != nil {
			t.Fatalf("wake=%v: 成功才將清除狀態落盤", wake)
		}

		r.svc.save(r.ctx, w)
		r.reloadFromFile()
		r.tickAt("2026-10-04T12:03:15.000Z")
		if again := r.inbox(); !sameJSON(t, again, rows) {
			t.Fatalf("wake=%v: 重送不多插：%v", wake, again)
		}
		if r.svc.load(r.ctx).PendingFirst != nil {
			t.Fatalf("wake=%v: 重送後待送通知清掉", wake)
		}
	}
}

func TestLegacyStateWithoutPendingFirstLoadsWithoutReannouncing(t *testing.T) {
	r := newRig(t)
	w := retryWait()
	notified := "2026-10-04T12:03:00.000Z"
	w.NotifiedAt = &notified
	w.Rev = 1
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "pending_first")
	raw, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, File), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r.reloadFromFile()
	if !sameJSON(t, r.cur(), w) {
		t.Fatalf("舊檔載入後內容不同：%+v", r.cur())
	}
	r.tickAt("2026-10-04T12:03:15.000Z")
	if rows := r.inbox(); len(rows) != 0 {
		t.Fatalf("舊檔沒有 pending，不重新叫醒巡檢：%v", rows)
	}
}

func TestAFailedLaterNoticeIsQueuedAndResentWithItsOwnRevAndPayload(t *testing.T) {
	t.Run("escalation", func(t *testing.T) {
		r := newRig(t)
		id := r.waiting(testSHA, 240*time.Second)
		r.refuse(id, testSHA, notIdle("alpha"))
		wid := r.cur().ID
		failDeployWaitingInserts(r)
		if _, err := r.svc.Escalate(r.ctx, wid, false); err != nil {
			t.Fatal(err)
		}
		if !r.cur().UserEscalated {
			t.Fatal("成功的使用者操作照樣生效，不回滾")
		}
		if len(r.inbox()) != 1 {
			t.Fatal("寫入失敗：inbox 還沒有")
		}
		if got, want := r.pendingKeys(), []string{"deploy_waiting:" + wid + ":2"}; !sameJSON(t, got, want) {
			t.Fatalf("待送通知落盤：%v", got)
		}
		outageNow := r.cur().LastAttemptAt
		r.tickAt(outageNow)
		if len(r.pendingKeys()) != 1 {
			t.Fatal("tick 重送還是失敗就保留")
		}

		healDeployWaitingInserts(r)
		r.reloadFromFile()
		r.tickAt(outageNow)
		rows := r.inbox()
		if len(rows) != 2 {
			t.Fatalf("len = %d: %v", len(rows), rows)
		}
		if rows[1].Key != "deploy_waiting:"+wid+":2" {
			t.Fatalf("同一個 event key：%q", rows[1].Key)
		}
		dw := rows[1].Payload["deploy_wait"].(map[string]any)
		if dw["rev"] != float64(2) || dw["user_escalated"] != true {
			t.Fatalf("內容是當時的狀態：%v", dw)
		}
		if rows[1].Payload["wake"] != false {
			t.Fatal("使用者操作不叫醒巡檢")
		}
		if len(r.pendingKeys()) != 0 {
			t.Fatal("送達才清")
		}
		r.tickAt(outageNow)
		if n := len(r.inbox()); n != 2 {
			t.Fatalf("重複 tick 不會多插一筆：%d", n)
		}
	})

	t.Run("done after restart", func(t *testing.T) {
		r := newRig(t)
		id := r.waiting(testSHA, 240*time.Second)
		r.refuse(id, testSHA, notIdle("alpha"))
		wid := r.cur().ID
		r.grant(id, testSHA, false)
		if len(r.inbox()) != 2 {
			t.Fatal("拿到窗口那則先正常送出")
		}
		failDeployWaitingInserts(r)
		r.forget()
		r.startup(testSHA[:7])
		if r.cur().Phase != PhaseDone {
			t.Fatalf("phase = %s", r.cur().Phase)
		}
		if got, want := r.pendingKeys(), []string{"deploy_waiting:" + wid + ":3"}; !sameJSON(t, got, want) {
			t.Fatalf("pending = %v", got)
		}
		r.tickAt(testMuchLate)
		if r.cur() == nil || len(r.pendingKeys()) != 1 {
			t.Fatal("還有待送的，等待記錄不能因為過期被清掉")
		}

		healDeployWaitingInserts(r)
		r.reloadFromFile()
		r.tickAt(testMuchLate)
		rows := r.inbox()
		if len(rows) != 3 || rows[2].Key != "deploy_waiting:"+wid+":3" {
			t.Fatalf("rows %v", r.keys(rows))
		}
		if rows[2].Payload["deploy_wait"].(map[string]any)["phase"] != "done" {
			t.Fatalf("phase：%v", rows[2].Payload)
		}
		if rows[2].Payload["deploy_wait"].(map[string]any)["rev"] != float64(3) {
			t.Fatalf("rev：%v", rows[2].Payload)
		}
		if len(r.pendingKeys()) != 0 {
			t.Fatal("pending 清空")
		}
		if r.cur() != nil {
			t.Fatal("送達後、過期的結束記錄照常清掉")
		}
	})

	t.Run("abandoned", func(t *testing.T) {
		r := newRig(t)
		id := r.waiting(testSHA, 240*time.Second)
		r.refuse(id, testSHA, notIdle("alpha"))
		wid := r.cur().ID
		r.setCur(func(w *Wait) { w.LastAttemptAt = "2026-10-04T12:00:00.000Z" })
		failDeployWaitingInserts(r)
		r.tickAt("2026-10-04T13:00:00.000Z")
		if got, want := r.pendingKeys(), []string{"deploy_waiting:" + wid + ":2"}; !sameJSON(t, got, want) {
			t.Fatalf("放棄的那則排隊：%v", got)
		}
		if len(r.inbox()) != 1 {
			t.Fatal("len")
		}
		r.tickAt(testMuchLate)
		if r.cur() == nil {
			t.Fatal("待送的放棄通知還在，不清")
		}

		healDeployWaitingInserts(r)
		r.reloadFromFile()
		r.tickAt(testMuchLate)
		rows := r.inbox()
		if len(rows) != 2 || rows[1].Key != "deploy_waiting:"+wid+":2" {
			t.Fatalf("rows %v", r.keys(rows))
		}
		if rows[1].Payload["deploy_wait"].(map[string]any)["phase"] != "abandoned" {
			t.Fatalf("phase：%v", rows[1].Payload)
		}
		if len(r.pendingKeys()) != 0 || r.cur() != nil {
			t.Fatal("送達後清掉")
		}
	})
}

func TestALaterNoticeDoesNotOvertakeOneThatFailed(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	r.refuse(id, testSHA, notIdle("alpha"))
	wid := r.cur().ID
	failDeployWaitingInserts(r)
	if _, err := r.svc.Escalate(r.ctx, wid, false); err != nil {
		t.Fatal(err)
	}
	r.grant(id, testSHA, false)
	if got, want := r.pendingKeys(), []string{"deploy_waiting:" + wid + ":2", "deploy_waiting:" + wid + ":3"}; !sameJSON(t, got, want) {
		t.Fatalf("pending = %v", got)
	}

	healDeployWaitingInserts(r)
	r.reloadFromFile()
	r.tickAt(r.cur().LastAttemptAt)
	rows := r.inbox()
	if got, want := r.keys(rows), []string{"deploy_waiting:" + wid + ":1", "deploy_waiting:" + wid + ":2", "deploy_waiting:" + wid + ":3"}; !sameJSON(t, got, want) {
		t.Fatalf("keys = %v", got)
	}
	if rows[1].Payload["deploy_wait"].(map[string]any)["phase"] != "waiting" || rows[1].Payload["deploy_wait"].(map[string]any)["user_escalated"] != true {
		t.Fatalf("rev 2 送的是當時的內容：%v", rows[1].Payload)
	}
	if rows[2].Payload["deploy_wait"].(map[string]any)["phase"] != "swapping" {
		t.Fatalf("rev 3：%v", rows[2].Payload)
	}
}

func isLcKind(err error, kind ports.LcErrorKind) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == kind
}

func strPtr(s string) *string { return &s }

func contains(s, sub string) bool { return bytes.Contains([]byte(s), []byte(sub)) }

func TestLiveCallBlockerRequiresExplicitInterruptCall(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 240*time.Second)
	busy := ports.NewLcConflict("busy", map[string]any{
		"reason": "not_idle",
		"safety": map[string]any{
			"safe":      false,
			"escalated": true,
			"calls":     []any{map[string]any{"bot_id": "b-call", "name": "voice-bot"}},
		},
	})
	r.refuse(id, testSHA, busy)
	w := r.cur()
	if len(w.Blockers) != 1 || w.Blockers[0].Why != whyCall || w.Blockers[0].Name != "voice-bot" {
		t.Fatalf("blockers = %+v, want call/voice-bot", w.Blockers)
	}
	if ClearsItself(w) {
		t.Fatal("a live call blocker must not clear itself")
	}
	if _, err := r.svc.Escalate(r.ctx, w.ID, false); err != nil {
		t.Fatal(err)
	}
	ap, err := store.ApprovalByID(r.ctx, r.s, id)
	if err != nil || ap == nil {
		t.Fatalf("approval: %v %v", ap, err)
	}
	if r.svc.UserInterruptCallFor(*ap) {
		t.Fatal("escalate without interrupt_call must not allow interrupting a live call")
	}
	v, err := r.svc.Escalate(r.ctx, w.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if v["interrupt_call"] != true {
		t.Fatalf("view interrupt_call = %v, want true", v["interrupt_call"])
	}
	if !r.svc.UserInterruptCallFor(*ap) {
		t.Fatal("escalate with interrupt_call=true must allow interrupting the call")
	}

	refusedWith := func(calls []any) {
		r.refuse(id, testSHA, ports.NewLcConflict("busy", map[string]any{"reason": "not_idle", "safety": map[string]any{
			"safe": false, "call_interrupt_allowed": true, "calls": calls,
			"delivering": []any{map[string]any{"bot_id": "b-typing", "name": "typing-bot"}},
		}}))
	}
	refusedWith([]any{map[string]any{"bot_id": "b-call", "name": "voice-bot"}})
	if b := r.cur().Blockers; len(b) != 1 || b[0].Why != whyDelivering || !r.svc.UserInterruptCallFor(*ap) {
		t.Fatalf("a call the user gave up is no blocker and the consent stays: %+v", b)
	}
	refusedWith(nil)
	if r.svc.UserInterruptCallFor(*ap) || !r.svc.UserEscalatedFor(*ap) {
		t.Fatal("the consent ends with that call; the next call must be asked about again")
	}
}
