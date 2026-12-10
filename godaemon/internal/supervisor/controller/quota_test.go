package controller

import (
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func (e *env) parked(bot, resumeAt, updatedAt string) string {
	e.t.Helper()
	a := e.assign(db.NewULID(), bot, "做 X")
	e.exec("UPDATE supervisor_assignments SET status='quota_blocked', resume_at=?, updated_at=? WHERE id=?", resumeAt, updatedAt, a.ID)
	return a.ID
}

func (e *env) statusOf(id string) (string, int64) {
	a := e.get(id)
	return a.Status, a.QuotaRetries
}

func hitUntil(until *string) *quota.LimitHit {
	return &quota.LimitHit{Message: "You've hit your usage limit.", Until: until, At: db.Now()}
}

func secsFromNow(e *env, iso string) int64 {
	t, ok := parseTS(iso)
	if !ok {
		e.t.Fatalf("bad ts %q", iso)
	}
	return int64(t.Sub(e.c.now()).Seconds())
}

func TestAnAssignmentHittingQuotaIsParked(t *testing.T) {
	e := newEnv(t, "")
	a := e.assign("plain", "w1", "做 X")
	e.c.parkQuota(e.ctx, a, quota.LimitHit{Message: "You've reached your limit", Until: sp("2999-01-07T00:00:00Z"), At: db.Now()}, "turn")
	if e.get(a.ID).Status != "quota_blocked" {
		t.Fatal("parked")
	}
}

func TestADispatchThatCannotReadTheTargetsQuotaHoldsInsteadOfSending(t *testing.T) {
	e := newEnv(t, "")
	a := e.assign("crid-197", "w1", "做 X")
	e.quota.hitErr["w1"] = errBoom
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Status != "queued" || r.Attempts != 0 || r.TurnID != nil || r.NextAttemptAt == nil || r.Error == nil || !strings.Contains(*r.Error, "limit") || e.turns.promptCount() != 0 {
		t.Fatalf("不送、不花重試、hold 住: %+v %v", r, r.Error)
	}
	delete(e.quota.hitErr, "w1")
	e.quota.setHit("w1", hitUntil(sp("2999-01-01T00:00:00Z")))
	e.set(a.ID, "next_attempt_at=?", nil)
	e.c.Dispatch(e.ctx, a.ID)
	if s, _ := e.statusOf(a.ID); s != "quota_blocked" {
		t.Fatal("讀得到了：照撞限停下")
	}
}

func TestAResumeThatCannotReadTheTargetsQuotaStaysParked(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2020-01-01T00:00:00Z", db.Now())
	e.quota.hitErr["w1"] = errBoom
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s != "quota_blocked" || n != 0 {
		t.Fatal("不重送、不算次數")
	}
	delete(e.quota.hitErr, "w1")
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s == "quota_blocked" || n != 1 {
		t.Fatalf("讀得到了：照常重送 %s %d", s, n)
	}
}

func TestABackfillThatCannotReadABotSkipsItAndReportsTheError(t *testing.T) {
	e := newEnv(t, "")
	e.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p-remote','/tmp','r','mac_builder',?)", db.Now())
	e.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES ('b-remote','p-remote','b-remote','claude','cc9','t',?)", db.Now())
	e.parked("w1", "2999-01-01T00:00:00Z", "2026-09-16T00:00:01Z")
	e.parked("b-remote", "2999-01-01T00:00:00Z", "2026-09-16T00:00:01Z")
	e.quota.identErr = errBoom
	if err := e.c.BackfillQuotaLimits(e.ctx, "local", nil); err == nil || len(e.quota.seeded) != 0 {
		t.Fatalf("讀不到的那一件先跳過、這一輪不算回填完: %v %v", err, e.quota.seeded)
	}
	e.quota.identErr = nil
	if err := e.c.BackfillQuotaLimits(e.ctx, "local", nil); err != nil {
		t.Fatal(err)
	}
	if len(e.quota.seeded) != 1 || e.quota.seeded[0].Base != "claude:cc0" || e.quota.seeded[0].Host != "local" {
		t.Fatalf("本機的補回去、遠端的不歸本機: %+v", e.quota.seeded)
	}
}

func TestARestartDoesNotResendWhileTheParkedTimeIsStillInTheFuture(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2999-01-01T00:00:00Z", db.Now())
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s != "quota_blocked" || n != 0 {
		t.Fatal("時間沒到就不動它")
	}
}

func TestAParkedAssignmentWhoseTimeHasPassedIsSentAgain(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2020-01-01T00:00:00Z", db.Now())
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s == "quota_blocked" || n != 1 {
		t.Fatalf("%s %d", s, n)
	}
}

func TestTheBackfillKeepsEveryLiveResumeAtAndSkipsTheExpiredOnes(t *testing.T) {
	e := newEnv(t, "")
	e.parked("w1", "2999-01-02T00:00:00Z", "2026-09-16T00:00:01Z")
	e.parked("w1", "2999-01-01T00:00:00Z", "2026-09-16T00:00:02Z")
	e.parked("w1", "2020-01-01T00:00:00Z", "2026-09-16T00:00:03Z")
	e.parked("w2", "2020-01-01T00:00:00Z", "2026-09-16T00:00:04Z")
	if err := e.c.BackfillQuotaLimits(e.ctx, "local", nil); err != nil {
		t.Fatal(err)
	}
	var untils []string
	for _, s := range e.quota.seeded {
		untils = append(untils, s.Until)
	}
	if strings.Join(untils, ",") != "2999-01-02T00:00:00Z,2999-01-01T00:00:00Z" {
		t.Fatalf("oldest first, expired skipped (the quota store keeps the latest): %v", untils)
	}
}

func TestAClearAfterParkingReleasesTheAssignmentEarlyAndAnOlderOneDoesNot(t *testing.T) {
	e := newEnv(t, "")
	parkedAt := isoAt(e.c.now().Add(-10 * time.Minute))
	id := e.parked("w1", "2999-01-01T00:00:00Z", parkedAt)
	e.quota.cleared["w1"] = e.c.now()
	e.set(id, "updated_at=?", isoAt(e.c.now().Add(time.Minute)))
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s != "quota_blocked" || n != 0 {
		t.Fatal("park 之前的成功回合不是額度回來的證據")
	}
	e.set(id, "updated_at=?", parkedAt)
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s == "quota_blocked" || n != 1 {
		t.Fatal("清掉撞限的成功回合就是額度回來了")
	}
}

func TestAClearOnAnotherAccountDoesNotReleaseIt(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2999-01-01T00:00:00Z", isoAt(e.c.now().Add(-10*time.Minute)))
	e.quota.cleared["w2"] = e.c.now()
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s != "quota_blocked" || n != 0 {
		t.Fatal("another account")
	}
}

func TestADueAssignmentStillBlockedIsCountedAndItsWaitIsCapped(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2020-01-01T00:00:00Z", db.Now())
	e.quota.setHit("w1", hitUntil(sp(isoAt(e.c.now().Add(72*time.Hour)))))
	e.c.ResumeQuotaBlocked(e.ctx)
	a := e.get(id)
	if a.Status != "quota_blocked" || a.QuotaRetries != 1 {
		t.Fatal("還在擋：留著，但算一次")
	}
	wait := secsFromNow(e, *a.ResumeAt)
	if wait > maxQuotaWaitSecs || wait < quotaRecheckSecs-60 || wait > quotaRecheckSecs+60 {
		t.Fatalf("超過上限改 15 分鐘後再問：%d", wait)
	}
}

func TestATimelessHitRunsOutOfRetriesAndGoesToReview(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2020-01-01T00:00:00Z", db.Now())
	e.quota.setHit("w1", hitUntil(nil))
	e.c.ResumeQuotaBlocked(e.ctx)
	a := e.get(id)
	if a.Status != "quota_blocked" || a.QuotaRetries != 1 {
		t.Fatal("counted")
	}
	if w := secsFromNow(e, *a.ResumeAt); w < quotaBlindWaitSecs-60 || w > quotaBlindWaitSecs+60 {
		t.Fatalf("blind wait %d", w)
	}
	e.exec("UPDATE supervisor_assignments SET resume_at='2020-01-01T00:00:00Z', quota_retries=? WHERE id=?", maxQuotaRetries-1, id)
	e.c.ResumeQuotaBlocked(e.ctx)
	a = e.get(id)
	if a.Status != "awaiting_review" || a.TurnStatus == nil || *a.TurnStatus != "quota_exhausted" {
		t.Fatalf("次數用完不再自己等: %+v", a)
	}
}

func TestTheBackfillSkipsRowsParkedByThisProcess(t *testing.T) {
	e := newEnv(t, "")
	e.parked("w1", "2999-01-01T00:00:00Z", "2026-09-16T00:00:01Z")
	e.parked("w2", "2999-01-01T00:00:00Z", isoAt(e.c.now().Add(time.Minute)))
	start := e.c.now()
	if err := e.c.BackfillQuotaLimits(e.ctx, "local", &start); err != nil {
		t.Fatal(err)
	}
	if len(e.quota.seeded) != 1 {
		t.Fatalf("這個行程裡才停下的交辦不回填: %+v", e.quota.seeded)
	}
}

func TestTheBackfillKeepsTheBannersBucket(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2999-01-01T00:00:00Z", "2026-09-16T00:00:01Z")
	e.set(id, "error=?", "帳號撞到用量上限（turn）：You've hit your session limit · resets 4pm")
	if err := e.c.BackfillQuotaLimits(e.ctx, "local", nil); err != nil {
		t.Fatal(err)
	}
	if len(e.quota.seeded) != 1 || e.quota.seeded[0].Bucket == nil || *e.quota.seeded[0].Bucket != "five_hour" {
		t.Fatalf("%+v", e.quota.seeded)
	}
}

const fableBanner = "You've reached your Fable limit. Run /usage-credits to continue or switch models with /model."

func TestAnOpusAssignmentParkedOnAFableBannerIsReleased(t *testing.T) {
	e := newEnv(t, "")
	e.quota.models["w1"] = "fable"
	e.quota.models["w2"] = "opus"
	opus := e.parked("w2", "2999-01-01T00:00:00Z", db.Now())
	fable := e.parked("w1", "2999-01-01T00:00:00Z", db.Now())
	e.exec("UPDATE supervisor_assignments SET error=?", "帳號撞到用量上限（turn）："+fableBanner)
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(opus); s == "quota_blocked" || n != 1 {
		t.Fatal("Fable 桶的等待不是跑 opus 的這件的")
	}
	if s, n := e.statusOf(fable); s != "quota_blocked" || n != 0 {
		t.Fatal("跑 Fable 的照舊等")
	}
}

func TestBackfillThenResumeLeavesTheStillBlockedAssignmentParked(t *testing.T) {
	e := newEnv(t, "")
	id := e.parked("w1", "2999-01-01T00:00:00Z", db.Now())
	if err := e.c.BackfillQuotaLimits(e.ctx, "local", nil); err != nil {
		t.Fatal(err)
	}
	e.quota.setHit("w1", hitUntil(sp(e.quota.seeded[0].Until)))
	e.c.ResumeQuotaBlocked(e.ctx)
	if s, n := e.statusOf(id); s != "quota_blocked" || n != 0 {
		t.Fatal("still parked")
	}
}
