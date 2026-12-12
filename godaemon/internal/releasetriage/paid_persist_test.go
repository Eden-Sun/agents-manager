package releasetriage

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type cancelAfterCall struct {
	inner  *s8Model
	cancel context.CancelFunc
}

func (c cancelAfterCall) Enabled(ctx context.Context) bool { return c.inner.Enabled(ctx) }

func (c cancelAfterCall) Call(ctx context.Context, system, prompt string, schema map[string]any, entries int) (ModelReply, *ModelFail) {
	reply, fail := c.inner.Call(ctx, system, prompt, schema, entries)
	c.cancel()
	return reply, fail
}

func TestAPaidVerdictIsBookedAndNotRepaidWhenShutdownCancelsRightAfterTheReply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inner := &s8Model{enabled: true}
	r := s8NewRig(t, cancelAfterCall{inner: inner, cancel: cancel})
	entries := s8Seed(t, r, "2.1.277")
	inner.replies = []s8Reply{{text: s8Verdict(entries, nil)}}
	repo := "owner/name"
	r.cfg.ReleaseTriage.Repo = &repo
	if _, err := r.svc.RunAuto(ctx, "claude", []string{"v2.1.277"}, nil); err != nil {
		t.Fatal(err)
	}
	if row := s8Row(t, r, "2.1.277"); row.Status != triageledger.StatusJudged {
		t.Fatalf("付費返回後取消，判定沒落帳：status = %s", row.Status)
	}
	s8Run(t, r, "v2.1.277")
	if n := inner.calls(); n != 1 {
		t.Fatalf("已落帳的版本又打了 %d 次付費 API", n)
	}
}
