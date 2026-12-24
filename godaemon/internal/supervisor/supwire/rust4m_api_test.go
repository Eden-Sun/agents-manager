package supwire

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c6"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func userHeaders() http.Header {
	h := http.Header{}
	h.Set("X-AM-Token", routeUIToken)
	return h
}

func (e *env) patrolHeaders() http.Header {
	e.t.Helper()
	var id string
	if err := e.conn.QueryRow("SELECT id FROM bots WHERE hook_token='agm-tok' LIMIT 1").Scan(&id); err == nil {
		h := http.Header{}
		h.Set("X-AM-Bot-Id", id)
		h.Set("X-AM-Bot-Token", "agm-tok")
		return h
	}
	id = db.NewULID()
	e.exec("INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('p-agm','/tmp/p-agm','AGM',?)", db.Now())
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p-agm','AGM','claude','agm-tok',?)", id, db.Now())
	if err := store.SetEnv(e.ctx, e.store, id, "p-agm", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetRoleEnv(e.ctx, e.store, store.RolePatrol, id, "p-agm", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	h := http.Header{}
	h.Set("X-AM-Bot-Id", id)
	h.Set("X-AM-Bot-Token", "agm-tok")
	return h
}

func (e *env) verifiedApproval(requester, purpose, scope string, commit *string) store.Approval {
	e.t.Helper()
	e.exec("INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('p-requester','/tmp/nr-requester','requester',?)", db.Now())
	e.exec("INSERT OR IGNORE INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p-requester',?,'claude','requester-tok',?)", requester, requester, db.Now())
	out, err := store.CreateApproval(e.ctx, e.store, store.ApprovalRequest{
		Requester: requester, Purpose: purpose, Scope: scope, TargetCommit: commit,
		Principal: &store.ApprovalPrincipal{Kind: "bot", BotID: requester},
	}, true)
	if err != nil {
		e.t.Fatal(err)
	}
	return out.Approval
}

func (e *env) approve(id string) {
	e.t.Helper()
	if _, err := store.DecideApprovalFrom(e.ctx, e.store, id, "pending", "approved", "AGM", nil, nil); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) heldLease(approval string) *store.Lease {
	e.t.Helper()
	lease, err := store.AcquireLease(e.ctx, e.store, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "runner", ApprovalID: &approval, ExpiresAt: db.IsoIn(900), Detail: map[string]any{}})
	if err != nil || lease == nil {
		e.t.Fatalf("AcquireLease = %+v, %v", lease, err)
	}
	return lease
}

func (e *env) lease(resource string) *store.Lease {
	e.t.Helper()
	l, err := store.LeaseByResource(e.ctx, e.store, resource)
	if err != nil || l == nil {
		e.t.Fatalf("LeaseByResource(%s) = %+v, %v", resource, l, err)
	}
	return l
}

func (e *env) approvalStatus(id string) string {
	e.t.Helper()
	a, err := store.ApprovalByID(e.ctx, e.store, id)
	if err != nil || a == nil {
		e.t.Fatalf("ApprovalByID(%s) = %+v, %v", id, a, err)
	}
	return a.Status
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	return out
}

func leaseBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestOnlyTheHolderCanGiveAMaintenanceWindowBack(t *testing.T) {
	e := newEnv(t)
	unhandled := routed(t, e, e.build())
	ap := e.verifiedApproval("runner", "rebuild", "daemon", nil)
	e.approve(ap.ID)
	lease := e.heldLease(ap.ID)
	if lease.LeaseToken == nil {
		t.Fatal("acquire must hand out a token")
	}
	token := *lease.LeaseToken
	const path = "/api/supervisor/leases/rebuild/release"

	rec := send(http.MethodPost, path, leaseBody(t, map[string]any{"owner": "runner", "fence": lease.Fence}), userHeaders())
	if rec.Code != http.StatusForbidden || decodeBody(t, rec)["reason"] != "lease_token_required" {
		t.Fatalf("release without a token = %d %s", rec.Code, rec.Body)
	}
	if e.lease("rebuild").ReleasedAt != nil {
		t.Fatal("a refused release must leave the lease alone")
	}

	rec = send(http.MethodPost, path, leaseBody(t, map[string]any{"owner": "runner", "fence": lease.Fence, "lease_token": strings.Repeat("0", len(token))}), userHeaders())
	if rec.Code != http.StatusForbidden || decodeBody(t, rec)["reason"] != "lease_token_mismatch" {
		t.Fatalf("release with a same-length wrong token = %d %s", rec.Code, rec.Body)
	}
	if e.lease("rebuild").ReleasedAt != nil {
		t.Fatal("a refused release must leave the lease alone")
	}
	if got := e.approvalStatus(ap.ID); got != "approved" {
		t.Fatalf("a refused release must not consume the approval: %s", got)
	}

	rec = send(http.MethodPost, path, leaseBody(t, map[string]any{"owner": "runner", "fence": lease.Fence, "lease_token": token}), userHeaders())
	if rec.Code != http.StatusOK || decodeBody(t, rec)["released"] != true {
		t.Fatalf("release with the token = %d %s", rec.Code, rec.Body)
	}
	if e.lease("rebuild").ReleasedAt == nil {
		t.Fatal("the lease must be released")
	}
	if got := e.approvalStatus(ap.ID); got != "consumed" {
		t.Fatalf("giving the window back consumes its approval: %s", got)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("Go-owned requests reached no Go handler: %v", seen)
	}
}

func TestALeaseTakenBeforeTokensExistedCanStillBeReturned(t *testing.T) {
	e := newEnv(t)
	unhandled := routed(t, e, e.build())
	ap := e.verifiedApproval("runner", "rebuild", "daemon", nil)
	e.approve(ap.ID)
	lease := e.heldLease(ap.ID)
	e.exec("UPDATE supervisor_leases SET lease_token=NULL WHERE resource='rebuild'")

	rec := send(http.MethodPost, "/api/supervisor/leases/rebuild/release", leaseBody(t, map[string]any{"owner": "runner", "fence": lease.Fence}), userHeaders())
	if rec.Code != http.StatusOK || decodeBody(t, rec)["released"] != true {
		t.Fatalf("a lease without a stored token must still be returnable = %d %s", rec.Code, rec.Body)
	}
	if e.lease("rebuild").ReleasedAt == nil {
		t.Fatal("the lease must be released")
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("Go-owned requests reached no Go handler: %v", seen)
	}
}

func TestAForcedReleaseNeedsAnAgmRoleAndAReasonAndLeavesANote(t *testing.T) {
	e := newEnv(t)
	unhandled := routed(t, e, e.build())
	ap := e.verifiedApproval("runner", "rebuild", "daemon", nil)
	e.approve(ap.ID)
	lease := e.heldLease(ap.ID)
	const path = "/api/supervisor/leases/rebuild/release"

	rec := send(http.MethodPost, path, leaseBody(t, map[string]any{"owner": "someone-else", "fence": lease.Fence, "force": true, "reason": "我想收掉"}), userHeaders())
	if rec.Code != http.StatusForbidden || decodeBody(t, rec)["reason"] != "lease_force_forbidden" {
		t.Fatalf("force without an AGM role = %d %s", rec.Code, rec.Body)
	}
	if e.lease("rebuild").ReleasedAt != nil {
		t.Fatal("a refused force must leave the lease alone")
	}

	agm := e.patrolHeaders()
	rec = send(http.MethodPost, path, leaseBody(t, map[string]any{"owner": "agm", "fence": lease.Fence, "force": true}), agm)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("force without a reason = %d %s", rec.Code, rec.Body)
	}
	if e.lease("rebuild").ReleasedAt != nil {
		t.Fatal("a refused force must leave the lease alone")
	}

	rec = send(http.MethodPost, path, leaseBody(t, map[string]any{"owner": "agm", "fence": lease.Fence, "force": true, "reason": "持有者的 pane 不在了"}), agm)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["released"] != true {
		t.Fatalf("force with a role and a reason = %d %s", rec.Code, rec.Body)
	}
	var raw string
	if err := e.conn.QueryRow("SELECT body FROM supervisor_notes WHERE kind='lease_force_release'").Scan(&raw); err != nil {
		t.Fatalf("the forced release must leave an audit note: %v", err)
	}
	var note map[string]any
	if err := json.Unmarshal([]byte(raw), &note); err != nil {
		t.Fatal(err)
	}
	if note["reason"] != "持有者的 pane 不在了" || note["by_role"] != "patrol" {
		t.Fatalf("note = %v", note)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("Go-owned requests reached no Go handler: %v", seen)
	}
}

