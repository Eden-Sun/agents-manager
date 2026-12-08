package assignmentstate

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestASettledAssignmentNeverGoesBackToWork(t *testing.T) {
	if Allowed("completed", "delivered") || Allowed("cancelled", "awaiting_review") {
		t.Fatal("settled work must not come back")
	}
	for _, from := range Terminal {
		for _, to := range []string{"queued", "delivered", "unknown", "awaiting_review", "quota_blocked", "blocked"} {
			if Allowed(from, to) {
				t.Fatalf("%s -> %s must be refused", from, to)
			}
		}
		for _, to := range Terminal {
			if to != from && Allowed(from, to) {
				t.Fatalf("%s -> %s must be refused", from, to)
			}
		}
	}
}

func TestThePathsTheCodeActuallyTakesAreAllLegal(t *testing.T) {
	for _, to := range []string{"delivered", "unknown"} {
		for _, from := range []string{"queued", "delivered", "unknown"} {
			if !Allowed(from, to) {
				t.Fatalf("mark_delivered %s -> %s", from, to)
			}
		}
	}
	if !Allowed("queued", "blocked") || !Allowed("delivered", "blocked") {
		t.Fatal("undeliverable and stale-queue blocking")
	}
	for _, from := range InFlight {
		if !Allowed(from, "awaiting_review") || !Allowed(from, "completed") || !Allowed(from, "quota_blocked") {
			t.Fatalf("settle or park from %s", from)
		}
	}
	if !Allowed("quota_blocked", "queued") {
		t.Fatal("resume")
	}
	for _, from := range []string{"queued", "delivered", "unknown", "awaiting_review", "blocked", "quota_blocked"} {
		for _, to := range []string{"completed", "failed", "cancelled", "superseded", "blocked"} {
			if !Allowed(from, to) {
				t.Fatalf("decision %s -> %s", from, to)
			}
		}
	}
}

func TestEverythingOutsideTheTableIsRefused(t *testing.T) {
	for _, c := range [][2]string{
		{"awaiting_review", "delivered"},
		{"awaiting_review", "queued"},
		{"blocked", "delivered"},
		{"quota_blocked", "delivered"},
		{"delivered", "queued"},
		{"queued", "nonsense"},
		{"nonsense", "queued"},
	} {
		if Allowed(c[0], c[1]) {
			t.Fatalf("%s -> %s must be refused", c[0], c[1])
		}
	}
}

func TestOnlyTheInFlightStatesMayBeRecordedAgain(t *testing.T) {
	for _, s := range []string{"delivered", "unknown"} {
		if !Allowed(s, s) {
			t.Fatalf("%s -> %s", s, s)
		}
	}
	for _, s := range []string{"queued", "awaiting_review", "quota_blocked"} {
		if Allowed(s, s) {
			t.Fatalf("%s -> %s must be refused", s, s)
		}
	}
	for _, s := range Terminal {
		if Allowed(s, s) {
			t.Fatalf("%s is settled", s)
		}
	}
}

func TestSQLGuardsComeOutOfTheTable(t *testing.T) {
	want := map[string][]string{
		"delivered":       {"queued", "delivered", "unknown"},
		"unknown":         {"queued", "delivered", "unknown"},
		"awaiting_review": {"queued", "delivered", "unknown"},
		"quota_blocked":   {"queued", "delivered", "unknown"},
	}
	for to, from := range want {
		got := SourcesFor(to)
		if strings.Join(got, ",") != strings.Join(from, ",") {
			t.Fatalf("SourcesFor(%s) = %v, want %v", to, got, from)
		}
		for _, term := range Terminal {
			for _, g := range got {
				if g == term {
					t.Fatalf("%s must not reach %s", term, to)
				}
			}
		}
	}
}

func TestTerminalIsExactlyTheFourDecisionOutcomes(t *testing.T) {
	for _, s := range []string{"completed", "failed", "cancelled", "superseded"} {
		if !IsTerminal(s) {
			t.Fatalf("%s must be terminal", s)
		}
	}
	if IsTerminal("blocked") {
		t.Fatal("blocked is open")
	}
}

func TestStateRoundTripsThroughItsString(t *testing.T) {
	for _, s := range All {
		p, ok := Parse(s)
		if !ok || p.String() != s {
			t.Fatalf("%s does not round trip", s)
		}
	}
	if _, ok := Parse("nonsense"); ok {
		t.Fatal("unknown strings must not parse")
	}
	if Completed.IsTerminal() != IsTerminal("completed") {
		t.Fatal("IsTerminal mismatch")
	}
}

func insertRow(t *testing.T, s *db.CoreStore, id, status string) {
	t.Helper()
	ctx := context.Background()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO supervisor_assignments (id, supervisor_id, target_bot_id, client_request_id, text, status, created_at, updated_at) VALUES (?, 'AGM', 'bot1', ?, 'x', ?, 't', 't')`, id, "crid-"+id, status)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSetStatusOnReportsWhyATransitionDidNotHappen(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	insertRow(t, s, "a1", "queued")

	var r Result
	if err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		r, err = SetStatusOn(ctx, q, "a1", Queued, Delivered, "mark")
		return err
	}); err != nil || r.Outcome != Applied {
		t.Fatalf("queued -> delivered = %+v, %v", r, err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		r, err = SetStatusOn(ctx, q, "a1", Queued, Delivered, "stale")
		return err
	}); err != nil || r.Outcome != Raced || r.Now != "delivered" {
		t.Fatalf("stale from = %+v, %v", r, err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		r, err = SetStatusOn(ctx, q, "missing", Queued, Delivered, "gone")
		return err
	}); err != nil || r.Outcome != Missing {
		t.Fatalf("missing = %+v, %v", r, err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := SetStatusOn(ctx, q, "a1", Delivered, Queued, "illegal")
		return err
	}); err == nil || !strings.Contains(err.Error(), "illegal assignment status transition") {
		t.Fatalf("illegal edge must be refused: %v", err)
	}
}

func TestSetStatusOnSQLMatchesTheRustSource(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/assignment_state.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{setStatusOn} {
		if !strings.Contains(string(src), stmt) {
			t.Fatalf("not the Rust text verbatim: %s", stmt)
		}
	}
}
