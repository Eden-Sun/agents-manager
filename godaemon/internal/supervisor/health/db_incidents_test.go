package health

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func testThresholds() Thresholds {
	return NewThresholds(120, 300, 7200, 5, 1800)
}

func observeSources(now time.Time) ObserveSources {
	return ObserveSources{Now: now}
}

func hasKind(p Probed, kind string) (Observation, bool) {
	for _, o := range p.Seen {
		if o.Kind == kind {
			return o, true
		}
	}
	return Observation{}, false
}

func TestTheClassifierIncidentFollowsTheConsecutiveCounter(t *testing.T) {
	s := healthShadowStore(t)
	th := testThresholds()
	now := time.Now()
	src := observeSources(now)
	has := func() (Observation, bool) {
		return hasKind(Observe(context.Background(), s, src, th), KindClassifyFailing)
	}

	if _, ok := has(); ok {
		t.Fatal("no failures, no incident")
	}
	src.ClassifyFailures = ClassifyFailureLimit - 1
	if _, ok := has(); ok {
		t.Fatal("below the threshold must not open")
	}
	src.ClassifyFailures = ClassifyFailureLimit
	o, ok := has()
	if !ok || o.Severity != "critical" || !strings.Contains(o.Detail, "consecutive_failures") {
		t.Fatalf("at the threshold: ok=%v obs=%+v", ok, o)
	}
	src.ClassifyFailures = 0
	if _, ok := has(); ok {
		t.Fatal("recovery must clear it")
	}
}

func TestAStalledApprovalOpensAnIncidentAndClosesWhenDecided(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	th := testThresholds()
	now := time.Now()
	src := observeSources(now)
	seedProject(t, s)
	execSQL(t, s, "INSERT INTO supervisor_approvals (id, supervisor_id, requester, purpose, scope, status, created_at, updated_at) VALUES ('ap1', ?, 'agm-kick', 'rebuild', 'release rebuild', 'pending', ?, ?)",
		store.SupervisorID, db.Now(), db.Now())

	if _, ok := hasKind(Observe(ctx, s, src, th), KindApprovalStalled); ok {
		t.Fatal("a fresh approval is not stalled")
	}
	execSQL(t, s, "UPDATE supervisor_approvals SET created_at=? WHERE id='ap1'", db.IsoIn(-th.ApprovalStalledSecs-60))
	o, ok := hasKind(Observe(ctx, s, src, th), KindApprovalStalled)
	if !ok {
		t.Fatal("30 minutes without a decision must be seen")
	}
	if o.Resource != "ap1" || o.Severity != "critical" || !strings.Contains(o.Detail, "waiting_secs") {
		t.Fatalf("observation = %+v", o)
	}

	det := &Detector{}
	var emitted []string
	emit := func(event string, _ map[string]any) { emitted = append(emitted, event) }
	Sweep(ctx, s, src, th, det, t.TempDir(), 0, emit)
	if _, err := Classify(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='incident_opened' AND role='patrol' AND wake=1"); n != 1 {
		t.Fatalf("the user entry point must be woken: %d", n)
	}

	execSQL(t, s, "UPDATE supervisor_approvals SET status='approved' WHERE id='ap1'")
	if _, ok := hasKind(Observe(ctx, s, src, th), KindApprovalStalled); ok {
		t.Fatal("a decided approval is no longer stalled")
	}
	Sweep(ctx, s, src, th, det, t.TempDir(), 0, emit)
	if n := countRows(t, s, "SELECT COUNT(*) FROM supervisor_incidents WHERE kind=? AND status='open'", KindApprovalStalled); n != 0 {
		t.Fatalf("the incident must close itself after the decision: %d open", n)
	}
}

