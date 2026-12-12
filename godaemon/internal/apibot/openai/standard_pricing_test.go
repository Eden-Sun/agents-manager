package openai

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func withStandardPricing(options core.SessionOptions, httpClient ports.APIHTTPPort, clock ports.Clock) (*OpenAiProvider, error) {
	return NewProvider(options, OpenAiQuote{}, httpClient, clock)
}
