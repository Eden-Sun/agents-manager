package health

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func noFault(store.Role) *string { return nil }

func TestRoleStateReadsTheEvidenceAndSaysUnknownWhenThereIsNone(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	role := store.RoleResponder
	state := func() RoleState { return ReadRoleState(ctx, s, role, noFault) }

	if got := state(); got.Kind != RoleNotConfigured {
		t.Fatalf("unconfigured = %+v", got)
	}
	if state().IsUnavailable() {
		t.Fatal("not configured must not be unavailable")
	}

	if err := store.SetRoleEnv(ctx, s, role, "resp-bot", "proj", "/tmp"); err != nil {
		t.Fatal(err)
	}
	if reason, _ := state().UnavailableReason(); reason != ReasonNoRun {
		t.Fatalf("configured without a bot row = %q, want no_run", reason)
	}

	if err := store.SetRoleStatus(ctx, s, role, "needs_login", nil, nil); err != nil {
		t.Fatal(err)
	}
	if reason, _ := state().UnavailableReason(); reason != ReasonNeedsLogin {
		t.Fatalf("needs_login = %q", reason)
	}
	if err := store.SetRoleStatus(ctx, s, role, "waiting_quota", nil, nil); err != nil {
		t.Fatal(err)
	}
	if reason, _ := state().UnavailableReason(); reason != ReasonWaitingQuota {
		t.Fatalf("waiting_quota = %q", reason)
	}
	if err := store.SetRoleStatus(ctx, s, role, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if reason, _ := state().UnavailableReason(); reason != ReasonNoRun {
		t.Fatalf("empty status = %q, want no_run", reason)
	}

	seedBot(t, s, "resp-bot", "AGM-responder", 0)
	seedRun(t, s, "run-resp", "resp-bot", "running", "idle", db.Now())
	if err := store.SetRoleEnv(ctx, s, role, "resp-bot", "proj", "/tmp"); err != nil {
		t.Fatal(err)
	}
	if got := state(); got.Kind != RoleAvailable {
		t.Fatalf("live bot with a run = %+v", got)
	}

	execSQL(t, s, "UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), "resp-bot")
	if reason, _ := state().UnavailableReason(); reason != ReasonNoRun {
		t.Fatalf("soft-deleted bot = %q, want no_run", reason)
	}

	if got := ReadRoleState(ctx, s, store.RolePatrol, noFault); got.Kind != RoleNotConfigured {
		t.Fatalf("patrol unconfigured = %+v", got)
	}
}

func TestRoleStateAlsoReadsTheScreenConclusionsButAnEmptyTableIsNotAFault(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	role := store.RoleResponder
	seedBot(t, s, "resp-bot", "AGM-responder", 0)
	if err := store.SetRoleEnv(ctx, s, role, "resp-bot", "proj", "/tmp"); err != nil {
		t.Fatal(err)
	}
	seedRun(t, s, "run-resp", "resp-bot", "running", "idle", db.Now())

	var fault *string
	withFault := func(store.Role) *string { return fault }
	if got := ReadRoleState(ctx, s, role, withFault); got.Kind != RoleAvailable {
		t.Fatalf("empty fault table is not a fault: %+v", got)
	}

	stalled := policy.ReasonNotifyStalled
	fault = &stalled
	got := ReadRoleState(ctx, s, role, withFault)
	if reason, ok := got.UnavailableReason(); !ok || reason != policy.ReasonNotifyStalled || !got.IsUnavailable() {
		t.Fatalf("notify stalled = %+v", got)
	}

	execSQL(t, s, "UPDATE runs SET state='stopped' WHERE id='run-resp'")
	if reason, _ := ReadRoleState(ctx, s, role, withFault).UnavailableReason(); reason != ReasonNoRun {
		t.Fatalf("stopped run must win over the screen conclusion: %q", reason)
	}

	execSQL(t, s, "UPDATE runs SET state='running' WHERE id='run-resp'")
	if err := store.SetRoleStatus(ctx, s, role, "needs_login", nil, nil); err != nil {
		t.Fatal(err)
	}
	if reason, _ := ReadRoleState(ctx, s, role, withFault).UnavailableReason(); reason != ReasonNeedsLogin {
		t.Fatalf("needs_login must win over the screen conclusion: %q", reason)
	}
}

func TestAFailedHealthInboxInsertRetriesTheSameEventOnce(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	snapshot := map[string]any{"status": "degraded", "supervisor": map[string]any{"status": "idle"}}
	d := NewDebounce(func() string { return "id1" })
	fails := true
	var writes int
	write := func(ctx context.Context, key, kind string, botID *string, payload map[string]any) error {
		writes++
		if fails {
			return errInjected
		}
		return StoreInbox(s)(ctx, key, kind, botID, payload)
	}

	if ok, err := QueueHealthChange(ctx, write, d, snapshot, "degraded/healthy", "idle"); ok || err == nil {
		t.Fatalf("first attempt = %v, %v; want failure", ok, err)
	}
	retryKey, _ := d.PendingEventKey()
	fails = false
	if ok, err := QueueHealthChange(ctx, write, d, snapshot, "degraded/healthy", "idle"); !ok || err != nil {
		t.Fatalf("retry = %v, %v", ok, err)
	}
	var stored string
	if err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, "SELECT event_key FROM supervisor_inbox WHERE kind='health_changed'")
		if err != nil {
			return err
		}
		defer r.Close()
		if r.Next() {
			return r.Scan(&stored)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if stored != retryKey {
		t.Fatalf("stored key %q, want the original %q", stored, retryKey)
	}
	if ok, _ := QueueHealthChange(ctx, write, d, snapshot, "degraded/healthy", "idle"); ok {
		t.Fatal("an acknowledged state must not be queued again")
	}
	if n := countRows(t, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='health_changed'"); n != 1 {
		t.Fatalf("health_changed rows = %d, want 1", n)
	}
}
