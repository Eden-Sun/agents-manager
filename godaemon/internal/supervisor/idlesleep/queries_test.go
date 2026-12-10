package idlesleep

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestTheIdleSleepSQLMatchesTheRustSource(t *testing.T) {
	rust := rustSource(t)
	for name, q := range map[string]string{
		"last_activity":       lastActivitySQL,
		"has_live_children":   liveChildrenSQL,
		"mark_asleep":         markAsleepSQL,
		"valid_sleep_markers": validSleepMarkersSQL,
	} {
		if !strings.Contains(rust, collapseSpace(q)) {
			t.Errorf("%s drifted from idle_sleep.rs", name)
		}
	}
	for _, lit := range []string{
		`pub const DEFAULT_IDLE_MINUTES: i64 = 90;`,
		`const SWEEP_EVERY_SECS: i64 = 60;`,
		`const SWEEP_TIMEOUT: Duration = Duration::from_secs(15 * 60);`,
		`const INSPECT_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(30);`,
		`const BACKGROUND_SHELLS: &[&str] = &["bash", "zsh", "sh", "dash", "ksh", "fish"];`,
		`const BACKGROUND_TOOLS: &[&str] = &["cargo", "rustc", "bun", "bunx", "npm", "pnpm", "yarn", "tsc", "vite", "make", "pytest", "sccache"];`,
		`"SELECT bot_id FROM supervisors", "SELECT bot_id FROM supervisor_roles"`,
		`"SELECT COUNT(*) FROM supervisor_assignments WHERE target_bot_id = ? AND status IN ({marks})"`,
		`"DELETE FROM bot_sleeps WHERE bot_id = ?"`,
	} {
		if !strings.Contains(rust, lit) {
			t.Errorf("idle_sleep.rs no longer has %q", lit)
		}
	}
	if DefaultIdleMinutes != 90 || sweepEverySecs != 60 || SweepTimeout != 15*time.Minute || inspectTimeout != 30*time.Second {
		t.Fatal("constants drifted")
	}
}

func TestABlockedAssignmentIsStillOpenInTheQueryItself(t *testing.T) {
	s := shadowStore(t)
	ctx := context.Background()
	seedBot(t, s, "builder", "builder")
	if open, err := hasOpenAssignment(ctx, s, "builder"); err != nil || open {
		t.Fatalf("no assignment yet: %v %v", open, err)
	}
	insert := func(status string) {
		execSQL(t, s, `INSERT INTO supervisor_assignments
               (id, supervisor_id, request_id, target_bot_id, client_request_id, text, status, attempts,
                expects_review, created_at, updated_at)
             VALUES (?, 'AGM', NULL, 'builder', ?, '建置並重啟', ?, 0, 1, ?, ?)`, db.NewULID(), db.NewULID(), status, db.Now(), db.Now())
	}
	insert("blocked")
	if open, err := hasOpenAssignment(ctx, s, "builder"); err != nil || !open {
		t.Fatalf("blocked is open: %v %v", open, err)
	}
	execSQL(t, s, "UPDATE supervisor_assignments SET status='completed' WHERE target_bot_id='builder'")
	if open, _ := hasOpenAssignment(ctx, s, "builder"); open {
		t.Fatal("completed is settled")
	}
	for _, st := range []string{"awaiting_review", "quota_blocked", "unknown"} {
		insert(st)
		if open, err := hasOpenAssignment(ctx, s, "builder"); err != nil || !open {
			t.Fatalf("%s is open: %v %v", st, open, err)
		}
		execSQL(t, s, "UPDATE supervisor_assignments SET status='cancelled' WHERE status=?", st)
	}
}

func TestBothHalvesOfTheManagerAreRecognisedAsTheSupervisor(t *testing.T) {
	s := shadowStore(t)
	ctx := context.Background()
	seedBot(t, s, "patrol", "patrol")
	seedBot(t, s, "responder", "responder")
	execSQL(t, s, "INSERT INTO supervisors (id, bot_id, created_at, updated_at) VALUES ('AGM','patrol',?,?)", db.Now(), db.Now())
	execSQL(t, s, "INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder','responder',?,?)", db.Now(), db.Now())
	sup, err := supervisorBotIDs(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !sup["patrol"] || !sup["responder"] || len(sup) != 2 {
		t.Fatalf("%v", sup)
	}
}

func TestASupervisorTableThatCannotBeReadIsAnError(t *testing.T) {
	s, closeDB := shadowStoreCloser(t)
	closeDB()
	if _, err := supervisorBotIDs(context.Background(), s); err == nil {
		t.Fatal("unreadable supervisor tables must be an error")
	}
}

func TestTheIdleClockStartsAtTheLastThingThatHappened(t *testing.T) {
	s := shadowStore(t)
	ctx := context.Background()
	seedBot(t, s, "alfa", "alfa")
	seedRun(t, s, "r-alfa", "alfa", 120*time.Minute)
	run := activeRun(t, s, "alfa")
	seen, err := lastActivity(ctx, s, "alfa", *run)
	if err != nil || minutesSince(seen, time.Now()) < 120 {
		t.Fatalf("started_at is the floor: %s %v", seen, err)
	}
	conv, err := db.EnsureConversationID(ctx, s, "alfa")
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,?,'user','還在嗎','web',?)", db.NewULID(), conv, db.Now())
	seen, err = lastActivity(ctx, s, "alfa", *run)
	if err != nil || minutesSince(seen, time.Now()) >= 1 {
		t.Fatalf("a new message resets the clock: %s %v", seen, err)
	}
}

