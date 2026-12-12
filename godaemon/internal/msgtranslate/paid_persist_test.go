package msgtranslate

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

func TestAPaidTranslationIsCachedWhenTheCallerIsCanceledRightAfterTheReply(t *testing.T) {
	r := newRig(t, good)
	r.use.RetryModel = ""
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	r.Service.API = cancelAfterReply{inner: r.api, cancel: cancel}
	if _, err := r.Translate(ctx, "m_paid", src504); err != nil {
		t.Fatal(err)
	}
	b, err := r.Translate(bg, "m_paid", src504)
	if err != nil || b["cached"] != true || b["translation"] != good || r.api.n() != 1 {
		t.Fatal("付費返回後取消，譯文沒寫進快取：", b, err, r.api.n())
	}
}

func TestAPaidQuestionnaireIsCachedWhenTheCallerIsCanceledRightAfterTheReply(t *testing.T) {
	r := newRig(t, surveyReply)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	r.Service.API = cancelAfterReply{inner: r.api, cancel: cancel}
	if _, err := r.TranslateQuestions(ctx, survey()); err != nil {
		t.Fatal(err)
	}
	again, err := r.TranslateQuestions(bg, survey())
	if err != nil || again["cached"] != true || r.api.n() != 1 {
		t.Fatal("付費返回後取消，問卷沒寫進快取：", again, err, r.api.n())
	}
}