func TestARenewalRefusesARevokedThenAMissingApprovalWithoutExtendingTheLease(t *testing.T) {
	e := newEnv(t)
	unhandled := routed(t, e, e.build())
	ap := e.verifiedApproval("owner", "rebuild", "test", nil)
	e.approve(ap.ID)
	lease, err := store.AcquireLease(e.ctx, e.store, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "owner", ApprovalID: &ap.ID, ExpiresAt: db.IsoIn(60), Detail: map[string]any{}})
	if err != nil || lease == nil {
		t.Fatalf("AcquireLease = %+v, %v", lease, err)
	}
	if _, err := store.DecideApprovalFrom(e.ctx, e.store, ap.ID, "approved", "revoked", "AGM", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"approval_revoked", "approval_missing"} {
		rec := send(http.MethodPost, "/api/supervisor/leases/rebuild/renew", leaseBody(t, map[string]any{"owner": "owner", "fence": lease.Fence, "ttl_secs": 3600}), userHeaders())
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: renew = %d %s", want, rec.Code, rec.Body)
		}
		if got := e.lease("rebuild").ExpiresAt; !reflect.DeepEqual(got, lease.ExpiresAt) {
			t.Fatalf("%s: a refused renewal moved expires_at %v -> %v", want, lease.ExpiresAt, got)
		}
		e.exec("DELETE FROM supervisor_approvals WHERE id=?", ap.ID)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("Go-owned requests reached no Go handler: %v", seen)
	}
}