func TestAnActivityLookupThatFailsDoesNotFallBackToTheRunStart(t *testing.T) {
	s, closeDB := shadowStoreCloser(t)
	seedBot(t, s, "echo", "echo")
	seedRun(t, s, "r-echo", "echo", 120*time.Minute)
	run := activeRun(t, s, "echo")
	closeDB()
	if _, err := lastActivity(context.Background(), s, "echo", *run); err == nil {
		t.Fatal("an unreadable activity must not fall back to started_at")
	}
}

func TestAnAssignmentLookupThatFailsIsAnError(t *testing.T) {
	s, closeDB := shadowStoreCloser(t)
	closeDB()
	if _, err := hasOpenAssignment(context.Background(), s, "x"); err == nil {
		t.Fatal("unreadable assignments must be an error")
	}
}

func TestLiveChildrenCountOnlyRunningChildRuns(t *testing.T) {
	s := shadowStore(t)
	ctx := context.Background()
	seedBot(t, s, "parent", "parent")
	seedBot(t, s, "kid", "kid")
	execSQL(t, s, "UPDATE bots SET managed_by='child', parent_bot_id='parent' WHERE id='kid'")
	if live, err := hasLiveChildren(ctx, s, "parent"); err != nil || live {
		t.Fatalf("no run yet: %v %v", live, err)
	}
	seedRun(t, s, "r-kid", "kid", 0)
	if live, _ := hasLiveChildren(ctx, s, "parent"); !live {
		t.Fatal("running child keeps the parent")
	}
	execSQL(t, s, "UPDATE runs SET state='exited' WHERE id='r-kid'")
	if live, _ := hasLiveChildren(ctx, s, "parent"); live {
		t.Fatal("exited child does not count")
	}
}

func TestASleepMarkerIsReplacedAndOnlyALaterLiveRunInvalidatesIt(t *testing.T) {
	s := shadowStore(t)
	ctx := context.Background()
	seedBot(t, s, "b", "b")
	execSQL(t, s, "INSERT INTO bot_sleeps (bot_id,native_session_id,idle_minutes,slept_at) VALUES ('b','old-session',90,?)", db.Now())
	if err := markAsleep(ctx, s, Cand{BotID: "b", IdleMinutes: 120}, ptr("sid-1")); err != nil {
		t.Fatal(err)
	}
	m, err := readAsleep(ctx, s, "b")
	if err != nil || m == nil || m.Session == nil || *m.Session != "sid-1" || m.IdleMinutes != 120 {
		t.Fatalf("the newer sleep replaces the old session: %+v %v", m, err)
	}
	execSQL(t, s, "UPDATE bot_sleeps SET slept_at=? WHERE bot_id='b'", db.IsoIn(-30))
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-ex','b','exited','idle',?)", db.Now())
	if m, _ := readAsleep(ctx, s, "b"); m == nil {
		t.Fatal("an exited run that never delivered a turn does not wake the marker")
	}
	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('c-b','b',?) ON CONFLICT(bot_id) DO NOTHING", db.Now())
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('t1','c-b','r-ex','web','completed','ok',?)", db.Now())
	if m, _ := readAsleep(ctx, s, "b"); m != nil {
		t.Fatal("an exited run that delivered a turn invalidates the marker")
	}
	if _, ok := AllAsleep(ctx, s)["b"]; ok {
		t.Fatal("AllAsleep agrees")
	}
	clearAsleep(ctx, s, "b")
	execSQL(t, s, "INSERT INTO bot_sleeps (bot_id,native_session_id,idle_minutes,slept_at) VALUES ('b','sid-2',90,?)", db.IsoIn(-30))
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-live','b','running','idle',?)", db.Now())
	if m, _ := readAsleep(ctx, s, "b"); m != nil {
		t.Fatal("a later running run invalidates the marker")
	}
}

func TestAsleepJSONOnlyForStoppedOrStoppingRuns(t *testing.T) {
	m := &Asleep{Since: "2026-01-01T00:00:00Z", IdleMinutes: 95}
	if AsleepJSON(m, &db.Run{State: "running"}) != nil {
		t.Fatal("running run is not asleep")
	}
	got := AsleepJSON(m, &db.Run{State: "stopping"})
	if got["since"] != m.Since || got["idle_minutes"] != int64(95) {
		t.Fatalf("%v", got)
	}
	if AsleepJSON(m, nil) == nil || AsleepJSON(nil, nil) != nil {
		t.Fatal("no run + marker is asleep; no marker is not")
	}
}
