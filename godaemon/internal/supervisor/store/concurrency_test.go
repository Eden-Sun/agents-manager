package store

import (
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func raceN(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			fn(i)
		}(i)
	}
	close(start)
	wg.Wait()
}

func TestSixteenConcurrentAcquiresLeaveExactlyOneHolder(t *testing.T) {
	t.Parallel()
	s, _ := shadow(t)
	ctx := t.Context()
	const n = 16
	got := make([]*Lease, n)
	errs := make([]error, n)
	raceN(n, func(i int) {
		got[i], errs[i] = AcquireLease(ctx, s, AcquireLeaseRequest{
			Resource:  "daemon-restart",
			Owner:     "bot-" + string(rune('a'+i)),
			ExpiresAt: db.IsoIn(300),
		})
	})
	winners := 0
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("acquire %d: %v", i, errs[i])
		}
		if got[i] != nil {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("exactly one acquire must win, got %d", winners)
	}
	l, err := LeaseByResource(ctx, s, "daemon-restart")
	if err != nil || l == nil || !l.HeldAt(db.Now()) || l.Fence != 1 {
		t.Fatalf("held lease after the race: %+v err=%v", l, err)
	}
}

func TestConcurrentRenewsByTheHolderAllSucceedAndKeepTheFence(t *testing.T) {
	t.Parallel()
	s, _ := shadow(t)
	ctx := t.Context()
	if _, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "daemon-restart", Owner: "alpha", ExpiresAt: db.IsoIn(300)}); err != nil {
		t.Fatal(err)
	}
	const n = 16
	ok := make([]bool, n)
	errs := make([]error, n)
	raceN(n, func(i int) {
		ok[i], errs[i] = RenewLease(ctx, s, "daemon-restart", "alpha", 1, db.IsoIn(600))
	})
	for i := 0; i < n; i++ {
		if errs[i] != nil || !ok[i] {
			t.Fatalf("renew %d: ok=%v err=%v", i, ok[i], errs[i])
		}
	}
	l, err := LeaseByResource(ctx, s, "daemon-restart")
	if err != nil || l == nil || !l.HeldAt(db.Now()) || l.Fence != 1 {
		t.Fatalf("lease after renews: %+v err=%v", l, err)
	}
}

func TestConcurrentApproveAndDenyLeaveExactlyOneRuling(t *testing.T) {
	t.Parallel()
	s, _ := shadow(t)
	ctx := t.Context()
	a, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "bot-a", Purpose: "rebuild", Scope: "x"}, true)
	if err != nil {
		t.Fatal(err)
	}
	statuses := []string{"approved", "denied"}
	decided := make([]*DecidedApproval, 2)
	errs := make([]error, 2)
	raceN(2, func(i int) {
		decided[i], errs[i] = DecideApprovalFrom(ctx, s, a.Approval.ID, "pending", statuses[i], "user", nil, nil)
	})
	winners := 0
	winner := ""
	for i := 0; i < 2; i++ {
		if errs[i] != nil {
			t.Fatalf("decide %d: %v", i, errs[i])
		}
		if decided[i] != nil {
			winners++
			winner = statuses[i]
		}
	}
	if winners != 1 {
		t.Fatalf("exactly one ruling must land, got %d", winners)
	}
	now, err := ApprovalByID(ctx, s, a.Approval.ID)
	if err != nil || now == nil || now.Status != winner {
		t.Fatalf("status %v must be the winning ruling %s err=%v", now, winner, err)
	}
}

func TestTwentyConcurrentCreatesWithOneRequestIDLeaveOneRow(t *testing.T) {
	t.Parallel()
	s, _ := shadow(t)
	ctx := t.Context()
	const n = 20
	rid := "same-request"
	outs := make([]ApprovalOutcome, n)
	errs := make([]error, n)
	raceN(n, func(i int) {
		outs[i], errs[i] = CreateApproval(ctx, s, ApprovalRequest{
			Requester: "bot-a", Purpose: "rebuild", Scope: "x", RequestID: &rid,
		}, true)
	})
	created := 0
	id := ""
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("create %d: %v", i, errs[i])
		}
		if outs[i].Created {
			created++
		}
		if id == "" {
			id = outs[i].Approval.ID
		} else if outs[i].Approval.ID != id {
			t.Fatalf("every caller must see the same approval: %s vs %s", outs[i].Approval.ID, id)
		}
	}
	if created != 1 {
		t.Fatalf("exactly one create must insert, got %d", created)
	}
	var rows int
	if err := s.Read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM supervisor_approvals WHERE client_request_id=?", rid)
		if err != nil {
			return err
		}
		defer rs.Close()
		if rs.Next() {
			return rs.Scan(&rows)
		}
		return rs.Err()
	}); err != nil || rows != 1 {
		t.Fatalf("rows with the request id: %d err=%v", rows, err)
	}
}