func TestRevokingAnApprovalKeepsTheWholeHistory(t *testing.T) {
	e := newEnv(t)
	unhandled := routed(t, e, e.build())
	commit := "abc123"
	id := e.verifiedApproval("fixer", "rebuild", "release", &commit).ID
	decide := func(decision, actor string, h http.Header) *httptest.ResponseRecorder {
		return send(http.MethodPost, "/api/supervisor/approvals/"+id+"/decide", leaseBody(t, map[string]any{"decision": decision, "actor": actor}), h)
	}
	if rec := decide("approve", "AGM:responder", e.patrolHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %s", rec.Code, rec.Body)
	}
	rec := decide("revoke", "AGM:patrol", userHeaders())
	out := decodeBody(t, rec)
	if rec.Code != http.StatusOK || out["status"] != "revoked" || out["decided_from"] != "approved" {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	rec = send(http.MethodGet, "/api/supervisor/approvals", "", userHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	approvals, _ := decodeBody(t, rec)["approvals"].([]any)
	if len(approvals) == 0 {
		t.Fatalf("list = %s", rec.Body)
	}
	first, _ := approvals[0].(map[string]any)
	decisions, _ := first["decisions"].([]any)
	var pairs [][2]string
	var actors []any
	for _, d := range decisions {
		m, _ := d.(map[string]any)
		from, _ := m["from"].(string)
		to, _ := m["to"].(string)
		pairs = append(pairs, [2]string{from, to})
		actors = append(actors, m["actor"])
	}
	if want := [][2]string{{"pending", "approved"}, {"approved", "revoked"}}; !reflect.DeepEqual(pairs, want) {
		t.Fatalf("decisions = %v", decisions)
	}
	if want := []any{supervisorinbox.SupervisorID + ":patrol", "user(AGM:patrol)"}; !reflect.DeepEqual(actors, want) {
		t.Fatalf("actors = %v, want %v", actors, want)
	}
	if rec := decide("approve", "AGM:patrol", e.patrolHeaders()); rec.Code == http.StatusOK {
		t.Fatalf("a revoked approval cannot be approved again: %s", rec.Body)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("Go-owned requests reached no Go handler: %v", seen)
	}
}

func TestAUserPrincipalIsIndependentOfBotDisplayNames(t *testing.T) {
	e := newEnv(t)
	unhandled := routed(t, e, e.build())
	role := e.patrolHeaders()
	e.exec("UPDATE bots SET name='principal:user'")
	rec := send(http.MethodPost, "/api/supervisor/approvals", `{"requester":"principal:user","purpose":"rebuild","scope":"daemon"}`, userHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("approval = %d %s", rec.Code, rec.Body)
	}
	id, _ := decodeBody(t, rec)["id"].(string)
	rec = send(http.MethodPost, "/api/supervisor/approvals/"+id+"/decide", `{"decision":"approve"}`, role)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["status"] != "approved" {
		t.Fatalf("a bot renamed principal:user must not make the user's own request look self-approved: %d %s", rec.Code, rec.Body)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("Go-owned requests reached no Go handler: %v", seen)
	}
}

func TestTheSafetyQueryExcludesOnlyTheRequestedBotsAndMatchesTheAcquireProbe(t *testing.T) {
	e := newEnv(t)
	w := e.build()
	unhandled := routed(t, e, w)
	now := db.Now()
	for _, id := range []string{"builder", "manager", "user"} {
		e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p',?,'claude','t',?)", id, id, now)
		e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,'running','working',?)", id, id, now)
		e.exec("INSERT INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", id, id, now)
		e.exec("INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at) VALUES (?,?,?,'web','in_flight',?)", id, id, id, now)
	}
	get := func(query string) map[string]any {
		t.Helper()
		rec := send(http.MethodGet, "/api/supervisor/maintenance/safety"+query, "", userHeaders())
		if rec.Code != http.StatusOK {
			t.Fatalf("safety%s = %d %s", query, rec.Code, rec.Body)
		}
		return decodeBody(t, rec)
	}
	all := get("")
	if all["safe"] != false || len(all["working"].([]any)) != 3 || !reflect.DeepEqual(all["excluded_bot_ids"], []any{}) {
		t.Fatalf("all = %v", all)
	}
	const q = "?exclude=builder%2C%20manager%20%2Cbuilder%2C%2C"
	filtered := get(q)
	if !reflect.DeepEqual(filtered["excluded_bot_ids"], []any{"builder", "manager"}) {
		t.Fatalf("excluded_bot_ids = %v", filtered["excluded_bot_ids"])
	}
	if filtered["safe"] != false || len(filtered["working"].([]any)) != 1 {
		t.Fatalf("the user's own work is still protected: %v", filtered)
	}
	inFlight, _ := filtered["in_flight"].([]any)
	if len(inFlight) != 1 || inFlight[0].(map[string]any)["bot_id"] != "user" {
		t.Fatalf("in_flight = %v", filtered["in_flight"])
	}
	probe, err := w.Maint.Safety(e.ctx, []string{"builder", "manager"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	probeJSON, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	var acquire map[string]any
	if err := json.Unmarshal(probeJSON, &acquire); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"safe", "working", "in_flight", "unreadable"} {
		if !reflect.DeepEqual(filtered[field], acquire[field]) {
			t.Fatalf("%s: GET %v, acquire probe %v", field, filtered[field], acquire[field])
		}
	}
	e.exec("UPDATE runs SET agent_status='idle' WHERE id='user'")
	e.exec("UPDATE turns SET status='completed' WHERE id='user'")
	if got := get(q)["safe"]; got != true {
		t.Fatalf("with only excluded bots busy the window is safe: %v", got)
	}
	if got := get("")["safe"]; got != false {
		t.Fatalf("without the exclusion it is not: %v", got)
	}
	if n := e.count("SELECT COUNT(*) FROM supervisor_leases WHERE owner IS NOT NULL"); n != 0 {
		t.Fatalf("the preflight never acquires a lease: %d", n)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("Go-owned requests reached no Go handler: %v", seen)
	}
}
