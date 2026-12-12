package review

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type cancelAfterReply struct {
	inner  *fakeAPI
	cancel context.CancelFunc
}

func (c cancelAfterReply) Complete(ctx context.Context, req claudeapi.UseRequest, opt claudeapi.Options) (claudeapi.Reply, *claudeapi.Error) {
	reply, err := c.inner.Complete(ctx, req, opt)
	c.cancel()
	return reply, err
}

func TestAPaidAnalysisIsBookedAndNotRepaidWhenShutdownCancelsRightAfterTheReply(t *testing.T) {
	r := newRig(t, reply(okJSON(), "end_turn"))
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	r.API = cancelAfterReply{inner: r.api, cancel: cancel}
	if started, err := r.Start(bg, job(), false); err != nil || started != Spawned || len(r.pending) != 1 {
		t.Fatal(started, err)
	}
	r.pending[0](ctx)
	rec, ok := r.LoadJob(bg, job())
	if !ok || rec.Status != "completed" || rec.Result == nil {
		t.Fatal("付費返回後取消，分析沒落帳", rec)
	}
	if again, _ := r.Start(bg, job(), false); again != Existing || len(r.api.reqs) != 1 {
		t.Fatal("已落帳的版本又打一次付費 API", again, len(r.api.reqs))
	}
}
