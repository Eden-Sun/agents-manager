package maint

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func approvedAgo(t *testing.T, s *db.CoreStore, requester, purpose string, mins int64) string {
	t.Helper()
	id := approvedFor(t, s, requester, purpose)
	execSQL(t, s, "UPDATE supervisor_approvals SET decided_at=? WHERE id=?", db.IsoIn(-mins*60), id)
	return id
}

func thinkingBotFor(t *testing.T, s *db.CoreStore, id string) {
	t.Helper()
	seedBotFor(t, s, id)
	now := db.Now()
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,'running','working',?)", id, id, now)
	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", id, id, now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES (?,?,?,'web','in_flight','ok',?)", id, id, id, now)
}

func safetyOf(t *testing.T, s *db.CoreStore, approval, owner *string) map[string]any {
	t.Helper()
	out, err := deps(s).Safety(context.Background(), nil, approval, owner)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func rowsOf(v any) []map[string]any {
	rows, _ := v.([]map[string]any)
	return rows
}

func strOf(p any) string {
	switch v := p.(type) {
	case string:
		return v
	case *string:
		return deref(v)
	}
	return ""
}

func wantBool(t *testing.T, label string, got any, want bool) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func wantStr(t *testing.T, label string, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %q, want %q", label, got, want)
	}
}

func deliveryCriticalOf(t *testing.T, s *db.CoreStore, botID string) string {
	t.Helper()
	got, err := store.DeliveryCriticalForBot(context.Background(), s, botID)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		return ""
	}
	return *got
}

func refusedDetail(t *testing.T, err error) map[string]any {
	t.Helper()
	e, ok := err.(*Error)
	if !ok || e.Kind != "conflict" {
		t.Fatalf("want a conflict, got %v", err)
	}
	return e.Detail
}

func TestAQueuedTurnWithoutALiveRunIsNotADeliveryInProgress(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "q")
	now := db.Now()
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('rq','q','running','idle',?)", now)
	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('cq','q',?)", now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,origin,status,delivery,prompt_text,created_at) VALUES ('tq','cq','web','queued','pending','x',?)", now)
	if got := deliveryCriticalOf(t, s, "q"); got != "tq" {
		t.Fatalf("with a live run the queued turn is in progress: got %q", got)
	}
	execSQL(t, s, "UPDATE runs SET state='stopped', ended_at=? WHERE id='rq'", now)
	if got := deliveryCriticalOf(t, s, "q"); got != "" {
		t.Fatalf("without a live run the leftover queued turn must not hold: got %q", got)
	}
	wantBool(t, "delivering empty", len(rowsOf(safetyOf(t, s, nil, nil)["delivering"])) == 0, true)
	execSQL(t, s, "UPDATE turns SET status='failed', delivery='failed' WHERE id='tq'")
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('rq2','q','running','idle',?)", now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('tp','cq','rq2','web','in_flight','pending',?)", now)
	wantStr(t, "in-flight pending turn", deliveryCriticalOf(t, s, "q"), "tp")
}

func TestAQueuedPromptBehindABlockedBotHoldsTheWindowOnlyOnceItCanFlush(t *testing.T) {
	s := shadowStore(t, "")
	d := deps(s)
	seedBotFor(t, s, "ask")
	now := db.Now()
	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('ca','ask',?)", now)
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('ra','ask','running','working',?)", now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('tq_ask','ca','ra','web','in_flight','ok',?)", now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,origin,status,delivery,prompt_text,created_at) VALUES ('tq_next','ca','web','queued','pending','x',?)", now)
	waited := approvedAgo(t, s, "ops", "rebuild", 40)
	setAgent := func(status string) {
		execSQL(t, s, "UPDATE runs SET agent_status=? WHERE id='ra'", status)
	}
	ctx := context.Background()

	setAgent("idle")
	wantStr(t, "queued behind an idle bot", deliveryCriticalOf(t, s, "ask"), "tq_next")
	_, err := d.Acquire(ctx, acquireReq("rebuild", "ops", waited))
	if got := conflictReason(t, err); got != "not_idle" {
		t.Fatalf("an idle bot with a queued prompt must refuse: %q", got)
	}

	setAgent("blocked")
	wantStr(t, "blocked bot holds nothing", deliveryCriticalOf(t, s, "ask"), "")
	sf := safetyOf(t, s, &waited, nil)
	wantBool(t, "safe while blocked", sf["safe"], true)
	wantBool(t, "no delivering while blocked", len(rowsOf(sf["delivering"])) == 0, true)
	wantStr(t, "blocked bot is reported", strOf(rowsOf(sf["blocked_waiting_for_user"])[0]["bot_id"]), "ask")

	setAgent("idle")
	wantStr(t, "back to idle, queued holds again", deliveryCriticalOf(t, s, "ask"), "tq_next")
	wantBool(t, "not safe once idle again", safetyOf(t, s, &waited, nil)["safe"], false)

	execSQL(t, s, "UPDATE turns SET status='completed' WHERE id='tq_ask'")
	execSQL(t, s, "UPDATE turns SET status='in_flight', run_id='ra' WHERE id='tq_next'")
	setAgent("blocked")
	wantStr(t, "already sent counts even while blocked", deliveryCriticalOf(t, s, "ask"), "tq_next")

	execSQL(t, s, "UPDATE turns SET delivery='ok' WHERE id='tq_next'")
	taken, err := d.Acquire(ctx, acquireReq("rebuild", "ops", waited))
	if err != nil {
		t.Fatalf("after delivery only thinking is left and the relaxed window must open: %v", err)
	}
	if l, _ := taken["lease"].(map[string]any); l == nil || strOf(l["owner"]) != "ops" {
		t.Fatalf("lease owner: %v", taken["lease"])
	}
}