func TestAWholeQueueThatRanOutOfRetriesIsOneIncidentCarryingTheCount(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	th := testThresholds()
	seedBot(t, s, "resp-bot", "AGM-responder", 0)
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "resp-bot", "proj", "/tmp"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, _, err := supervisorinbox.PushInbox(ctx, s, "health:"+string(rune('a'+i)), "health_changed", nil, nil, nil, map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Classify(ctx, s); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE supervisor_inbox SET notify_attempts=?", th.NotifyMaxAttempts)

	det := &Detector{}
	Sweep(ctx, s, observeSources(time.Now()), th, det, t.TempDir(), 0, func(string, map[string]any) {})

	rows, err := OpenIncidents(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	var mine []Incident
	for _, r := range rows {
		if r.Kind == KindNotifyExhausted {
			mine = append(mine, r)
		}
	}
	if len(mine) != 1 {
		t.Fatalf("five events, one incident, got %d", len(mine))
	}
	if mine[0].Resource != store.RolePatrol.AsStr() {
		t.Fatalf("resource = %q, want the role", mine[0].Resource)
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(mine[0].DetailJSON), &detail); err != nil {
		t.Fatal(err)
	}
	if detail["events"] != float64(5) || detail["max_attempts"] != float64(th.NotifyMaxAttempts) {
		t.Fatalf("detail = %v", detail)
	}
	if n := countRows(t, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='incident_opened'"); n != 1 {
		t.Fatalf("one incident, one notification: %d", n)
	}
}

func TestABotsLastRunIsFoundByInsertionOrderNotULIDWhenDecidingBotStopped(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	seedBot(t, s, "watched", "watched", 1)
	at := db.Now()
	seedRun(t, s, "01ZZZZZZZZZZZZZZZZZZZZZZZZ", "watched", "exited", "unknown", at)
	seedRun(t, s, "01AAAAAAAAAAAAAAAAAAAAAAAA", "watched", "stopped", "unknown", at)
	p := Observe(ctx, s, observeSources(time.Now()), testThresholds())
	for _, o := range p.Seen {
		if o.Kind == KindBotStopped && o.Resource == "watched" {
			t.Fatalf("the last run was stopped by the user, not an outage: %+v", o)
		}
	}
}

func TestAProbeThatCannotRunMakesTheSystemHalfUnknownNotHealthy(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	dir := t.TempDir()
	if got := SystemHealth(ctx, s, dir)["status"]; got != "healthy" {
		t.Fatalf("initial = %v", got)
	}
	NoteBlind(dir, []string{KindBotStopped, KindBotStopped})
	h := SystemHealth(ctx, s, dir)
	if h["status"] != "unknown" {
		t.Fatalf("blind = %v", h)
	}
	if bp, _ := h["blind_probes"].([]string); len(bp) != 1 || bp[0] != KindBotStopped {
		t.Fatalf("blind_probes = %v", h["blind_probes"])
	}
	if _, _, err := OpenIncident(ctx, s, KindHostDisconnected, "mac2", "degraded", map[string]any{}, false); err != nil {
		t.Fatal(err)
	}
	if got := SystemHealth(ctx, s, dir)["status"]; got != "degraded" {
		t.Fatalf("a real fault outranks unknown: %v", got)
	}
	NoteBlind(dir, nil)
	h = SystemHealth(ctx, s, dir)
	if bp, _ := h["blind_probes"].([]string); h["status"] != "degraded" || len(bp) != 0 {
		t.Fatalf("cleared = %v", h)
	}
}

func TestSystemHealthEncodesEmptyBlindProbesAsJSONArray(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	dir := t.TempDir()
	assertEmpty := func() {
		t.Helper()
		raw, err := json.Marshal(SystemHealth(ctx, s, dir))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if got := string(fields["blind_probes"]); got != "[]" {
			t.Fatalf("blind_probes = %q, want []", got)
		}
	}
	assertEmpty()
	NoteBlind(dir, []string{KindBotStopped})
	NoteBlind(dir, nil)
	assertEmpty()
}

const inboxFaultSeed = "CREATE TABLE inbox_fault (id INTEGER PRIMARY KEY); CREATE TRIGGER fail_inbox_while_faulted BEFORE INSERT ON supervisor_inbox WHEN EXISTS (SELECT 1 FROM inbox_fault) BEGIN SELECT RAISE(ABORT, 'injected inbox failure'); END;"

func TestAnIncidentAndItsNotificationLandTogether(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStoreSeeded(t, inboxFaultSeed)
	const kind, resource = "test_kind", "res"
	inbox := func(eventKind string) int64 {
		return countRows(t, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind=?", eventKind)
	}
	incidents := func(status string) int64 {
		return countRows(t, s, "SELECT COUNT(*) FROM supervisor_incidents WHERE kind=? AND status=?", kind, status)
	}
	setFault := func(on bool) {
		if on {
			execSQL(t, s, "INSERT INTO inbox_fault (id) VALUES (1)")
		} else {
			execSQL(t, s, "DELETE FROM inbox_fault")
		}
	}

	setFault(true)
	if _, _, err := OpenIncident(ctx, s, kind, resource, "critical", map[string]any{}, true); err == nil {
		t.Fatal("the notification must fail while the inbox is broken")
	}
	if n := incidents("open"); n != 0 {
		t.Fatalf("a failed notification must not leave an open incident: %d", n)
	}

	setFault(false)
	if _, opened, err := OpenIncident(ctx, s, kind, resource, "critical", map[string]any{}, true); err != nil || !opened {
		t.Fatalf("retry open = opened %v, err %v", opened, err)
	}
	if n := inbox("incident_opened"); n != 1 {
		t.Fatalf("incident_opened notifications = %d, want 1", n)
	}

	setFault(true)
	if _, err := ResolveIncident(ctx, s, kind, resource, true); err == nil {
		t.Fatal("the resolve notification must fail while the inbox is broken")
	}
	if n := incidents("open"); n != 1 {
		t.Fatalf("a failed resolve notification must keep the incident open: %d", n)
	}
	if n := inbox("incident_resolved"); n != 0 {
		t.Fatalf("a failed resolve must not notify: %d", n)
	}

	setFault(false)
	out, err := ResolveIncident(ctx, s, kind, resource, true)
	if err != nil || out == nil || out.Status != "resolved" {
		t.Fatalf("retry resolve = %+v, err %v", out, err)
	}
	if n := inbox("incident_resolved"); n != 1 {
		t.Fatalf("incident_resolved notifications = %d, want 1", n)
	}
	if n := inbox("incident_opened"); n != 1 {
		t.Fatalf("incident_opened notifications = %d after the retries, want 1", n)
	}
}

func incidentInboxDetail(t *testing.T, s *db.CoreStore, kind string) string {
	t.Helper()
	rows := inboxRows(t, s, kind)
	if len(rows) != 1 {
		t.Fatalf("%s inbox entries = %d, want one", kind, len(rows))
	}
	var payload struct {
		Incident struct {
			Detail json.RawMessage `json:"detail"`
		} `json:"incident"`
	}
	if err := json.Unmarshal([]byte(rows[0].payload), &payload); err != nil {
		t.Fatal(err)
	}
	return string(payload.Incident.Detail)
}

func TestIncidentInboxStoresExactIntegers(t *testing.T) {
	ctx := t.Context()
	s := healthShadowStore(t)
	detail := map[string]any{"counts": []any{int64(24644474), int64(9007199254740993)}}
	const want = `{"counts":[24644474,9007199254740993]}`
	if _, opened, err := OpenIncident(ctx, s, KindSpoolFoldStuck, "fixture", "critical", detail, true); err != nil || !opened {
		t.Fatalf("open: opened=%v err=%v", opened, err)
	}
	if row, err := ResolveIncident(ctx, s, KindSpoolFoldStuck, "fixture", true); err != nil || row == nil {
		t.Fatalf("resolve: row=%v err=%v", row, err)
	}
	for _, kind := range []string{"incident_opened", "incident_resolved"} {
		if got := incidentInboxDetail(t, s, kind); got != want {
			t.Errorf("%s detail = %s, want %s", kind, got, want)
		}
	}
}

func TestSweepStoresExactSpoolClaimBytesInInbox(t *testing.T) {
	s := healthShadowStore(t)
	th := testThresholds()
	src := observeSources(time.Now())
	src.SpoolStuck = map[string]SpoolStuck{
		"fixture": {Rounds: th.SpoolFoldStuckRounds, Bytes: 9007199254740993},
	}
	Sweep(t.Context(), s, src, th, &Detector{}, t.TempDir(), 0, func(string, map[string]any) {})
	var detail struct {
		ClaimBytes json.RawMessage `json:"claim_bytes"`
	}
	if err := json.Unmarshal([]byte(incidentInboxDetail(t, s, "incident_opened")), &detail); err != nil {
		t.Fatal(err)
	}
	if got := string(detail.ClaimBytes); got != "9007199254740993" {
		t.Fatalf("stored claim_bytes = %s, want 9007199254740993", got)
	}
}
