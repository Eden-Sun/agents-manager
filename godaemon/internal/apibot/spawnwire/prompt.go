package spawnwire

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PromptAPI struct {
	Native *runtime.Native
}

var _ prompt.APIBot = PromptAPI{}

func (PromptAPI) String() string { return "PromptAPI(<ports>)" }

func (PromptAPI) GoString() string { return "spawnwire.PromptAPI(<ports>)" }

func (PromptAPI) LogValue() slog.Value { return slog.StringValue("PromptAPI(<ports>)") }

func (a PromptAPI) APINativePromptTTL(ctx context.Context, bot ports.BotID, text, clientRequestID string, ttlSecs int64, attachmentIDs []string, replyJSON *string) (ports.PromptOut, error) {
	out, err := a.Native.Prompt(ctx, bot, text, clientRequestID, ttlSecs, attachmentIDs, replyJSON)
	if err == nil {
		return out, nil
	}
	var pe *runtime.PromptError
	if !errors.As(err, &pe) {
		return ports.PromptOut{}, &prompt.APIPromptError{Kind: prompt.APIPromptUnconfirmed}
	}
	switch pe.Kind {
	case runtime.PromptRefused:
		return ports.PromptOut{}, &prompt.APIPromptError{Kind: prompt.APIPromptRefused, Reason: pe.Reason}
	case runtime.PromptModelChanged:
		return ports.PromptOut{}, &prompt.APIPromptError{Kind: prompt.APIPromptModelChanged, From: pe.From, To: pe.To}
	case runtime.PromptUnconfirmed:
	}
	return ports.PromptOut{}, &prompt.APIPromptError{Kind: prompt.APIPromptUnconfirmed}
}
