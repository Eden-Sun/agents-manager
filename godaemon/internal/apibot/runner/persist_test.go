package runner

import (
	"context"
	"testing"
)

func TestAPaidSuccessIsRecordedWhenTheCallerIsCanceledRightAfterTheReply(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.prov.onSend = func(context.Context) { cancel() }
	f.prov.push(resp([]any{textBlock("done")}, "end_turn"), nil)
	s := userState("go", false)
	halt, err := Run(ctx, f.adapter.Codec(), f.adapter, f.adapter, f.adapter, &s, 2)
	if err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	state, est, _ := f.attemptRow()
	if state != "recorded" || est == nil {
		t.Fatalf("付費返回後取消，這一筆沒落帳：%s %v", state, est)
	}
}

func TestPersistContextIgnoresCancelButHasADeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	persist, stop := persistContext(ctx)
	defer stop()
	if err := persist.Err(); err != nil {
		t.Fatalf("落帳 context 被取消：%v", err)
	}
	if _, ok := persist.Deadline(); !ok {
		t.Fatal("落帳 context 沒有上限時間")
	}
}
