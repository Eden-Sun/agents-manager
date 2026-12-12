package main

import (
	"context"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pendingquestion"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

const sessionPausedText = "claude Session paused 選單等待選擇"

type pushWorth struct{ c *core }

var _ webpush.PushWorthEvaluator = pushWorth{}

func (pushWorth) ShouldNotifyProb(prob float64) bool { return judge.ShouldNotifyProb(prob) }

func (p pushWorth) Evaluate(ctx context.Context, sample webpush.PushWorthSample) (*float64, error) {
	snap, err := p.c.rt.ConfigReader.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	cfg := judge.Config{Enabled: snap.Judge.Enabled, Projects: snap.Judge.Projects, MaxPerHour: int64(snap.Judge.MaxPerHour), Model: snap.Judge.Model}
	return p.c.pending.judge.EvaluatePushWorth(ctx, cfg, judge.PushWorthSample(sample))
}

type pushTranslator struct{ c *core }

var _ webpush.MessageTranslator = pushTranslator{}

func (p pushTranslator) AutoTranslateEnabled(ctx context.Context) bool {
	if p.c.run.translate == nil {
		runnerHookUnwired(gapPushTranslate)
		return false
	}
	return p.c.run.translate.AutoOn(ctx)
}

func (p pushTranslator) NeedsTranslate(text string) bool {
	return p.c.run.translate != nil && p.c.run.translate.Worth(text)
}

func (p pushTranslator) Translate(ctx context.Context, id, text string) (string, error) {
	if p.c.run.translate == nil {
		return "", runnersUnwired(gapPushTranslate)
	}
	out, failed := p.c.run.translate.Translate(ctx, id, text)
	if failed != nil {
		return "", failed
	}
	translated, ok := out["translation"].(string)
	if !ok {
		return "", errors.New("webpush: the translation has no text")
	}
	return translated, nil
}

type pushBlockedText struct{ c *core }

var _ webpush.BlockedTextProvider = pushBlockedText{}

func (p pushBlockedText) PendingQuestionText(ctx context.Context, botID string) string {
	var bot *db.Bot
	var run *db.Run
	var host string
	err := p.c.store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil {
			return err
		}
		if run, err = db.ActiveRun(ctx, q, botID); err != nil || run == nil {
			return err
		}
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	if err != nil || bot == nil || run == nil {
		return ""
	}
	switch bot.Kind {
	case "codex":
		snap, ok := p.c.pending.codexAsync.Snapshot(ctx, *bot, *run)
		if !ok || snap == nil || len(snap.Questions) == 0 {
			return ""
		}
		return snap.Questions[0].Title
	case "claude":
		return p.claudeQuestion(ctx, *bot, *run, host)
	}
	return ""
}

func (p pushBlockedText) claudeQuestion(ctx context.Context, bot db.Bot, run db.Run, host string) string {
	pending := p.c.pending
	var log string
	var ok, fresh bool
	if host == hosts.LocalHost {
		if run.TranscriptPath == nil || strings.TrimSpace(*run.TranscriptPath) == "" || !pending.local.LocalTranscriptAllowed(ctx, bot, *run.TranscriptPath) {
			return ""
		}
		log, ok = pending.local.ReadLocalTail(ctx, *run.TranscriptPath, pendingquestion.TailBytes)
		fresh = true
	} else {
		log, ok, fresh = pending.remote.PendingTail(ctx, bot, run, host)
	}
	if !ok {
		return ""
	}
	tool, input, found := pendingquestion.PendingAskEntry(log)
	if !found {
		return ""
	}
	fields, _ := input.(map[string]any)
	pending.jev.HintFor(ctx, bot, run.ID, tool, fields, fresh)
	questions, _ := fields["questions"].([]any)
	if len(questions) == 0 {
		return ""
	}
	first, _ := questions[0].(map[string]any)
	text, _ := first["question"].(string)
	return text
}

func (p pushBlockedText) BlockedReasonText(_ context.Context, runID string) string {
	if peers := p.c.lcRun.peers; peers != nil && peers.BlockedReason != nil {
		reason, _ := peers.BlockedReason(runID).(map[string]any)
		text, _ := reason["text"].(string)
		return text
	}
	if rt, err := p.c.lcObs.hooks.runtime(); err == nil {
		if reason, ok := rt.processor.BlockedReasonOf(runID); ok {
			return reason.Text
		}
	}
	if p.c.lcObs.paused.IsForced(runID) {
		return sessionPausedText
	}
	runnerHookUnwired(gapBlockedReason, "run", runID)
	return ""
}
