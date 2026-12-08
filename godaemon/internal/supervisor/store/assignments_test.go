package store

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func newAssignment(crid string, ownership []string) NewAssignment {
	return NewAssignment{TargetBotID: "bot1", ClientRequest: crid, Text: "do the thing", Ownership: ownership, ExpectsReview: true}
}

func TestOneClientRequestIDIsOneAssignment(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	a, err := InsertAssignmentLinked(ctx, s, newAssignment("req-1", nil))
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != "queued" {
		t.Fatalf("status = %q", a.Status)
	}
	if _, err := InsertAssignmentLinked(ctx, s, newAssignment("req-1", nil)); err == nil {
		t.Fatal("the same client_request_id must not insert twice")
	}
	var got *Assignment
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		got, err = supervisorinbox.AssignmentByCRID(ctx, q, "req-1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ID != a.ID {
		t.Fatalf("by crid = %+v, want %s", got, a.ID)
	}
}

func TestAReplayedSourceTurnIsTheSameRequest(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	turn := "turn-1"
	a, err := UpsertRequest(ctx, s, "manager_turn", &turn, "幫我處理登入")
	if err != nil {
		t.Fatal(err)
	}
	b, err := UpsertRequest(ctx, s, "manager_turn", &turn, "幫我處理登入")
	if err != nil || a != b {
		t.Fatalf("replay = %q vs %q, %v", a, b, err)
	}
	c, err := UpsertRequest(ctx, s, "assignment_text_fallback", nil, "同樣的字")
	if err != nil {
		t.Fatal(err)
	}
	d, err := UpsertRequest(ctx, s, "assignment_text_fallback", nil, "同樣的字")
	if err != nil || c == d {
		t.Fatalf("two identical asks without a key are two asks: %q %q %v", c, d, err)
	}
	blank := "   "
	e, _ := UpsertRequest(ctx, s, "api", &blank, "x")
	f, _ := UpsertRequest(ctx, s, "api", &blank, "x")
	if e == f {
		t.Fatal("a blank source key is no key")
	}
}

func TestOpenAndUnsettledKeepTheWriteOrderWithinOneMillisecond(t *testing.T) {
	restore := db.SetNowFunc(func() time.Time { return time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC) })
	defer restore()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	var want []string
	for i := 0; i < 5; i++ {
		a, err := InsertAssignmentLinked(ctx, s, newAssignment(crid(i), []string{"daemon/src"}))
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, a.ID)
	}
	open, err := OpenAssignments(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if ids(open) != join(want) {
		t.Fatalf("open = %s, want %s", ids(open), join(want))
	}
	unsettled, err := unsettledAssignments(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if ids(unsettled) != join(want) {
		t.Fatalf("unsettled = %s, want %s", ids(unsettled), join(want))
	}
}

func TestTheListIsNewestFirstAndPagesWithACursor(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	var made []string
	for i := 0; i < 3; i++ {
		a, err := InsertAssignmentLinked(ctx, s, newAssignment(crid(i), nil))
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, a.ID)
	}
	page1, err := ListAssignmentsPage(ctx, s, nil, 2, FilterAll)
	if err != nil || len(page1) != 2 || page1[0].ID != made[2] {
		t.Fatalf("page 1 = %v, %v", page1, err)
	}
	last := page1[len(page1)-1]
	page2, err := ListAssignmentsPage(ctx, s, &Cursor{CreatedAt: last.CreatedAt, ID: last.ID}, 2, FilterAll)
	if err != nil || len(page2) != 1 || page2[0].ID != made[0] {
		t.Fatalf("page 2 = %v, %v", page2, err)
	}
	f, ok := ParseStatusFilter("queued")
	if !ok {
		t.Fatal("queued must parse")
	}
	queued, err := ListAssignmentsPage(ctx, s, nil, 10, f)
	if err != nil || len(queued) != 3 {
		t.Fatalf("queued = %d, %v", len(queued), err)
	}
	if _, ok := ParseStatusFilter("nonsense"); ok {
		t.Fatal("an unknown state must be refused, not an empty list")
	}
}

func TestSetTurnErrorRecordsTheReason(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	a, err := InsertAssignmentLinked(ctx, s, newAssignment("req-err", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := SetTurnError(ctx, s, a.ID, "quota"); err != nil {
		t.Fatal(err)
	}
	got, err := ListAssignments(ctx, s, 1)
	if err != nil || len(got) != 1 || got[0].TurnError == nil || *got[0].TurnError != "quota" {
		t.Fatalf("turn error = %+v, %v", got, err)
	}
}

func crid(i int) string {
	return "crid-" + string(rune('a'+i))
}

func ids(rows []Assignment) string {
	out := ""
	for _, r := range rows {
		out += r.ID + ","
	}
	return out
}

func join(xs []string) string {
	out := ""
	for _, x := range xs {
		out += x + ","
	}
	return out
}