func TestAQueuedPromptBehindAWorkingTurnDoesNotHoldTheWindow(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	thinkingBotFor(t, s, "w")
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,origin,status,delivery,prompt_text,created_at) VALUES ('tw_next','w','web','queued','pending','x',?)", db.Now())
	waited := approvedAgo(t, s, "ops", "rebuild", 40)

	wantStr(t, "working bot's queued prompt", deliveryCriticalOf(t, s, "w"), "")
	sf := safetyOf(t, s, &waited, nil)
	wantBool(t, "relaxed safe", sf["safe"], true)
	wantBool(t, "no delivering", len(rowsOf(sf["delivering"])) == 0, true)
	wantStr(t, "working bot is reported", strOf(rowsOf(sf["working"])[0]["bot_id"]), "w")

	lease := func(quiet bool) *store.Lease {
		l, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "restart", Owner: "ops", ExpiresAt: db.IsoIn(300), QuietDelivery: quiet})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := lease(true)
	if l == nil {
		t.Fatal("the write itself must let a working bot's queued prompt through")
	}
	if _, err := store.ReleaseLease(ctx, s, "restart", "ops", l.Fence); err != nil {
		t.Fatal(err)
	}

	execSQL(t, s, "UPDATE runs SET agent_status='idle' WHERE id='w'")
	wantStr(t, "idle bot's queued prompt holds", deliveryCriticalOf(t, s, "w"), "tw_next")
	if lease(true) != nil {
		t.Fatal("an idle bot with a queued prompt must refuse the restart lease")
	}

	execSQL(t, s, "UPDATE turns SET status='completed' WHERE id='w'")
	execSQL(t, s, "UPDATE turns SET status='in_flight', run_id='w' WHERE id='tw_next'")
	execSQL(t, s, "UPDATE runs SET agent_status='working' WHERE id='w'")
	wantStr(t, "typing right now holds", deliveryCriticalOf(t, s, "w"), "tw_next")
	if lease(true) != nil {
		t.Fatal("a prompt that is being typed must refuse the lease")
	}
	sf = safetyOf(t, s, &waited, nil)
	wantBool(t, "not safe while typing", sf["safe"], false)
	wantStr(t, "delivering turn", strOf(rowsOf(sf["delivering"])[0]["turn_id"]), "tw_next")
}

func TestAnApprovalNobodyGaveAnExpiryStillLapsesAfterADay(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	fresh := approvedAgo(t, s, "ops", "rebuild", 23*60)
	old := approvedAgo(t, s, "ops", "rebuild", 25*60)
	explicit := approvedAgo(t, s, "ops", "rebuild", 25*60)
	execSQL(t, s, "UPDATE supervisor_approvals SET expires_at=? WHERE id=?", db.IsoIn(3600), explicit)

	_, err := d.Acquire(ctx, acquireReq("rebuild", "ops", old))
	if got := conflictReason(t, err); got != "approval_expired" {
		t.Fatalf("a day-old approval with no expiry must lapse: %q", got)
	}
	if l, _ := store.LeaseByResource(ctx, s, "rebuild"); l != nil {
		t.Fatalf("nothing may be taken: %+v", l)
	}

	first, err := d.Acquire(ctx, acquireReq("rebuild", "ops", explicit))
	if err != nil {
		t.Fatalf("an explicit expiry still counts: %v", err)
	}
	if ok, err := Release(ctx, d, "rebuild", "ops", leaseFence(t, first), store.LeaseProof{Kind: store.LeaseProofToken, Token: leaseToken(t, first)}); err != nil || !ok {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}

	second, err := d.Acquire(ctx, acquireReq("rebuild", "ops", fresh))
	if err != nil {
		t.Fatalf("a 23-hour-old approval is still valid: %v", err)
	}
	_ = second
	l, _ := store.LeaseByResource(ctx, s, "rebuild")
	implied, ok := mustApproval(t, s, fresh).EffectiveExpiry()
	if l == nil || l.ExpiresAt == nil || !ok || cmpTS(*l.ExpiresAt, implied) > 0 {
		t.Fatalf("the lease must not outlive the approval's implied expiry %q: %+v", implied, l)
	}
}

