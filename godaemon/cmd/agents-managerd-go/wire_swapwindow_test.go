package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywait"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/phoneuse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
)

const swapPath = "/api/services/daemon-swap/restart-window"

type swapFixture struct {
	t       *testing.T
	c       *core
	handler http.Handler
}

func swapNew(t *testing.T) *swapFixture {
	t.Helper()
	c := shadowCore(t, nil)
	c.phone.StartAt(time.Now().Add(-time.Hour))
	unhandled := depstest.Live(t, deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed(supUIToken), ServiceTokens: map[string]auth.Token{"daemon-swap": auth.Fixed("swap-token"), "herdr-upgrade": auth.Fixed("herdr-token")}})
	t.Cleanup(func() {
		if seen := unhandled.Seen(); len(seen) != 0 {
			t.Errorf("requests that reached no Go handler: %v", seen)
		}
	})
	f := &swapFixture{t, c, routes.Handler(http.NotFoundHandler())}
	f.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('swap-p','/tmp/swap','swap',?)", db.Now())
	f.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('swap-b','swap-p','swap-b','claude','bot-token',?)", db.Now())
	return f
}
func (f *swapFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.c.conn.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *swapFixture) count(q string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.c.conn.QueryRow(q, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}
func swapService(id, token string) http.Header {
	h := http.Header{}
	h.Set("X-AM-Service-Id", id)
	h.Set("X-AM-Service-Token", token)
	return h
}
func (f *swapFixture) post(path string, h http.Header, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest("POST", path, strings.NewReader(string(data)))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range h {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}
func (f *swapFixture) ask(owner, commit string) *httptest.ResponseRecorder {
	return f.post(swapPath, swapService("daemon-swap", "swap-token"), map[string]any{"owner": owner, "commit": commit})
}
func swapMap(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}
func swapChild(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("%s missing: %v", key, m)
	}
	return v
}
func (f *swapFixture) busy() {
	f.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('swap-run','swap-b','running','working',?)", db.Now())
}
func (f *swapFixture) phoneInUse() *phoneuse.Page {
	page := f.c.phone.Open()
	page.Report([]byte(`{"type":"phone_use","phone":true,"visible":true,"idle_ms":0}`))
	return page
}
func swapReason(m map[string]any) string {
	if s, ok := m["reason"].(string); ok {
		return s
	}
	if d, ok := m["detail"].(map[string]any); ok {
		if s, ok := d["reason"].(string); ok {
			return s
		}
	}
	return ""
}

func TestSwapWindowServiceOwnershipAndApproval(t *testing.T) {
	f := swapNew(t)
	user := userHeader()
	bot := http.Header{}
	bot.Set("X-AM-Bot-Id", "swap-b")
	bot.Set("X-AM-Bot-Token", "bot-token")
	for _, h := range []http.Header{user, bot, swapService("herdr-upgrade", "herdr-token")} {
		w := f.post(swapPath, h, map[string]any{"owner": "ops", "commit": "abc1234"})
		if w.Code != 403 {
			t.Fatalf("unauthorized = %d %s", w.Code, w.Body)
		}
	}
	w := f.ask("ops", "abc1234")
	if w.Code != 200 {
		t.Fatalf("first = %d %s", w.Code, w.Body)
	}
	m := swapMap(t, w)
	lease := swapChild(t, m, "lease")
	ap := swapChild(t, m, "approval")
	token, ok := m["lease_token"].(string)
	if lease["held"] != true || !ok || token == "" || ap["decided_by"] != "service(daemon-swap)" || ap["purpose"] != "restart" {
		t.Fatalf("result = %v", m)
	}
	if w = f.ask("other", "abc1234"); w.Code != 409 {
		t.Fatalf("other = %d %s", w.Code, w.Body)
	}
	if n := f.count("SELECT count(*) FROM supervisor_approvals WHERE status='approved'"); n != 1 {
		t.Fatalf("approved=%d", n)
	}
}
func TestSwapWindowRetryKeepsLeaseAndApproval(t *testing.T) {
	f := swapNew(t)
	w := f.ask("ops", "abc1234")
	if w.Code != 200 {
		t.Fatalf("first=%d %s", w.Code, w.Body)
	}
	m := swapMap(t, w)
	ap := swapChild(t, m, "approval")
	lease := swapChild(t, m, "lease")
	retry := f.ask("ops", "abc1234")
	if retry.Code != 409 || swapReason(swapMap(t, retry)) != "lease_held" {
		t.Fatalf("retry=%d %s", retry.Code, retry.Body)
	}
	if n := f.count("SELECT count(*) FROM supervisor_approvals WHERE id=? AND status='approved'", ap["id"]); n != 1 {
		t.Fatalf("approval count=%d", n)
	}
	renew := f.post("/api/supervisor/leases/restart/renew", swapService("daemon-swap", "swap-token"), map[string]any{"owner": "ops", "fence": lease["fence"], "lease_token": m["lease_token"], "ttl_secs": 600})
	if renew.Code != 200 {
		t.Fatalf("renew=%d %s", renew.Code, renew.Body)
	}
}
func TestSwapWindowIgnoresBusyBotsWhenThePhoneIsFree(t *testing.T) {
	f := swapNew(t)
	f.busy()
	w := f.ask("ops", "abc1234")
	if w.Code != 200 || swapChild(t, swapMap(t, w), "safety")["escalated"] != true {
		t.Fatalf("busy=%d %s", w.Code, w.Body)
	}
}
func TestSwapWindowWaitsForThePhone(t *testing.T) {
	f := swapNew(t)
	page := f.phoneInUse()
	preflight := func() *httptest.ResponseRecorder {
		return f.post(swapPath, swapService("daemon-swap", "swap-token"), map[string]any{"owner": "ops", "commit": "abc1234", "preflight": true})
	}
	for name, w := range map[string]*httptest.ResponseRecorder{"preflight": preflight(), "window": f.ask("ops", "abc1234")} {
		if w.Code != 409 || swapReason(swapMap(t, w)) != "not_idle" || swapChild(t, swapDetail(swapMap(t, w)), "safety")["phone_blocks"] != true {
			t.Fatalf("%s with the phone in use=%d %s", name, w.Code, w.Body)
		}
	}
	if n := f.count("SELECT count(*) FROM supervisor_leases"); n != 0 {
		t.Fatalf("a refused deploy left %d leases", n)
	}
	wait, ok := f.c.deploy.wait.View().(map[string]any)
	if !ok || wait["phase"] != deploywait.PhaseWaiting {
		t.Fatalf("the page is not told about the wait: %v", f.c.deploy.wait.View())
	}
	page.Close()
	if w := preflight(); w.Code != 200 || swapMap(t, w)["ready"] != true || f.count("SELECT count(*) FROM supervisor_leases") != 0 {
		t.Fatalf("preflight with the phone free=%d %s", w.Code, w.Body)
	}
	if w := f.ask("ops", "abc1234"); w.Code != 200 {
		t.Fatalf("phone free=%d %s", w.Code, w.Body)
	}
	if n := f.count("SELECT count(*) FROM supervisor_inbox WHERE kind='deploy_waiting'"); n != 0 {
		t.Fatalf("AGM was woken %d times", n)
	}
}
func TestSwapNowOverridesThePhone(t *testing.T) {
	f := swapNew(t)
	f.busy()
	f.phoneInUse()
	if w := f.ask("ops", "abc1234"); w.Code != 409 {
		t.Fatalf("phone in use=%d %s", w.Code, w.Body)
	}
	id := f.c.deploy.wait.View().(map[string]any)["id"].(string)
	if _, err := f.c.deploy.wait.Escalate(context.Background(), id, false); err != nil {
		t.Fatal(err)
	}
	w := f.ask("ops", "abc1234")
	if w.Code != 200 {
		t.Fatalf("swap now=%d %s", w.Code, w.Body)
	}
	approval := swapChild(t, swapMap(t, w), "approval")["id"].(string)
	owner := "ops"
	again, err := f.c.sup.w.Maint.Safety(context.Background(), nil, &approval, &owner)
	if err != nil || again["safe"] != true || again["phone_blocks"] != false {
		t.Fatalf("the recheck must see the same go-ahead: %v %v", again, err)
	}
}
func TestSwapWindowSettlesAfterARestart(t *testing.T) {
	f := swapNew(t)
	f.c.phone.StartAt(time.Now())
	if w := f.ask("ops", "abc1234"); w.Code != 409 {
		t.Fatalf("right after a restart=%d %s", w.Code, w.Body)
	}
	f.c.phone.StartAt(time.Now().Add(-phoneuse.Settle))
	if w := f.ask("ops", "abc1234"); w.Code != 200 {
		t.Fatalf("settled=%d %s", w.Code, w.Body)
	}
}
func swapDetail(m map[string]any) map[string]any {
	if d, ok := m["detail"].(map[string]any); ok {
		return d
	}
	return m
}
func swapApproval(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	d := swapDetail(swapMap(t, w))
	s := swapChild(t, d, "safety")
	id, ok := s["escalation_approval_id"].(string)
	if !ok || id == "" {
		t.Fatalf("no escalation id: %s", w.Body)
	}
	return id
}
func TestSwapWindowReusesApprovalAndSupersedesOldCommit(t *testing.T) {
	f := swapNew(t)
	f.busy()
	page := f.phoneInUse()
	a := f.ask("ops", "c1c1c1c1")
	b := f.ask("ops", "c1c1c1c1")
	if a.Code != 409 || b.Code != 409 || swapReason(swapMap(t, a)) != "not_idle" {
		t.Fatalf("busy=%d %s / %d %s", a.Code, a.Body, b.Code, b.Body)
	}
	id := swapApproval(t, a)
	if swapApproval(t, b) != id {
		t.Fatal("approval not reused")
	}
	if f.count("SELECT count(*) FROM supervisor_approvals WHERE id=? AND status='approved'", id) != 1 {
		t.Fatal("approval lost")
	}
	old := db.IsoIn(-31 * 60)
	f.exec("UPDATE supervisor_approvals SET decided_at=?,created_at=? WHERE id=?", old, old, id)
	page.Close()
	w := f.ask("ops", "c2c2c2c2")
	if w.Code != 200 || swapChild(t, swapMap(t, w), "lease")["held"] != true {
		t.Fatalf("new=%d %s", w.Code, w.Body)
	}
	if f.count("SELECT count(*) FROM supervisor_approvals WHERE id=? AND status='superseded'", id) != 1 {
		t.Fatal("old approval not superseded")
	}
}
func TestSwapWindowPreservesApprovalAfterUnreadableLease(t *testing.T) {
	f := swapNew(t)
	l3DDL(t, f.c, "ALTER TABLE supervisor_leases RENAME TO swap_missing_leases")
	w := f.ask("ops", "abc1234")
	if w.Code != 502 && w.Code != 503 {
		t.Fatalf("unreadable=%d %s", w.Code, w.Body)
	}
	var id string
	if err := f.c.conn.QueryRow("SELECT id FROM supervisor_approvals WHERE status='approved'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	l3DDL(t, f.c, "ALTER TABLE swap_missing_leases RENAME TO supervisor_leases")
	w = f.ask("ops", "abc1234")
	if w.Code != 200 {
		t.Fatalf("retry=%d %s", w.Code, w.Body)
	}
	m := swapMap(t, w)
	if swapChild(t, m, "approval")["id"] != id || swapChild(t, m, "lease")["held"] != true || f.count("SELECT count(*) FROM supervisor_approvals") != 1 {
		t.Fatalf("retry=%v", m)
	}
}
func TestSwapWindowContinuesWaitingAfterRelease(t *testing.T) {
	f := swapNew(t)
	first := f.ask("ops", "d4d4d4d4")
	if first.Code != 200 {
		t.Fatalf("first=%d %s", first.Code, first.Body)
	}
	m := swapMap(t, first)
	a1 := swapChild(t, m, "approval")["id"].(string)
	lease := swapChild(t, m, "lease")
	f.exec("UPDATE supervisor_approvals SET wait_since=? WHERE id=?", db.IsoIn(-20), a1)
	f.busy()
	page := f.phoneInUse()
	release := f.post("/api/supervisor/leases/restart/release", swapService("daemon-swap", "swap-token"), map[string]any{"owner": "ops", "fence": lease["fence"], "lease_token": m["lease_token"]})
	if release.Code != 200 {
		t.Fatalf("release=%d %s", release.Code, release.Body)
	}
	var since string
	if err := f.c.conn.QueryRow("SELECT COALESCE(wait_since,decided_at,created_at) FROM supervisor_approvals WHERE id=? AND status='consumed'", a1).Scan(&since); err != nil {
		t.Fatal(err)
	}
	second := f.ask("ops", "d4d4d4d4")
	if second.Code != 409 || swapReason(swapMap(t, second)) != "not_idle" {
		t.Fatalf("second=%d %s", second.Code, second.Body)
	}
	a2 := swapApproval(t, second)
	var since2 string
	if err := f.c.conn.QueryRow("SELECT COALESCE(wait_since,decided_at,created_at) FROM supervisor_approvals WHERE id=?", a2).Scan(&since2); err != nil || since2 != since {
		t.Fatalf("since=%q second=%q err=%v", since, since2, err)
	}
	if d := swapDetail(swapMap(t, second)); d["escalates_at"] != nil {
		t.Fatalf("time does not release the phone, so no deadline may be promised: %v", d)
	}
	f.exec("UPDATE supervisor_approvals SET wait_since=? WHERE id=?", db.IsoIn(-31*60), a2)
	page.Close()
	last := f.ask("ops", "d4d4d4d4")
	if last.Code != 200 {
		t.Fatalf("escalated=%d %s", last.Code, last.Body)
	}
	v := swapMap(t, last)
	if swapChild(t, v, "approval")["id"] != a2 || swapChild(t, v, "safety")["escalated"] != true {
		t.Fatalf("escalated=%v", v)
	}
	data, err := os.ReadFile(filepath.Join(f.c.shadowRoot, deploywait.File))
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err = json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	if state["auto_escalated"] != true {
		t.Fatalf("deploy wait=%v", state)
	}
}
func TestSwapWindowServiceCredentialsAreScoped(t *testing.T) {
	f := swapNew(t)
	svc := swapService("daemon-swap", "swap-token")
	if w := f.post("/api/services/daemon-swap/probe/missing", svc, map[string]any{}); w.Code != 404 {
		t.Fatalf("probe=%d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/bots/swap-b/prompt", "/api/bots/swap-b/stop", "/api/services/herdr-upgrade/resume/swap-b", "/api/services/herdr-upgrade/notify"} {
		if w := f.post(path, svc, map[string]any{}); w.Code != 403 {
			t.Fatalf("%s=%d %s", path, w.Code, w.Body)
		}
	}
	for _, h := range []http.Header{swapService("daemon-swap", "herdr-token"), swapService("unknown", "swap-token")} {
		if w := f.post("/api/services/daemon-swap/probe/missing", h, map[string]any{}); w.Code != 401 {
			t.Fatalf("invalid=%d %s", w.Code, w.Body)
		}
	}
}
func TestSwapWindowRejectsInvalidCommit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		headers http.Header
		message string
	}{
		{"restart_window", swapPath, swapService("daemon-swap", "swap-token"), "commit 要是 7～64 碼十六進位的 git sha"},
		{"lease_acquire", "/api/supervisor/leases/restart/acquire", userHeader(), "commit must be 7-64 hex characters (a git sha)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := swapNew(t)
			body := map[string]any{"owner": "ops", "commit": "main"}
			if tc.name == "lease_acquire" {
				body["approval_id"] = "missing"
			}
			w := f.post(tc.path, tc.headers, body)
			m := swapMap(t, w)
			if w.Code != http.StatusBadRequest || len(m) != 2 || m["error"] != "bad_request" || m["message"] != tc.message {
				t.Fatalf("invalid commit = %d %s, want 400 bad_request with %q", w.Code, w.Body, tc.message)
			}
			if approvals, leases := f.count("SELECT count(*) FROM supervisor_approvals"), f.count("SELECT count(*) FROM supervisor_leases"); approvals != 0 || leases != 0 {
				t.Fatalf("invalid commit wrote %d approvals and %d leases", approvals, leases)
			}
		})
	}
}

