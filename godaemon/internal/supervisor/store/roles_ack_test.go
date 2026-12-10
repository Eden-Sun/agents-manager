package store

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func inboxEvent(t *testing.T, ctx context.Context, e *testEnvAck, key string, role, claimed *string, state string) string {
	t.Helper()
	id := push(t, ctx, e.s, key, "health_changed")
	execT(t, ctx, e.s, "UPDATE supervisor_inbox SET role=?, claimed_by=?, state=? WHERE id=?", role, claimed, state, id)
	return id
}

type testEnvAck struct{ s *db.CoreStore }

func ackStore(t *testing.T) (*testEnvAck, context.Context) {
	t.Helper()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	return &testEnvAck{s: s}, ctx
}

func rp(s string) *string { return &s }

func TestOnlyAPatrolWithoutAResponderGetsToAckResponderEvents(t *testing.T) {
	e, ctx := ackStore(t)
	resp := inboxEvent(t, ctx, e, "a1", rp("responder"), nil, "pending")
	out, err := AckRole(ctx, e.s, resp, RolePatrol, true)
	if err != nil || out.Kind != AckClaimedByOther || out.Owner != "responder" {
		t.Fatalf("協調者存在後巡檢不能替它結案：%+v %v", out, err)
	}
	patrol := inboxEvent(t, ctx, e, "a2", rp("patrol"), nil, "pending")
	out, err = AckRole(ctx, e.s, patrol, RoleResponder, false)
	if err != nil || out.Kind != AckClaimedByOther || out.Owner != "patrol" {
		t.Fatalf("沒設協調者時放寬的只有巡檢，協調者拿不到巡檢的權限：%+v %v", out, err)
	}
	out, err = AckRole(ctx, e.s, resp, RolePatrol, false)
	if err != nil || out.Kind != AckAcked {
		t.Fatalf("沒有協調者時巡檢可以結協調者的事件：%+v %v", out, err)
	}
}

func TestAHandledEventIsAlreadyHandledForEveryRole(t *testing.T) {
	e, ctx := ackStore(t)
	id := inboxEvent(t, ctx, e, "h1", rp("patrol"), rp("patrol"), "handled")
	for _, actor := range []Role{RolePatrol, RoleResponder} {
		out, err := AckRole(ctx, e.s, id, actor, true)
		if err != nil || out.Kind != AckAlreadyHandled || out.Owner != "" {
			t.Fatalf("已結案：不是 claimed_by_other（%v）：%+v %v", actor, out, err)
		}
	}
	if out, err := AckRole(ctx, e.s, "nope", RolePatrol, true); err != nil || out.Kind != AckNotFound {
		t.Fatal(out, err)
	}
}

func TestTheOwnerFallsBackFromClaimToEventRoleToPatrol(t *testing.T) {
	e, ctx := ackStore(t)
	byRole := inboxEvent(t, ctx, e, "o1", rp("responder"), nil, "pending")
	if out, _ := AckRole(ctx, e.s, byRole, RolePatrol, true); out.Owner != "responder" {
		t.Fatalf("沒人收：回事件自己的角色：%+v", out)
	}
	byClaim := inboxEvent(t, ctx, e, "o2", rp("patrol"), rp("responder"), "delivered")
	if out, _ := AckRole(ctx, e.s, byClaim, RolePatrol, true); out.Owner != "responder" {
		t.Fatalf("有人收：回收的那個角色：%+v", out)
	}
	if got := ownerOrDefault(nil, nil); got != "patrol" {
		t.Fatal(got)
	}
}

func TestListForAllIncludesHandledEventsNewestFirst(t *testing.T) {
	e, ctx := ackStore(t)
	old := inboxEvent(t, ctx, e, "l1", rp("responder"), nil, "handled")
	mid := inboxEvent(t, ctx, e, "l2", rp("responder"), nil, "pending")
	other := inboxEvent(t, ctx, e, "l3", rp("patrol"), nil, "pending")
	execT(t, ctx, e.s, "UPDATE supervisor_inbox SET created_at=? WHERE id=?", "2026-01-01T00:00:01.000Z", old)
	execT(t, ctx, e.s, "UPDATE supervisor_inbox SET created_at=? WHERE id=?", "2026-01-01T00:00:02.000Z", mid)
	execT(t, ctx, e.s, "UPDATE supervisor_inbox SET created_at=? WHERE id=?", "2026-01-01T00:00:03.000Z", other)
	resp := RoleResponder
	all, err := ListFor(ctx, e.s, &resp, true, 10)
	if err != nil || len(all) != 2 || all[0].ID != mid || all[1].ID != old {
		t.Fatalf("all=true：含結案、只限自己的角色、新到舊：%v %v", inboxIDs(all), err)
	}
	open, err := ListFor(ctx, e.s, nil, false, 10)
	if err != nil || len(open) != 2 || open[0].ID != mid || open[1].ID != other {
		t.Fatalf("待辦：不含結案、舊到新：%v %v", inboxIDs(open), err)
	}
}

func inboxIDs(rows []InboxRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}
