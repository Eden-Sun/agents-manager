package claudeapi

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type cancelingReply struct {
	cancel context.CancelFunc
	out    Outcome
}

func (c cancelingReply) Send(context.Context, Request) (Outcome, *Usage, *Error) {
	c.cancel()
	return c.out, c.out.Usage, nil
}

func TestSpendIsBookedWhenTheCallerIsCanceledRightAfterTheReply(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api, _ := newAPI(t, fakeSettings{"changelog_review": reviewPlan()})
	api.Claude = cancelingReply{cancel: cancel, out: Outcome{Text: "{}", Model: "claude-haiku-5-5", StopReason: "end_turn", Usage: usage(1_000_000, 0)}}
	api.Spend = &SpendLog{Files: localfs.New(), Clock: api.Clock, Path: SpendPath(dir)}
	if _, err := api.Complete(ctx, useReq("changelog_review"), Options{Model: "claude-haiku-5-5"}); err != nil {
		t.Fatal(err)
	}
	since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
	if got := ReadSpendSince(context.Background(), localfs.New(), dir, since); len(got) != 1 {
		t.Fatal("付費返回後取消，帳沒落下", got)
	}
}

func TestRecordedSpendIsBookedWhenTheCallerIsCanceledRightAfterTheReply(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api, _ := newAPI(t, fakeSettings{})
	api.Spend = &SpendLog{Files: localfs.New(), Clock: api.Clock, Path: SpendPath(dir)}
	client := cancelingReply{cancel: cancel, out: Outcome{Text: "x", Model: "claude-haiku-5-5", StopReason: "end_turn", Usage: usage(1_000_000, 0)}}
	api.Recorded(ctx, client, Request{Model: "claude-haiku-5-5"}, "changelog_translate", func(Outcome) Kind { return "" })
	since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
	if got := ReadSpendSince(context.Background(), localfs.New(), dir, since); len(got) != 1 {
		t.Fatal("Recorded 付費返回後取消，帳沒落下", got)
	}
}
