package releasetriage

import (
	"context"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type APIModel struct {
	API    *claudeapi.API
	Config func() (config.Config, error)
}

var _ TriageModel = APIModel{}

func (m APIModel) Enabled(ctx context.Context) bool {
	cfg, err := m.Config()
	if err != nil || !cfg.ClaudeAPI.Enabled {
		return false
	}
	if use, ok := cfg.ClaudeUseState(UseCase); !ok || !use.Enabled {
		return false
	}
	_, err = m.API.Keys.ReadKey(ctx, cfg.ClaudeAPI.KeyFile)
	return err == nil
}

func (m APIModel) Call(ctx context.Context, system, prompt string, schema map[string]any, entries int) (ModelReply, *ModelFail) {
	tokens, timeoutMS := BudgetFor(entries)
	cfg, err := m.Config()
	if err != nil {
		return ModelReply{}, &ModelFail{Kind: string(claudeapi.KindBadConfig), Detail: err.Error()}
	}
	modelCap := uint32(maxTokensCap)
	if use, ok := cfg.ClaudeUseState(UseCase); ok {
		modelCap = claudeapi.ModelOutputTokens(use.Model)
	}
	reply, failed := m.API.Complete(ctx, claudeapi.UseRequest{
		UseCase: UseCase, System: &system, Prompt: prompt, MaxTokens: min(tokens, modelCap), Format: schema,
	}, claudeapi.Options{MinTimeoutMS: timeoutMS})
	switch {
	case failed != nil:
		detail := failed.Error()
		if failed.Kind == claudeapi.KindTimeout {
			detail = strconv.FormatUint(max(cfg.ClaudeAPI.TimeoutMS, timeoutMS)/1000, 10)
		}
		return ModelReply{}, &ModelFail{Kind: string(failed.Kind), Detail: detail, Quiet: failed.Kind == claudeapi.KindDisabled || failed.Kind == claudeapi.KindNoKey}
	case reply.StopReason != "end_turn":
		return ModelReply{}, &ModelFail{Kind: "incomplete_output", Detail: "API output did not finish"}
	}
	return ModelReply{Text: reply.Text, Model: reply.Model}, nil
}
