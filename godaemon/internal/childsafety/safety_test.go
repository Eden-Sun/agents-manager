package childsafety

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func newStore(t *testing.T) *db.CoreStore {
	t.Helper()
	s, _ := testdb.ShadowStore(t, "")
	return s
}

func block(t *testing.T, s *db.CoreStore, bot string) string {
	t.Helper()
	r, err := RetirementBlock(context.Background(), s, bot)
	if err != nil {
		t.Fatal(err)
	}
	if r == nil {
		return ""
	}
	return *r
}

func TestANameTakenHoldBlocksUntilALaterRestartClearsIt(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	if block(t, s, "kid") != "" {
		t.Fatal("沒有 note 就照一般規則退休")
	}
	if err := HoldAfterNameTaken(ctx, s, "kid", "am-x-kid"); err != nil {
		t.Fatal(err)
	}
	if got := block(t, s, "kid"); got != "agent_name_taken: herdr refused to start `am-x-kid`; ownership is uncertain" {
		t.Fatal(got)
	}
	if block(t, s, "other") != "" {
		t.Fatal("別顆 bot 的 note 不算")
	}
	if err := ClearAfterSuccessfulRestart(ctx, s, "kid"); err != nil {
		t.Fatal(err)
	}
	if got := block(t, s, "kid"); got != "" {
		t.Fatal("最新一筆是 cleared 就放行：", got)
	}
}

func TestTheRestoreGraceBlocksUntilItEndsOrIsCleared(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	until, err := RecordRetirementGrace(ctx, s, "kid")
	if err != nil {
		t.Fatal(err)
	}
	if got := block(t, s, "kid"); got != "child retirement grace period ends at "+until {
		t.Fatal(got)
	}
	if cmpTS(until, db.IsoIn(RestoreGraceSecs-5)) <= 0 || cmpTS(until, db.IsoIn(RestoreGraceSecs+5)) >= 0 {
		t.Fatal("寬限 10 分鐘：", until)
	}
	if err := ClearRetirementGrace(ctx, s, "kid"); err != nil {
		t.Fatal(err)
	}
	if got := block(t, s, "kid"); got != "" {
		t.Fatal("清掉＝寫入現在時刻，之後不擋：", got)
	}
}

func TestAnExpiredGraceDoesNotBlockAndAHoldWinsOverAGrace(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	if err := s.Write(ctx, func(q db.CoreConn) error { return noteOn(ctx, q, "kid", "child_retirement_grace", db.IsoIn(-1)) }); err != nil {
		t.Fatal(err)
	}
	if block(t, s, "kid") != "" {
		t.Fatal("過期的寬限不擋")
	}
	if _, err := RecordRetirementGrace(ctx, s, "kid"); err != nil {
		t.Fatal(err)
	}
	if err := HoldAfterNameTaken(ctx, s, "kid", "a"); err != nil {
		t.Fatal(err)
	}
	if got := block(t, s, "kid"); !strings.HasPrefix(got, "agent_name_taken") {
		t.Fatal("hold 先看：", got)
	}
}

func TestTheSameTimestampFallsBackToInsertionOrder(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	now := db.Now()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		for i, body := range []string{"agent_name_taken: x", "cleared: y"} {
			if _, err := q.ExecContext(ctx, insertNoteSQL, "n"+string(rune('0'+i)), "kid", "child_retirement_hold", body, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := block(t, s, "kid"); got != "" {
		t.Fatal("同一時刻以後寫入（rowid）的為準：", got)
	}
}

func TestTheGraceAndTheGuardCanRunInsideTheCallersTransaction(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	var inTx *string
	if err := s.Write(ctx, func(q db.CoreConn) error {
		if _, err := RecordRetirementGraceOn(ctx, q, "kid"); err != nil {
			return err
		}
		var err error
		inTx, err = RetirementBlockOn(ctx, q, "kid")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if inTx == nil || !strings.HasPrefix(*inTx, "child retirement grace period ends at ") {
		t.Fatal("同一交易內看得到剛寫的寬限")
	}
}

func TestReadErrorsAreReturnedSoCallersFailClosed(t *testing.T) {
	s := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RetirementBlock(ctx, s, "kid"); err == nil {
		t.Fatal("讀取錯誤要回傳，呼叫端才能延後退休")
	}
}
