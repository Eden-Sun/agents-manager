package supapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type fakeController struct {
	dispatched []string
	assigned   []AssignRequest
	startErr   error
	stopErr    error
}

func (f *fakeController) Reconcile(context.Context) {}
func (f *fakeController) Dispatch(_ context.Context, id string) {
	f.dispatched = append(f.dispatched, id)
}
func (f *fakeController) StartRequested(context.Context) error          { return f.startErr }
func (f *fakeController) StopRequested(context.Context) error           { return f.stopErr }
func (f *fakeController) CheckAssignable(context.Context, string) error { return nil }
func (f *fakeController) Assign(_ context.Context, in AssignRequest) (map[string]any, error) {
	f.assigned = append(f.assigned, in)
	return map[string]any{"ok": true}, nil
}

type fakeTurns struct {
	why     *string
	revoked bool
	retried []string
}

func (f *fakeTurns) AssignmentWithdrawal(context.Context, string) (*string, error) { return f.why, nil }
func (f *fakeTurns) RevokeQueuedTurn(context.Context, string, string) (bool, error) {
	return f.revoked, nil
}
func (f *fakeTurns) ScheduleFlushRetry(botID string, _ time.Duration) {
	f.retried = append(f.retried, botID)
}

type fakeMaint struct{}

func (fakeMaint) SafetyAs(context.Context, []string, *string, *string) (map[string]any, error) {
	return map[string]any{}, nil
}
func (fakeMaint) AcquireWithRequest(context.Context, AcquireRequest) (map[string]any, error) {
	return map[string]any{}, nil
}
func (fakeMaint) Release(context.Context, string, string, int64, store.LeaseProof) (bool, error) {
	return true, nil
}
func (fakeMaint) LeaseDeadline(ttl string, _ *string) string { return ttl }

type fakeStatus struct{}

func (fakeStatus) StatusJSON(context.Context) (map[string]any, error) {
	return map[string]any{"status": "ok"}, nil
}
func (fakeStatus) SanitizedState(context.Context) (map[string]any, error) {
	return map[string]any{}, nil
}
func (fakeStatus) HealthSnapshot(context.Context) (map[string]any, error) {
	return map[string]any{}, nil
}
func (fakeStatus) KillGuardHealth() any { return nil }

func (e *env) wire() (*fakeController, *fakeTurns) {
	c, t := &fakeController{}, &fakeTurns{}
	e.rt.Controller, e.rt.Turns, e.rt.Maintenance, e.rt.Status = c, t, fakeMaint{}, fakeStatus{}
	return c, t
}

func (e *env) approvalStatus(id string) string {
	return e.scalarString("SELECT status FROM supervisor_approvals WHERE id=?", id)
}

func (e *env) ask(p auth.Principal, h http.Header, requester, rid string) (map[string]any, error) {
	return e.callAs(p, postApproval, http.MethodPost, "/api/supervisor/approvals", h,
		map[string]any{"requester": requester, "purpose": "rebuild", "scope": "daemon", "request_id": rid})
}

func (e *env) pendingApproval(rid string) string {
	e.t.Helper()
	who := "fixer-" + rid
	e.bot(who, who, "tok-"+rid)
	a, err := e.ask(botPrincipal(who), botHeaders(who, "tok-"+rid), who, rid)
	if err != nil {
		e.t.Fatal(err)
	}
	return a["id"].(string)
}

func (e *env) decide(h http.Header, id, decision string, extra map[string]any) (map[string]any, error) {
	body := map[string]any{"decision": decision}
	for k, v := range extra {
		body[k] = v
	}
	return e.call(postApprovalDecision, http.MethodPost, "/api/supervisor/approvals/"+id+"/decide", h, body)
}

func botPrincipal(id string) auth.Principal { return auth.Principal{Kind: auth.Bot, BotID: id} }

