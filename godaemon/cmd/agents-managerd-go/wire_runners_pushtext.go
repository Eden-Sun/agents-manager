package main

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type pushWorth struct{ c *core }

var _ webpush.PushWorthEvaluator = pushWorth{}

func (pushWorth) ShouldNotifyProb(prob float64) bool { return judge.ShouldNotifyProb(prob) }

func (p pushWorth) Evaluate(ctx context.Context, sample webpush.PushWorthSample) (*float64, error) {
	cfg, err := p.c.hosts.cfg.Get()
	if err != nil {
		return nil, err
	}
	return p.c.lcPoll.judge.EvaluatePushWorth(ctx, judge.Config{
		Enabled: cfg.Judge.Enabled, Projects: cfg.Judge.Projects, MaxPerHour: int64(cfg.Judge.MaxPerHour), Model: cfg.Judge.Model,
	}, judge.PushWorthSample(sample))
}

type pushTranslator struct{ c *core }

var _ webpush.MessageTranslator = pushTranslator{}

func (p pushTranslator) AutoTranslateEnabled(ctx context.Context) bool {
	return p.c.run.translate.AutoOn(ctx)
}

func (p pushTranslator) NeedsTranslate(text string) bool { return p.c.run.translate.Worth(text) }

func (p pushTranslator) Translate(ctx context.Context, id, raw string) (string, error) {
	out, failed := p.c.run.translate.Translate(ctx, id, raw)
	if failed != nil {
		return "", failed
	}
	text, ok := out["translation"].(string)
	if !ok {
		return "", errors.New("webpush: the translation has no text")
	}
	return text, nil
}
