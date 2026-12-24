package schedules

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type cancelAfterSend struct {
	inner  *p15Model
	cancel context.CancelFunc
}

func (c cancelAfterSend) Send(ctx context.Context, r claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error) {
	out, usage, err := c.inner.Send(ctx, r)
	c.cancel()
	return out, usage, err
}

func TestAPaidOutcomeIsSettledAndNotRepaidWhenShutdownCancelsRightAfterTheReply(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "completed", "ok", nil)
	insertReply(t, store, "m1", "t1", "已完成")
	queue(t, store, "o1", "t1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inner := &p15Model{out: claudeapi.Outcome{Text: `{"outcome":"failed"}`, StopReason: "end_turn"}}
	plan := claudeapi.Plan{Enabled: true, MasterEnabled: true, Model: "claude-fake", Effort: "low", KeyFile: "fake", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 1000}
	api := &claudeapi.API{Settings: p15Settings{plan, true}, Keys: p15Keys{}, Claude: cancelAfterSend{inner: inner, cancel: cancel}, Clock: portstest.NewFakeClock(1_700_000_000_000), Ledger: &claudeapi.Ledger{}}
	if _, err := Settle(ctx, store, "2026-12-02T09:01:00.000Z", APIModel{API: api}); err != nil {
		t.Fatal(err)
	}
	if o := getOcc(t, store, "o1"); o.Status == "queued" {
		t.Fatal("付費分類返回後取消，結果沒落帳")
	}
	if _, err := Settle(context.Background(), store, "2026-12-02T09:02:00.000Z", APIModel{API: api}); err != nil {
		t.Fatal(err)
	}
	if inner.calls != 1 {
		t.Fatalf("已分類的回合又打了 %d 次付費 API", inner.calls)
	}
}