func mustApproval(t *testing.T, s *db.CoreStore, id string) store.Approval {
	t.Helper()
	a, err := store.ApprovalByID(context.Background(), s, id)
	if err != nil || a == nil {
		t.Fatalf("approval %s: %v", id, err)
	}
	return *a
}

func TestAForgottenAncientApprovalDoesNotStartTheEscalationClock(t *testing.T) {
	s := shadowStore(t, "")
	thinkingBotFor(t, s, "user")
	approvedAgo(t, s, "ops", "rebuild", 5*24*60)
	sf := safetyOf(t, s, nil, nil)
	wantBool(t, "escalated", sf["escalated"], false)
	if sf["waited_secs"] != nil {
		t.Fatalf("an expired approval must not be timed: %v", sf["waited_secs"])
	}
	wantBool(t, "safe", sf["safe"], false)
}

func TestOnlyAWindowThatWaitedPastTheThresholdStopsBlockingOnThinking(t *testing.T) {
	s := shadowStore(t, "")
	thinkingBotFor(t, s, "user")

	sf := safetyOf(t, s, nil, nil)
	wantBool(t, "escalated", sf["escalated"], false)
	wantBool(t, "safe", sf["safe"], false)
	if sf["waited_secs"] != nil {
		t.Fatalf("no approval, no wait: %v", sf["waited_secs"])
	}
	if len(rowsOf(sf["working"])) != 1 {
		t.Fatalf("working: %v", sf["working"])
	}

	id := approvedAgo(t, s, "ops", "rebuild", 2)
	sf = safetyOf(t, s, nil, nil)
	wantBool(t, "not yet escalated", sf["escalated"], false)
	wantBool(t, "not yet safe", sf["safe"], false)
	if w, _ := sf["waited_secs"].(int64); w < 120 {
		t.Fatalf("waited %v", sf["waited_secs"])
	}
	wantStr(t, "escalation approval", strOf(sf["escalation_approval_id"]), id)

	execSQL(t, s, "UPDATE supervisor_approvals SET decided_at=? WHERE id=?", db.IsoIn(-40*60), id)
	sf = safetyOf(t, s, nil, nil)
	wantBool(t, "escalated after 40 minutes", sf["escalated"], true)
	wantBool(t, "safe after 40 minutes", sf["safe"], true)
	if w, _ := sf["waited_secs"].(int64); w < 2400 {
		t.Fatalf("waited %v", sf["waited_secs"])
	}
	if len(rowsOf(sf["working"])) != 1 {
		t.Fatalf("still reports who is working: %v", sf["working"])
	}
	if sf["escalate_after_secs"] != EscalateAfterSecs() {
		t.Fatalf("escalate_after_secs = %v", sf["escalate_after_secs"])
	}
}

func TestWaitingPastTheThresholdNeverMakesAQuietBoxUnsafe(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "idle")
	now := db.Now()
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('ri','idle','running','idle',?)", now)
	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('ci','idle',?)", now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,origin,status,delivery,prompt_text,next_flush_at,created_at) VALUES ('tb','ci','web','queued','pending','x','2099-01-01T00:00:00Z',?)", now)

	fresh := approvedAgo(t, s, "ops", "rebuild", 0)
	quiet := safetyOf(t, s, &fresh, nil)
	wantBool(t, "quiet box is not escalated", quiet["escalated"], false)
	wantBool(t, "quiet box is safe", quiet["safe"], true)

	waited := approvedAgo(t, s, "ops", "rebuild", 40)
	relaxed := safetyOf(t, s, &waited, nil)
	wantBool(t, "escalated", relaxed["escalated"], true)
	if n := len(rowsOf(relaxed["delivering"])); n != 1 {
		t.Fatalf("the queued prompt must still be listed: %d", n)
	}
	wantBool(t, "relaxed stays safe", relaxed["safe"], true)

	thinkingBotFor(t, s, "busy")
	blocked := safetyOf(t, s, &waited, nil)
	wantBool(t, "a typing prompt makes it unsafe again", blocked["safe"], false)
}

func TestAWindowIsOnlyRelaxedByItsOwnWait(t *testing.T) {
	s := shadowStore(t, "")
	thinkingBotFor(t, s, "user")
	old := approvedAgo(t, s, "ops", "rebuild", 40)
	fresh := approvedAgo(t, s, "ops", "rebuild", 0)

	byOld := safetyOf(t, s, &old, nil)
	wantBool(t, "old escalated", byOld["escalated"], true)
	wantBool(t, "old safe", byOld["safe"], true)
	wantStr(t, "old escalation id", strOf(byOld["escalation_approval_id"]), old)

	byFresh := safetyOf(t, s, &fresh, nil)
	wantBool(t, "fresh escalated", byFresh["escalated"], false)
	wantBool(t, "fresh safe", byFresh["safe"], false)
	wantStr(t, "fresh escalation id", strOf(byFresh["escalation_approval_id"]), fresh)
	if w, _ := byFresh["waited_secs"].(int64); w >= 60 {
		t.Fatalf("fresh waited %d", w)
	}

	plain := safetyOf(t, s, nil, nil)
	wantBool(t, "no id: the oldest live approval times the wait", plain["escalated"], true)
	wantStr(t, "no id: escalation id", strOf(plain["escalation_approval_id"]), old)

	for _, bad := range []string{"01NOSUCHAPPROVALXXXXXXXXXX", ""} {
		s2 := safetyOf(t, s, &bad, nil)
		wantBool(t, "unknown id escalated "+bad, s2["escalated"], false)
		wantBool(t, "unknown id safe "+bad, s2["safe"], false)
	}

	if _, err := store.DecideApprovalFrom(context.Background(), s, old, "approved", "consumed", "AGM", nil, nil); err != nil {
		t.Fatal(err)
	}
	used := safetyOf(t, s, &old, nil)
	wantBool(t, "a consumed approval cannot time anything", used["escalated"], false)
}