func TestOnlyAVerifiedRoleCanBeRecordedAsTheSupervisor(t *testing.T) {
	e := newEnv(t)
	by := func(id string) string {
		return e.scalarString("SELECT decided_by FROM supervisor_approvals WHERE id=?", id)
	}
	a1 := e.pendingApproval("v-1")
	if _, err := e.decide(nil, a1, "deny", map[string]any{"actor": "AGM:responder"}); err != nil {
		t.Fatal(err)
	}
	if got := by(a1); got != "user(AGM:responder)" {
		t.Fatalf("decided_by = %q", got)
	}
	a2 := e.pendingApproval("v-2")
	if _, err := e.decide(nil, a2, "deny", nil); err != nil {
		t.Fatal(err)
	}
	if got := by(a2); got != "user" {
		t.Fatalf("decided_by = %q", got)
	}
	a3 := e.pendingApproval("v-3")
	if _, err := e.decide(e.agmRole(), a3, "approve", map[string]any{"actor": "AGM:responder"}); err != nil {
		t.Fatal(err)
	}
	if got := by(a3); got != store.SupervisorID+":patrol" {
		t.Fatalf("decided_by = %q", got)
	}
}

func TestAnApprovalRecordsWhetherItsRequesterWasProven(t *testing.T) {
	e := newEnv(t)
	a1, err := e.ask(auth.Principal{Kind: auth.User}, nil, "daemon-update-kick", "r-1")
	if err != nil {
		t.Fatal(err)
	}
	if a1["requester"] != "daemon-update-kick" || a1["requester_unverified"] != true {
		t.Fatalf("a1 = %v", a1)
	}
	h := e.agmRole()
	id := h.Get("X-AM-Bot-Id")
	a2, err := e.ask(botPrincipal(id), h, id, "r-2")
	if err != nil {
		t.Fatal(err)
	}
	if a2["requester"] != id || a2["requester_unverified"] != false {
		t.Fatalf("a2 = %v", a2)
	}
	_, err = e.ask(botPrincipal(id), h, "somebody-else", "r-3")
	wantLc(t, err, ports.LcForbidden, "requester_not_the_caller")
	bad := botHeaders(id, "nope")
	_, err = e.ask(botPrincipal(id), bad, "AGM", "r-4")
	wantLc(t, err, ports.LcForbidden, "bot_proof_mismatch")
	if n := e.scalarInt("SELECT COUNT(*) FROM supervisor_approvals") - 2; n != 0 {
		t.Fatalf("refused requests left %d rows", n)
	}
}

func TestNobodyApprovesTheWindowTheyAskedForThemselves(t *testing.T) {
	e := newEnv(t)
	h := e.agmRole()
	id := h.Get("X-AM-Bot-Id")
	mine, err := e.ask(botPrincipal(id), h, id, "s-1")
	if err != nil {
		t.Fatal(err)
	}
	mid := mine["id"].(string)
	_, err = e.decide(h, mid, "approve", nil)
	wantLc(t, err, ports.LcForbidden, "self_approval_forbidden")
	if s := e.approvalStatus(mid); s != "pending" {
		t.Fatalf("status = %s", s)
	}
	if _, err := e.decide(h, mid, "deny", nil); err != nil {
		t.Fatal(err)
	}
	if s := e.approvalStatus(mid); s != "denied" {
		t.Fatalf("status = %s", s)
	}
	e.bot("fixer", "fixer", "fix-tok")
	theirs, err := e.ask(botPrincipal("fixer"), botHeaders("fixer", "fix-tok"), "fixer", "s-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.decide(h, theirs["id"].(string), "approve", nil); err != nil {
		t.Fatal(err)
	}
	side, err := e.ask(auth.Principal{Kind: auth.User}, nil, id, "s-3")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.decide(h, side["id"].(string), "approve", nil)
	wantLc(t, err, ports.LcUnavailable, "requester_identity_unknown")
	if s := e.approvalStatus(side["id"].(string)); s != "pending" {
		t.Fatalf("status = %s", s)
	}
}