func TestSwapWindowUnreadableStateFailsClosed(t *testing.T) {
	f := swapNew(t)
	w := f.ask("ops", "abc1234")
	if w.Code != 200 {
		t.Fatalf("open=%d %s", w.Code, w.Body)
	}
	heldResp := f.post("/api/bots/swap-b/prompt", userHeader(), map[string]any{"text": "hello", "client_request_id": "held"})
	if heldResp.Code != 409 {
		t.Fatalf("held HTTP=%d %s", heldResp.Code, heldResp.Body)
	}
	held, unreadable, err := f.c.rt.Maintenance.WindowHeld(context.Background())
	if err != nil || held == nil || unreadable != nil {
		t.Fatalf("held=%v unreadable=%v err=%v", held, unreadable, err)
	}
	if e := prompt.MaintenanceRefusal(context.Background(), f.c.rt.Maintenance, prompt.AdmissionGated); e == nil || e.Kind != ports.LcConflict {
		t.Fatalf("held refusal=%v", e)
	}
	l3DDL(t, f.c, "ALTER TABLE supervisor_leases RENAME TO swap_missing_leases")
	held, unreadable, err = f.c.rt.Maintenance.WindowHeld(context.Background())
	if err != nil || held != nil || unreadable == nil {
		t.Fatalf("held=%v unreadable=%v err=%v", held, unreadable, err)
	}
	if e := prompt.MaintenanceRefusal(context.Background(), f.c.rt.Maintenance, prompt.AdmissionGated); e == nil || e.Kind != ports.LcUnavailable || e.Body["sent"] != false {
		t.Fatalf("unreadable refusal=%v", e)
	}
	unreadableResp := f.post("/api/bots/swap-b/prompt", userHeader(), map[string]any{"text": "hello", "client_request_id": "unreadable"})
	if unreadableResp.Code != 503 || unreadableResp.Header().Get("Retry-After") == "" {
		t.Fatalf("unreadable HTTP=%d retry=%q %s", unreadableResp.Code, unreadableResp.Header().Get("Retry-After"), unreadableResp.Body)
	}
	d := maint.UnreadableDetail(unreadable)
	if d["reason"] != "maintenance_state_unavailable" || d["resource"] != "restart" || d["retryable"] != true || d["sent"] != false || d["retry_after_secs"].(int64) <= 0 || d["held_by"] != nil || d["expires_at"] != nil {
		t.Fatalf("detail=%v", d)
	}
}
func TestSwapWindowSupersedingRetiresUnsentInboxEvent(t *testing.T) {
	f := swapNew(t)
	body := map[string]any{"requester": "ops", "purpose": "rebuild", "scope": "release", "target_commit": "abc1234"}
	w := f.post("/api/supervisor/approvals", userHeader(), body)
	if w.Code != 200 {
		t.Fatalf("first=%d %s", w.Code, w.Body)
	}
	var old string
	if err := f.c.conn.QueryRow("SELECT id FROM supervisor_approvals WHERE requester='ops'").Scan(&old); err != nil {
		t.Fatal(err)
	}
	if n := f.count("SELECT count(*) FROM supervisor_inbox WHERE event_key=? AND state='pending'", "approval:"+old+":requested"); n != 1 {
		t.Fatalf("pending=%d", n)
	}
	body["target_commit"] = "def5678"
	body["supersedes"] = old
	w = f.post("/api/supervisor/approvals", userHeader(), body)
	if w.Code != 200 {
		t.Fatalf("second=%d %s", w.Code, w.Body)
	}
	if n := f.count("SELECT count(*) FROM supervisor_inbox WHERE event_key=? AND state='handled' AND acked_by='daemon'", "approval:"+old+":requested"); n != 1 {
		t.Fatalf("handled=%d", n)
	}
}