func TestAcquireWithAFreshApprovalDoesNotBorrowAnotherOnesWait(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	thinkingBotFor(t, s, "user")
	old := approvedAgo(t, s, "ops", "rebuild", 40)
	fresh := approvedAgo(t, s, "ops", "rebuild", 0)

	_, err := d.Acquire(ctx, acquireReq("rebuild", "ops", fresh))
	if got := conflictReason(t, err); got != "not_idle" {
		t.Fatalf("reason %q", got)
	}
	safety, _ := refusedDetail(t, err)["safety"].(map[string]any)
	wantBool(t, "the fresh approval is not escalated", safety["escalated"], false)
	if l, _ := store.LeaseByResource(ctx, s, "rebuild"); l != nil {
		t.Fatalf("a refused acquire must leave nothing behind: %+v", l)
	}

	taken, err := d.Acquire(ctx, acquireReq("rebuild", "ops", old))
	if err != nil {
		t.Fatal(err)
	}
	safety, _ = taken["safety"].(map[string]any)
	wantBool(t, "escalated", safety["escalated"], true)
	wantStr(t, "escalation id", strOf(safety["escalation_approval_id"]), old)
}

func TestTheRelaxedWindowStillWaitsForDeliveryAndLeases(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	thinkingBotFor(t, s, "user")
	approvedAgo(t, s, "ops", "rebuild", 40)
	wantBool(t, "the box is safe before anything happens", safetyOf(t, s, nil, nil)["safe"], true)

	execSQL(t, s, "UPDATE turns SET delivery='pending' WHERE id='user'")
	sf := safetyOf(t, s, nil, nil)
	wantBool(t, "a prompt being sent is never interrupted", sf["safe"], false)
	wantStr(t, "delivering bot", strOf(rowsOf(sf["delivering"])[0]["bot_id"]), "user")

	execSQL(t, s, "UPDATE turns SET delivery='ok' WHERE id='user'")
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,origin,status,delivery,created_at) VALUES ('q','user','web','queued','pending',?)", db.Now())
	sf = safetyOf(t, s, nil, nil)
	wantBool(t, "a working bot's queued prompt does not block", sf["safe"], true)
	wantBool(t, "not listed as delivering", len(rowsOf(sf["delivering"])) == 0, true)

	execSQL(t, s, "UPDATE runs SET agent_status='idle' WHERE id='user'")
	sf = safetyOf(t, s, nil, nil)
	wantBool(t, "an idle bot's queued prompt blocks", sf["safe"], false)
	wantStr(t, "queued turn listed", strOf(rowsOf(sf["delivering"])[0]["turn_id"]), "q")
	execSQL(t, s, "UPDATE runs SET agent_status='working' WHERE id='user'")

	execSQL(t, s, "DELETE FROM turns WHERE id='q'")
	wantBool(t, "safe again", safetyOf(t, s, nil, nil)["safe"], true)

	until := db.IsoIn(300)
	if _, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "someone-else", ExpiresAt: until}); err != nil {
		t.Fatal(err)
	}
	sf = safetyOf(t, s, nil, nil)
	wantBool(t, "one window at a time", sf["safe"], false)
	wantStr(t, "holder", strOf(rowsOf(sf["held_leases"])[0]["owner"]), "someone-else")
}