func TestOnlyAVerifiedRoleCanApproveButAnyoneCanStop(t *testing.T) {
	e := newEnv(t)
	a1 := e.pendingApproval("o-1")
	_, err := e.decide(nil, a1, "approve", nil)
	wantLc(t, err, ports.LcForbidden, "role_required")
	e.bot("fixer", "fixer", "fix-tok")
	_, err = e.decide(botHeaders("fixer", "fix-tok"), a1, "approve", nil)
	wantLc(t, err, ports.LcForbidden, "role_required")
	_, err = e.decide(botHeaders("fixer", "nope"), a1, "approve", nil)
	wantLc(t, err, ports.LcForbidden, "bot_proof_mismatch")
	if s := e.approvalStatus(a1); s != "pending" {
		t.Fatalf("status = %s", s)
	}
	if _, err := e.decide(e.agmRole(), a1, "approve", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.decide(nil, a1, "revoke", nil); err != nil {
		t.Fatal(err)
	}
	if s := e.approvalStatus(a1); s != "revoked" {
		t.Fatalf("status = %s", s)
	}
	a2 := e.pendingApproval("o-2")
	if _, err := e.decide(botHeaders("fixer", "fix-tok"), a2, "deny", nil); err != nil {
		t.Fatal(err)
	}
	if s := e.approvalStatus(a2); s != "denied" {
		t.Fatalf("status = %s", s)
	}
}

func TestAnUnreadablePrincipalRefusesTheApprovalInsteadOfGuessing(t *testing.T) {
	e := newEnv(t)
	h := e.agmRole()
	e.bot("fixer", "fixer", "fix-tok")
	a, err := e.ask(botPrincipal("fixer"), botHeaders("fixer", "fix-tok"), "fixer", "u-1")
	if err != nil {
		t.Fatal(err)
	}
	id := a["id"].(string)
	e.exec("UPDATE supervisor_notes SET body='{' WHERE id=?", "approval-principal:"+id)
	_, err = e.decide(h, id, "approve", nil)
	lc := wantLc(t, err, ports.LcUnavailable, "requester_lookup_failed")
	if lc.Body["retryable"] != true || lc.Body["sent"] != false {
		t.Fatalf("body = %v", lc.Body)
	}
	if s := e.approvalStatus(id); s != "pending" {
		t.Fatalf("status = %s", s)
	}
}

func TestApprovalIdentitySurvivesRenameAndNameReuse(t *testing.T) {
	e := newEnv(t)
	h := e.agmRole()
	id := h.Get("X-AM-Bot-Id")
	a, err := e.ask(botPrincipal(id), h, id, "nr-relay-approval")
	if err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE bots SET name='renamed-role' WHERE id=?", id)
	e.bot("old-name-holder", "AGM", "x")
	_, err = e.decide(h, a["id"].(string), "approve", nil)
	wantLc(t, err, ports.LcForbidden, "self_approval_forbidden")
	_, err = e.ask(botPrincipal(id), h, "AGM", "nr-relay-approval-2")
	wantLc(t, err, ports.LcForbidden, "requester_not_the_caller")
}

func TestApprovingAnExpiredRequestNeedsANewExpiry(t *testing.T) {
	e := newEnv(t)
	h := e.agmRole()
	id := e.pendingApproval("x-1")
	e.exec("UPDATE supervisor_approvals SET expires_at='2000-01-01T00:00:00.000Z' WHERE id=?", id)
	_, err := e.decide(h, id, "approve", nil)
	wantLc(t, err, ports.LcConflict, "approval_expired")
	if _, err := e.decide(h, id, "approve", map[string]any{"expires_in_secs": 600}); err != nil {
		t.Fatal(err)
	}
	if s := e.approvalStatus(id); s != "approved" {
		t.Fatalf("status = %s", s)
	}
}

func TestApprovalInputsAreRefusedBeforeAnythingIsWritten(t *testing.T) {
	e := newEnv(t)
	cases := []map[string]any{
		{"requester": "x", "purpose": "rebuild", "scope": "d", "expires_in_secs": 0},
		{"requester": "x", "purpose": "rebuild", "scope": "d", "expires_in_secs": approvalExpiresMaxSecs + 1},
		{"requester": "x", "purpose": "rebuild", "scope": "d", "request_id": "has space"},
		{"requester": strings.Repeat("r", maxLabelChars+1), "purpose": "rebuild", "scope": "d"},
		{"requester": "x", "purpose": "rebuild", "scope": strings.Repeat("s", maxNoteChars+1)},
		{"requester": "x", "purpose": "deploy", "scope": "d"},
		{"requester": "x", "purpose": "rebuild", "scope": "d", "target_commit": "xyz"},
	}
	for i, body := range cases {
		_, err := e.call(postApproval, http.MethodPost, "/api/supervisor/approvals", nil, body)
		if lcOf(t, err).Kind != ports.LcBad {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	if n := e.scalarInt("SELECT COUNT(*) FROM supervisor_approvals"); n != 0 {
		t.Fatalf("rows = %d", n)
	}
	id := e.pendingApproval("big-1")
	_, err := e.decide(nil, id, "deny", map[string]any{"reason": strings.Repeat("y", maxNoteChars+1)})
	if lcOf(t, err).Kind != ports.LcBad || e.approvalStatus(id) != "pending" {
		t.Fatalf("oversized reason: %v", err)
	}
}

func TestResendingOneApprovalRequestIDReturnsTheSameRow(t *testing.T) {
	e := newEnv(t)
	a, err := e.ask(auth.Principal{Kind: auth.User}, nil, "fixer", "same-1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.ask(auth.Principal{Kind: auth.User}, nil, "fixer", "same-1")
	if err != nil {
		t.Fatal(err)
	}
	if a["id"] != b["id"] || a["created"] != true || b["created"] != false {
		t.Fatalf("a=%v b=%v", a, b)
	}
	_, err = e.ask(auth.Principal{Kind: auth.User}, nil, "other", "same-1")
	wantLc(t, err, ports.LcConflict, "approval_request_mismatch")
}

func TestDecisionsAreIdempotentAndASecondOppositeOneIsRefused(t *testing.T) {
	e := newEnv(t)
	h := e.agmRole()
	id := e.pendingApproval("d-1")
	if _, err := e.decide(h, id, "approve", nil); err != nil {
		t.Fatal(err)
	}
	again, err := e.decide(h, id, "approve", nil)
	if err != nil || again["idempotent"] != true {
		t.Fatalf("again = %v %v", again, err)
	}
	_, err = e.decide(nil, id, "deny", nil)
	wantLc(t, err, ports.LcConflict, "already_decided")
	if s := e.approvalStatus(id); s != "approved" {
		t.Fatalf("status = %s", s)
	}
	rev, err := e.decide(nil, id, "revoke", nil)
	if err != nil || rev["decided_from"] != "approved" {
		t.Fatalf("revoke = %v %v", rev, err)
	}
}

func (e *env) assignment(status string) string {
	e.t.Helper()
	e.bot("worker", "worker", "w-tok")
	a, err := store.InsertAssignmentLinked(e.ctx, e.store, store.NewAssignment{TargetBotID: "worker", ClientRequest: "a-" + db.NewULID(), Text: "做 X", ExpectsReview: true})
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec("UPDATE supervisor_assignments SET status=? WHERE id=?", status, a.ID)
	return a.ID
}

func (e *env) review(id string, h http.Header, body map[string]any) (map[string]any, error) {
	return e.call(postReview, http.MethodPost, "/api/supervisor/assignments/"+id+"/review", h, body)
}

func TestAssignmentAndReviewInputsAreBoundedAndRefuseBeforeWriting(t *testing.T) {
	e := newEnv(t)
	c, _ := e.wire()
	id := e.assignment("awaiting_review")
	for i, body := range []map[string]any{
		{"decision": "accept", "reason": strings.Repeat("r", maxNoteChars+1)},
		{"decision": "accept", "actor": strings.Repeat("a", maxLabelChars+1)},
		{"decision": "followup", "followup_text": "x", "followup_request_id": "bad id"},
		{"decision": "accept", "ownership": make([]string, maxOwnershipEntries+1)},
		{"decision": "maybe"},
	} {
		_, err := e.review(id, nil, body)
		if lcOf(t, err).Kind != ports.LcBad {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	_, err := e.review(id, nil, map[string]any{"decision": "followup", "followup_text": strings.Repeat("x", maxProvableChars+1), "followup_request_id": "f-1"})
	if lcOf(t, err).Kind != ports.LcUnprocessable {
		t.Fatalf("oversized followup: %v", err)
	}
	for i, body := range []map[string]any{
		{"target_bot_id": "worker", "text": "x", "client_request_id": "has space"},
		{"target_bot_id": "worker", "text": "x", "client_request_id": "c-1", "kind": "other"},
	} {
		_, err := e.call(postAssignment, http.MethodPost, "/api/supervisor/assignments", nil, body)
		if lcOf(t, err).Kind != ports.LcBad {
			t.Fatalf("assign case %d: %v", i, err)
		}
	}
	if n := e.scalarInt("SELECT COUNT(*) FROM supervisor_reviews"); n != 0 || len(c.assigned) != 0 {
		t.Fatalf("reviews=%d assigned=%d", n, len(c.assigned))
	}
}

func TestFollowupReplayRequiresTheSameInstructionAndRequestID(t *testing.T) {
	e := newEnv(t)
	c, _ := e.wire()
	id := e.assignment("awaiting_review")
	body := map[string]any{"decision": "followup", "followup_text": "再做 Y", "followup_request_id": "fu-1"}
	first, err := e.review(id, nil, body)
	if err != nil {
		t.Fatal(err)
	}
	if first["status"] != "superseded" || len(c.dispatched) != 1 {
		t.Fatalf("first = %v dispatched=%v", first, c.dispatched)
	}
	again, err := e.review(id, nil, body)
	if err != nil || again["idempotent"] != true {
		t.Fatalf("again = %v %v", again, err)
	}
	_, err = e.review(id, nil, map[string]any{"decision": "followup", "followup_text": "別的", "followup_request_id": "fu-1"})
	wantLc(t, err, ports.LcConflict, "followup_mismatch")
}

func TestAClosedOrExecutingAssignmentIsNotReDecided(t *testing.T) {
	e := newEnv(t)
	e.wire()
	running := e.assignment("delivered")
	_, err := e.review(running, nil, map[string]any{"decision": "accept"})
	wantLc(t, err, ports.LcConflict, "still_executing")
	out, err := e.review(running, nil, map[string]any{"decision": "cancel"})
	if err != nil || out["may_still_be_running"] != true {
		t.Fatalf("cancel = %v %v", out, err)
	}
	_, err = e.review(running, nil, map[string]any{"decision": "accept"})
	wantLc(t, err, ports.LcConflict, "already_closed")
}

func TestACancelThatRevokedTheQueuedTurnDoesNotLeaveAStillRunningWarning(t *testing.T) {
	e := newEnv(t)
	_, turns := e.wire()
	id := e.assignment("delivered")
	e.exec("UPDATE supervisor_assignments SET turn_id='t-1' WHERE id=?", id)
	why := "withdrawn"
	turns.why, turns.revoked = &why, true
	out, err := e.review(id, nil, map[string]any{"decision": "cancel"})
	if err != nil {
		t.Fatal(err)
	}
	if out["revoked_turn_id"] != "t-1" || out["warning"] != nil {
		t.Fatalf("out = %v", out)
	}
	ev := e.scalarString("SELECT evidence FROM supervisor_reviews WHERE assignment_id=?", id)
	if !strings.Contains(ev, "已撤回") || strings.Contains(ev, "still running") {
		t.Fatalf("evidence = %q", ev)
	}
}

func TestAnUnreadableActorRoleDoesNotWriteAReviewOrAnAssignment(t *testing.T) {
	e := newEnv(t)
	c, _ := e.wire()
	e.agmRole()
	e.bot("resp", "resp", "resp-tok")
	if err := store.SetRoleEnv(e.ctx, e.store, store.RoleResponder, "resp", "p-agm", "/tmp"); err != nil {
		t.Fatal(err)
	}
	h := botHeaders("resp", "resp-tok")
	id := e.assignment("awaiting_review")
	e.ddl("ALTER TABLE supervisor_roles RENAME TO supervisor_roles_hidden")
	_, err := e.review(id, h, map[string]any{"decision": "accept", "actor": "AGM:patrol"})
	if lcOf(t, err).Kind != ports.LcUpstream {
		t.Fatalf("review: %v", err)
	}
	_, err = e.call(postAssignment, http.MethodPost, "/api/supervisor/assignments", h, map[string]any{"target_bot_id": "worker", "text": "x", "client_request_id": "c-615"})
	if lcOf(t, err).Kind != ports.LcUpstream || len(c.assigned) != 0 {
		t.Fatalf("assign: %v", err)
	}
	e.ddl("ALTER TABLE supervisor_roles_hidden RENAME TO supervisor_roles")
	if _, err := e.review(id, h, map[string]any{"decision": "accept", "actor": "user"}); err != nil {
		t.Fatal(err)
	}
	if got := e.scalarString("SELECT actor FROM supervisor_reviews WHERE assignment_id=?", id); got != store.SupervisorID+":responder" {
		t.Fatalf("actor = %q", got)
	}
	if _, err := e.call(postAssignment, http.MethodPost, "/api/supervisor/assignments", h, map[string]any{"target_bot_id": "worker", "text": "x", "client_request_id": "c-615"}); err != nil {
		t.Fatal(err)
	}
	if rr := c.assigned[0].ReviewRole; rr == nil || *rr != store.RoleResponder {
		t.Fatalf("review role = %v", rr)
	}
}

func TestStartAndStopSurfaceTheIntentFailureFromTheController(t *testing.T) {
	e := newEnv(t)
	c, _ := e.wire()
	c.stopErr = errors.New("could not persist desired_running")
	if _, err := e.call(postStop, http.MethodPost, "/api/supervisor/stop", nil, nil); err == nil || !strings.Contains(err.Error(), "desired_running") {
		t.Fatalf("stop: %v", err)
	}
	if out, err := e.call(postStart, http.MethodPost, "/api/supervisor/start", nil, nil); err != nil || out["status"] != "ok" {
		t.Fatalf("start: %v %v", out, err)
	}
	e.rt.Controller = nil
	_, err := e.call(postStart, http.MethodPost, "/api/supervisor/start", nil, nil)
	wantLc(t, err, ports.LcUnavailable, "not_wired")
}

func TestRenewDoesNotTakeForceEvenFromAnAgmRole(t *testing.T) {
	e := newEnv(t)
	e.wire()
	_, err := e.call(postLeaseRenew, http.MethodPost, "/api/supervisor/leases/rebuild/renew", e.agmRole(), map[string]any{"owner": "AGM", "fence": 1, "force": true})
	if lcOf(t, err).Kind != ports.LcBad {
		t.Fatalf("renew force: %v", err)
	}
}

func TestRenewalRefusesAMissingApprovalWithoutExtendingTheLease(t *testing.T) {
	e := newEnv(t)
	e.wire()
	_, err := e.call(postLeaseRenew, http.MethodPost, "/api/supervisor/leases/rebuild/renew", nil, map[string]any{"owner": "fixer", "fence": 1, "lease_token": "t"})
	wantLc(t, err, ports.LcConflict, "approval_missing")
}

func TestAForcedReleaseNeedsARoleAndAReason(t *testing.T) {
	e := newEnv(t)
	e.wire()
	path := "/api/supervisor/leases/rebuild/release"
	_, err := e.call(postLeaseRelease, http.MethodPost, path, nil, map[string]any{"owner": "x", "fence": 1, "force": true, "reason": "r"})
	wantLc(t, err, ports.LcForbidden, "lease_force_forbidden")
	h := e.agmRole()
	_, err = e.call(postLeaseRelease, http.MethodPost, path, h, map[string]any{"owner": "x", "fence": 1, "force": true})
	if lcOf(t, err).Kind != ports.LcBad {
		t.Fatalf("no reason: %v", err)
	}
	if n := e.scalarInt("SELECT COUNT(*) FROM supervisor_notes WHERE kind='lease_force_release'"); n != 0 {
		t.Fatalf("notes = %d", n)
	}
}
