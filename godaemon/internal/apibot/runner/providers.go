package runner

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ProviderInitError struct {
	Reason string
	ID     string
}

func (e *ProviderInitError) Error() string { return core.SafeLabel(e.Reason) }

func (e ProviderInitError) String() string {
	return fmt.Sprintf("ProviderInitError { reason: %s, id: %s }", core.SafeLabel(e.Reason), core.SafeLabel(e.ID))
}

func (e ProviderInitError) GoString() string { return "runner." + e.String() }

func (e ProviderInitError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func ForID(id string, options core.SessionOptions, quote core.QuoteProvider, httpClient ports.APIHTTPPort, clock ports.Clock) (core.Provider, error) {
	switch id {
	case anthropic.ID:
		opts, ok := anthropic.OptionsFrom(options)
		if !ok {
			return nil, &ProviderInitError{Reason: "anthropic_options", ID: id}
		}
		return anthropic.NewProvider(opts, quote, httpClient, clock), nil
	case openai.ID:
		p, err := openai.NewProvider(options, quote, httpClient, clock)
		if err != nil {
			var ie *openai.ProviderInitError
			if errors.As(err, &ie) {
				return nil, &ProviderInitError{Reason: ie.Reason(), ID: id}
			}
			return nil, &ProviderInitError{Reason: "init_error", ID: id}
		}
		return p, nil
	default:
		return nil, &ProviderInitError{Reason: "unknown_provider", ID: id}
	}
}

func CodecFor(id string) (core.Codec, bool) {
	switch id {
	case anthropic.ID:
		return anthropic.Codec{}, true
	case openai.ID:
		return openai.OpenAiCodec{}, true
	default:
		return nil, false
	}
}

func IsKnown(id string) bool {
	_, ok := CodecFor(id)
	return ok
}