func TestAStuckClaudeAPITurnDoesNotBlockTheWindowForever(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "ab")
	execSQL(t, s, "UPDATE bots SET kind='claude-api' WHERE id='ab'")
	now := db.Now()
	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('ca','ab',?)", now)
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('ra','ab','running','idle',?)", now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('ta','ca','ra','web','in_flight','pending',?)", now)
	ctx := context.Background()
	anywhere := func() bool {
		v, err := store.DeliveryCriticalAnywhere(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	wantBool(t, "a just-sent turn on a running run blocks", anywhere(), true)
	execSQL(t, s, "UPDATE runs SET state='stopping' WHERE id='ra'")
	wantBool(t, "a stopping run does not block", anywhere(), false)
	execSQL(t, s, "UPDATE runs SET state='running' WHERE id='ra'")
	execSQL(t, s, "UPDATE turns SET created_at=? WHERE id='ta'", db.IsoIn(-3600))
	wantBool(t, "a turn stuck for over 15 minutes does not block", anywhere(), false)
}

func TestAWindowIsNotTakenWhileAPromptIsInTheDeliveryCriticalSection(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	seedBotFor(t, s, "tb")
	now := db.Now()
	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('ct','tb',?)", now)
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('rt','tb','running','idle',?)", now)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('tt','ct','rt','web','in_flight','pending',?)", now)
	until := db.IsoIn(300)
	restart := func(owner string, quiet bool) *store.Lease {
		l, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "restart", Owner: owner, ExpiresAt: until, QuietDelivery: quiet})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	wantBool(t, "a prompt is being typed", restart("k8bw2f", true) == nil, true)
	if h, u := WindowHeldNow(ctx, s); h != nil || u != nil {
		t.Fatalf("no lease, no gate: held=%v unreadable=%v", h, u)
	}

	execSQL(t, s, "UPDATE turns SET delivery='ok' WHERE id='tt'")
	if restart("k8bw2f", true) == nil {
		t.Fatal("nobody is typing: the lease must be taken")
	}
	h, _ := WindowHeldNow(ctx, s)
	if h == nil || h.Owner != "k8bw2f" || h.Resource != "restart" {
		t.Fatalf("held window: %+v", h)
	}
	execSQL(t, s, "UPDATE turns SET delivery='pending' WHERE id='tt'")
	if l, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "k8bw2f", ExpiresAt: until}); err != nil || l == nil {
		t.Fatalf("rebuild does not look at the delivery section: %v %v", l, err)
	}
}

func TestTheRequesterIsNotBlockedByItsOwnTurnButEveryoneElseStillBlocks(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	now := db.Now()
	for _, c := range [][3]string{{"mine", "cm", "rm"}, {"other", "co", "ro"}} {
		seedBotFor(t, s, c[0])
		execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", c[1], c[0], now)
		execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,'running','idle',?)", c[2], c[0], now)
	}
	until := db.IsoIn(300)
	mine := "mine"
	restart := func(exclude *string) *store.Lease {
		l, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "restart", Owner: "mine", ExpiresAt: until, QuietDelivery: true, ExcludeBot: exclude})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('t1','cm','rm','web','in_flight','pending',?)", now)
	if restart(nil) != nil {
		t.Fatal("without the exclusion the requester blocks itself")
	}
	l := restart(&mine)
	if l == nil {
		t.Fatal("excluding the requester's own bot lets it through")
	}
	if _, err := store.ReleaseLease(ctx, s, "restart", "mine", l.Fence); err != nil {
		t.Fatal(err)
	}

	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('t2','co','ro','web','in_flight','pending',?)", now)
	if restart(&mine) != nil {
		t.Fatal("another bot is typing: the window must not be taken")
	}
	execSQL(t, s, "UPDATE turns SET delivery='ok' WHERE id='t2'")
	if restart(&mine) == nil {
		t.Fatal("with nobody else typing it must be taken")
	}
}

func TestARefusedWindowSaysWhenTheApprovalEscalates(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "busy")
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-busy','busy','running','working',?)", db.Now())
	ap := approvedAgo(t, s, "k8bw2f", "restart", 1)

	_, err := deps(s).Acquire(context.Background(), acquireReq("restart", "k8bw2f", ap))
	d := refusedDetail(t, err)
	if d["reason"] != "not_idle" {
		t.Fatalf("reason %v", d["reason"])
	}
	if _, ok := d["waited_secs"].(int64); !ok {
		t.Fatalf("waited_secs missing: %v", d)
	}
	if d["escalate_after_secs"] != EscalateAfterSecs() {
		t.Fatalf("escalate_after_secs = %v", d["escalate_after_secs"])
	}
	if at, ok := d["escalates_at"].(*string); !ok || at == nil {
		t.Fatalf("escalates_at missing: %v", d)
	}
	if h, _ := d["hint"].(string); !strings.Contains(h, "不再擋") {
		t.Fatalf("hint: %v", d["hint"])
	}
}

func TestMyOwnRebuildLeaseDoesNotBlockMyEscalatedRestart(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	thinkingBotFor(t, s, "user")
	if _, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "k8bw2f", ExpiresAt: db.IsoIn(50 * 60)}); err != nil {
		t.Fatal(err)
	}
	restart := approvedAgo(t, s, "k8bw2f", "restart", 40)

	taken, err := d.Acquire(ctx, acquireReq("restart", "k8bw2f", restart))
	if err != nil {
		t.Fatalf("my own rebuild must not block me: %v", err)
	}
	safety, _ := taken["safety"].(map[string]any)
	wantBool(t, "escalated", safety["escalated"], true)
	held := rowsOf(safety["held_leases"])
	wantStr(t, "held owner", strOf(held[0]["owner"]), "k8bw2f")
	wantBool(t, "marked as mine", held[0]["own"], true)
}

