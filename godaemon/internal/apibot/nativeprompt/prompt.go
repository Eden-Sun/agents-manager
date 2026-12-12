package nativeprompt

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PromptAPI struct {
	Prompter *runtime.Prompter
}

var _ prompt.APIBot = PromptAPI{}

func (PromptAPI) String() string { return "PromptAPI(<ports>)" }

func (PromptAPI) GoString() string { return "nativeprompt.PromptAPI(<ports>)" }

func (PromptAPI) LogValue() slog.Value { return slog.StringValue("PromptAPI(<ports>)") }

func (a PromptAPI) APINativePromptTTL(ctx context.Context, bot ports.BotID, text, clientRequestID string, ttlSecs int64, attachmentIDs []string, replyJSON *string) (ports.PromptOut, error) {
	out, err := a.Prompter.Prompt(ctx, bot, text, clientRequestID, ttlSecs, attachmentIDs, replyJSON)
	if err != nil {
		return ports.PromptOut{}, mapError(err)
	}
	return out, nil
}

func mapError(err error) *prompt.APIPromptError {
	var pe *runtime.PromptError
	if !errors.As(err, &pe) {
		return &prompt.APIPromptError{Kind: prompt.APIPromptUnconfirmed}
	}
	switch pe.Kind {
	case runtime.PromptRefused:
		return &prompt.APIPromptError{Kind: prompt.APIPromptRefused, Reason: pe.Reason}
	case runtime.PromptModelChanged:
		return &prompt.APIPromptError{Kind: prompt.APIPromptModelChanged, From: pe.From, To: pe.To}
	case runtime.PromptUnconfirmed:
	}
	return &prompt.APIPromptError{Kind: prompt.APIPromptUnconfirmed}
}
