package db

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

var turnStatuses = []string{"queued", "in_flight", "completed", "completed_fallback", "failed"}

func TestTurnTransitionTableMatchesTheDatabaseTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cs := apiStore(t)
	for _, from := range turnStatuses {
		for _, to := range turnStatuses {
			if from == to {
				continue
			}
			id := fmt.Sprintf("guard-%s-%s", from, to)
			if err := cs.Write(ctx, func(q CoreConn) error {
				bot := NewBot("bot-"+id, "p", id, "claude-api", "fixture", Now())
				if err := Insert(ctx, q, &bot); err != nil {
					return err
				}
				c := NewConversation("conv-"+id, bot.ID, Now())
				if err := Insert(ctx, q, &c); err != nil {
					return err
				}
				turn := NewTurn(id, c.ID, "web", from, Now())
				return Insert(ctx, q, &turn)
			}); err != nil {
				t.Fatalf("seed %s: %v", id, err)
			}
			err := cs.Write(ctx, func(q CoreConn) error {
				_, err := execN(ctx, q, "UPDATE turns SET status=? WHERE id=?", to, id)
				return err
			})
			if legal := IsLegalTurnTransition(from, to); legal != (err == nil) {
				t.Fatalf("%s -> %s: table says legal=%v, database err=%v", from, to, legal, err)
			}
		}
	}
}

func TestTurnTerminalStatusesAreTheComplementOfActive(t *testing.T) {
	t.Parallel()
	for _, s := range turnStatuses {
		if IsTerminalTurnStatus(s) == slices.Contains(TurnActiveStatuses, s) {
			t.Fatalf("%s: terminal and active disagree", s)
		}
	}
	if !IsLegalTurnTransition("in_flight", "in_flight") {
		t.Fatal("same-value writes are idempotent and must be allowed")
	}
	if IsLegalTurnTransition("completed", "in_flight") {
		t.Fatal("a finished turn must not return to flight")
	}
}

func TestTurnStatusGuardDDLListsEveryLegalEdge(t *testing.T) {
	t.Parallel()
	ddl := TurnStatusGuardDDL()
	for _, e := range TurnLegalEdges {
		want := fmt.Sprintf("(OLD.status='%s' AND NEW.status='%s')", e.From, e.To)
		if !strings.Contains(ddl, want) {
			t.Fatalf("ddl misses %s", want)
		}
	}
}