func TestSomeoneElsesRebuildLeaseStillBlocksAnEscalatedRestart(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	thinkingBotFor(t, s, "user")
	if _, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "someone-else", ExpiresAt: db.IsoIn(50 * 60)}); err != nil {
		t.Fatal(err)
	}
	restart := approvedAgo(t, s, "k8bw2f", "restart", 40)

	_, err := d.Acquire(ctx, acquireReq("restart", "k8bw2f", restart))
	detail := refusedDetail(t, err)
	if detail["reason"] != "not_idle" {
		t.Fatalf("reason %v", detail["reason"])
	}
	safety, _ := detail["safety"].(map[string]any)
	wantBool(t, "escalated", safety["escalated"], true)
	held := rowsOf(safety["held_leases"])
	wantStr(t, "held owner", strOf(held[0]["owner"]), "someone-else")
	wantBool(t, "not mine", held[0]["own"], false)
	if l, _ := store.LeaseByResource(ctx, s, "restart"); l != nil {
		t.Fatalf("a refused acquire must leave nothing: %+v", l)
	}
}

func TestReadOnlySafetyOnlyExcludesLeasesWhenAskedAsTheirOwner(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	thinkingBotFor(t, s, "user")
	if _, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "k8bw2f", ExpiresAt: db.IsoIn(50 * 60)}); err != nil {
		t.Fatal(err)
	}
	restart := approvedAgo(t, s, "k8bw2f", "restart", 40)
	d := deps(s)

	anon, err := d.Safety(ctx, nil, &restart, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "anonymous escalated", anon["escalated"], true)
	wantBool(t, "anonymous: every lease counts", anon["safe"], false)
	wantStr(t, "anonymous holder", strOf(rowsOf(anon["held_leases"])[0]["owner"]), "k8bw2f")
	wantBool(t, "anonymous: not own", rowsOf(anon["held_leases"])[0]["own"], false)
	if p, _ := anon["owner"].(*string); p != nil {
		t.Fatalf("anonymous owner must be null: %v", *p)
	}

	mineID := "k8bw2f"
	mine, err := d.Safety(ctx, nil, &restart, &mineID)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "own lease does not block me", mine["safe"], true)
	wantBool(t, "own lease marked", rowsOf(mine["held_leases"])[0]["own"], true)

	otherID := "someone-else"
	other, err := d.Safety(ctx, nil, &restart, &otherID)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "someone else still blocks", other["safe"], false)

	execSQL(t, s, "DELETE FROM supervisor_approvals")
	strict, err := d.Safety(ctx, nil, nil, &mineID)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "without escalation a thinking bot is unsafe", strict["escalated"], false)
	wantBool(t, "strict unchanged", strict["safe"], false)
}

func TestExcludedAGMBotsAreIgnoredAtBothThresholds(t *testing.T) {
	s := shadowStore(t, "")
	d := deps(s)
	ctx := context.Background()
	for _, id := range []string{"manager", "responder", "builder"} {
		thinkingBotFor(t, s, id)
	}
	execSQL(t, s, "UPDATE turns SET delivery='pending' WHERE id='builder'")
	exclude := []string{"manager", "responder", "builder"}

	strict, err := d.Safety(ctx, exclude, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "strict escalated", strict["escalated"], false)
	wantBool(t, "strict safe", strict["safe"], true)
	wantBool(t, "no working listed", len(rowsOf(strict["working"])) == 0, true)

	approvedAgo(t, s, "ops", "rebuild", 40)
	relaxed, err := d.Safety(ctx, exclude, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "relaxed escalated", relaxed["escalated"], true)
	wantBool(t, "relaxed safe", relaxed["safe"], true)
	wantBool(t, "excluded delivering is not listed", len(rowsOf(relaxed["delivering"])) == 0, true)
	wantBool(t, "without the exclusion it is unsafe", safetyOf(t, s, nil, nil)["safe"], false)
}

func TestAnApprovalWhoseWindowExpiredUnreleasedCannotOpenAnother(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	a := approvedAgo(t, s, "ops", "rebuild", 0)
	if _, err := d.Acquire(ctx, acquireReq("rebuild", "ops", a)); err != nil {
		t.Fatal(err)
	}
	before := mustApproval(t, s, a)
	execSQL(t, s, "UPDATE supervisor_leases SET expires_at='2000-01-01T00:00:00Z' WHERE resource='rebuild'")

	_, err := d.Acquire(ctx, acquireReq("rebuild", "ops", a))
	if got := conflictReason(t, err); got != "approval_already_used" {
		t.Fatalf("reason %q", got)
	}
	after := mustApproval(t, s, a)
	wantStr(t, "status", after.Status, "consumed")
	wantStr(t, "decided_at is not rewritten", deref(after.DecidedAt), deref(before.DecidedAt))
	wantStr(t, "decided_by is not rewritten", deref(after.DecidedBy), "AGM")

	b := approvedAgo(t, s, "ops", "rebuild", 0)
	if _, err := d.Acquire(ctx, acquireReq("rebuild", "ops", b)); err != nil {
		t.Fatalf("another approval takes over: %v", err)
	}
}

