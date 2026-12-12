package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type pushWorth struct{ c *core }

var _ webpush.PushWorthEvaluator = pushWorth{}

func (p pushWorth) Evaluate(ctx context.Context, sample webpush.PushWorthSample) (*float64, error) {
	w := &p.c.lcPoll
	return w.judge.EvaluatePushWorth(ctx, w.judgePort.config(ctx), judge.PushWorthSample(sample))
}

func (pushWorth) ShouldNotifyProb(prob float64) bool { return judge.ShouldNotifyProb(prob) }

type pushTranslator struct{ c *core }

var _ webpush.MessageTranslator = pushTranslator{}

func (p pushTranslator) AutoTranslateEnabled(ctx context.Context) bool {
	t := p.c.misc.translate
	return t != nil && t.AutoOn(ctx)
}

func (p pushTranslator) NeedsTranslate(text string) bool { return p.c.misc.translate.Worth(text) }

func (p pushTranslator) Translate(ctx context.Context, id, text string) (string, error) {
	out, err := p.c.misc.translate.Translate(ctx, id, text)
	if err != nil {
		return "", err
	}
	translation, _ := out["translation"].(string)
	return translation, nil
}