func TestAnApprovalWhoseWindowWasReleasedButNeverConsumedCannotOpenAnother(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	a := approvedAgo(t, s, "ops", "rebuild", 0)
	first, err := d.Acquire(ctx, acquireReq("rebuild", "ops", a))
	if err != nil {
		t.Fatal(err)
	}
	ok, err := Release(ctx, d, "rebuild", "ops", leaseFence(t, first), store.LeaseProof{Kind: store.LeaseProofToken, Token: leaseToken(t, first)})
	if err != nil || !ok {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}
	execSQL(t, s, "UPDATE supervisor_approvals SET status='approved', decided_by='AGM' WHERE id=?", a)
	wantStr(t, "precondition: the consumption write was lost", mustApproval(t, s, a).Status, "approved")

	_, err = d.Acquire(ctx, acquireReq("rebuild", "ops", a))
	if got := conflictReason(t, err); got != "approval_already_used" {
		t.Fatalf("reason %q", got)
	}
	wantStr(t, "consumption is backfilled", mustApproval(t, s, a).Status, "consumed")
}

func TestANewCommitCarriesTheWaitOfTheApprovalItSupersedes(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	thinkingBotFor(t, s, "user")
	old := approvedAgo(t, s, "ops", "rebuild", 40)
	decidedOld := deref(mustApproval(t, s, old).DecidedAt)

	h2, h3 := "h2", "h3"
	out, err := store.CreateApproval(ctx, s, store.ApprovalRequest{Requester: "ops", Purpose: "rebuild", Scope: "release", TargetCommit: &h2, Supersedes: &old}, false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Superseded == nil || *out.Superseded != old {
		t.Fatalf("superseded = %v", out.Superseded)
	}
	newID := out.Approval.ID
	if deref(out.Approval.WaitSince) != decidedOld {
		t.Fatalf("the new approval must take over the old decision time: %v", out.Approval.WaitSince)
	}
	o := mustApproval(t, s, old)
	wantStr(t, "old status", o.Status, "superseded")
	wantStr(t, "old refusal", o.Refusal(db.Now(), "rebuild", nil), "approval_superseded")
	wantStr(t, "supersede keeps the decision time", deref(o.DecidedAt), decidedOld)

	if _, err := store.DecideApprovalFrom(ctx, s, newID, "pending", "approved", "AGM", nil, nil); err != nil {
		t.Fatal(err)
	}
	sf := safetyOf(t, s, &newID, nil)
	wantBool(t, "escalated by the inherited wait", sf["escalated"], true)
	wantBool(t, "safe", sf["safe"], true)
	if w, _ := sf["waited_secs"].(int64); w < 2400 {
		t.Fatalf("waited %v", sf["waited_secs"])
	}

	third, err := store.CreateApproval(ctx, s, store.ApprovalRequest{Requester: "ops", Purpose: "rebuild", Scope: "release", TargetCommit: &h3, Supersedes: &newID}, false)
	if err != nil {
		t.Fatal(err)
	}
	wantStr(t, "third carries the same wait", deref(third.Approval.WaitSince), decidedOld)
	for _, who := range [][2]string{{"bot-b", "rebuild"}, {"ops", "restart"}} {
		if _, err := store.CreateApproval(ctx, s, store.ApprovalRequest{Requester: who[0], Purpose: who[1], Scope: "release", TargetCommit: &h3, Supersedes: &third.Approval.ID}, false); err == nil {
			t.Fatalf("%s/%s must not supersede someone else's request", who[0], who[1])
		}
	}
	wantStr(t, "a refused supersede changes nothing", mustApproval(t, s, third.Approval.ID).Status, "pending")

	if _, err := store.DecideApprovalFrom(ctx, s, third.Approval.ID, "pending", "denied", "AGM", nil, nil); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.CreateApproval(ctx, s, store.ApprovalRequest{Requester: "ops", Purpose: "rebuild", Scope: "release", TargetCommit: &h3, Supersedes: &third.Approval.ID}, false)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Superseded != nil || fresh.Approval.WaitSince != nil {
		t.Fatalf("a denied approval passes no wait on: %v %v", fresh.Superseded, fresh.Approval.WaitSince)
	}
	wantStr(t, "denied status kept", mustApproval(t, s, third.Approval.ID).Status, "denied")
}

func TestTryRequesterBotIDIsTheBotIDNotADisplayName(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	seedBotFor(t, s, "b-m3")
	execSQL(t, s, "UPDATE bots SET name='AM-m3' WHERE id='b-m3'")
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,agent_name,started_at) VALUES ('r-m3','b-m3','running','idle','agents-manager-15m2dg',?)", db.Now())

	for owner, want := range map[string]string{"b-m3": "b-m3", "AM-m3": "", "agents-manager-15m2dg": "", "daemon-update-kick": "", "  ": ""} {
		got, err := TryRequesterBotID(ctx, s, owner)
		if err != nil {
			t.Fatal(err)
		}
		if deref(got) != want || (got == nil) != (want == "") {
			t.Fatalf("TryRequesterBotID(%q) = %v, want %q", owner, got, want)
		}
	}
}

func TestRequesterNamesAreUnknownEvenWhenUnique(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	seedBotFor(t, s, "fixer-a")
	execSQL(t, s, "UPDATE bots SET name='fixer' WHERE id='fixer-a'")
	execSQL(t, s, "INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('p2','/tmp/second','second',?)", db.Now())
	execSQL(t, s, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at) VALUES ('fixer-b','p2','fixer','claude','[]',0,1,'tok-fixer-b',?)", db.Now())
	for id, agent := range map[string]string{"fixer-a": "agent-a", "fixer-b": "agent-b"} {
		execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,agent_name,started_at) VALUES (?,?,'running','idle',?,?)", "run-"+id, id, agent, db.Now())
	}
	if got, _ := TryRequesterBotID(ctx, s, "agent-a"); got != nil {
		t.Fatal("a unique agent name is not an identity")
	}
	execSQL(t, s, "UPDATE runs SET agent_name='shared-agent' WHERE bot_id IN ('fixer-a','fixer-b')")

	if got, _ := TryRequesterBotID(ctx, s, "fixer-a"); deref(got) != "fixer-a" {
		t.Fatalf("a bot id is unambiguous: %v", got)
	}
	if got, _ := TryRequesterBotID(ctx, s, "fixer"); got != nil {
		t.Fatal("a display name is not an identity")
	}
	if got, _ := TryRequesterBotID(ctx, s, "fixer"); got != nil {
		t.Fatal("legacy callers must fail closed on an ambiguous name")
	}
	if got, _ := TryRequesterBotID(ctx, s, "shared-agent"); got != nil {
		t.Fatal("an agent name is not an identity")
	}
}

func TestARestartWindowPausesDispatchButARebuildDoesNot(t *testing.T) {
	if !contains(Exclusive, "restart") || contains(Exclusive, "rebuild") {
		t.Fatalf("exclusive = %v", Exclusive)
	}
	if !strings.Contains(PauseNote("2026-09-12T12:15:00Z"), "12:15") {
		t.Fatal("the pause note must say when the window ends")
	}
}

func TestALeaseNeverOutlivesItsApproval(t *testing.T) {
	asked := "2026-09-12T12:45:00Z"
	if got := LeaseDeadline(asked, strPtr("2026-09-12T14:00:00Z")); got != asked {
		t.Fatalf("approval outlasts it: keep the ask, got %s", got)
	}
	if got := LeaseDeadline(asked, strPtr("2026-09-12T12:10:00Z")); got != "2026-09-12T12:10:00Z" {
		t.Fatalf("approval lapses first: the lease ends with it, got %s", got)
	}
	if got := LeaseDeadline(asked, nil); got != asked {
		t.Fatalf("no approval expiry: keep the ask, got %s", got)
	}
}

func TestOnlyAnApprovedUnexpiredApprovalForThisCommitCounts(t *testing.T) {
	const now = "2026-09-12T12:00:00Z"
	abc, def := "abc123", "def456"
	ok := store.Approval{Status: "approved", Purpose: "rebuild", TargetCommit: &abc, ExpiresAt: strPtr("2026-09-12T13:00:00Z")}
	if got := ok.Refusal(now, "rebuild", &abc); got != "" {
		t.Fatalf("usable: %q", got)
	}
	if got := ok.Refusal(now, "rebuild", &def); got != "approval_commit_mismatch" {
		t.Fatalf("commit mismatch: %q", got)
	}
	if got := ok.Refusal(now, "restart", &abc); got != "approval_purpose_mismatch" {
		t.Fatalf("purpose mismatch: %q", got)
	}
	if got := ok.Refusal(now, "rebuild", nil); got != "approval_commit_required" {
		t.Fatalf("commit required: %q", got)
	}
	expired := store.Approval{Status: "approved", Purpose: "rebuild", TargetCommit: &abc, ExpiresAt: strPtr("2026-09-12T11:00:00Z")}
	if got := expired.Refusal(now, "rebuild", &abc); got != "approval_expired" {
		t.Fatalf("expired: %q", got)
	}
}

func TestARevokedOrUndecidedApprovalIsNotAYes(t *testing.T) {
	const now = "2026-09-12T12:00:00Z"
	for status, why := range map[string]string{
		"pending":    "approval_not_decided",
		"denied":     "approval_denied",
		"revoked":    "approval_revoked",
		"consumed":   "approval_already_used",
		"superseded": "approval_superseded",
	} {
		a := store.Approval{Status: status, Purpose: "rebuild"}
		if got := a.Refusal(now, "rebuild", nil); got != why {
			t.Fatalf("%s: %q want %q", status, got, why)
		}
	}
	if got := (store.Approval{Status: "approved", Purpose: "rebuild"}).Refusal(now, "rebuild", strPtr("x")); got != "" {
		t.Fatalf("an approved approval with no commit pinned is a yes: %q", got)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
