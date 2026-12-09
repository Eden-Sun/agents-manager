package anthropic

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core/pricing"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Provider struct {
	options       core.Options
	quoteProvider core.QuoteProvider
	client        Client
}

var _ core.Provider = (*Provider)(nil)

func NewProvider(options core.Options, quoteProvider core.QuoteProvider, httpClient ports.APIHTTPPort, clock ports.Clock) *Provider {
	if quoteProvider == nil {
		quoteProvider = pricing.DirectGlobal{}
	}
	if httpClient == nil {
		httpClient = core.NewLiveHTTP()
	}
	if clock == nil {
		clock = core.NewLiveClock()
	}
	return &Provider{options: options, quoteProvider: quoteProvider, client: Client{HTTP: httpClient, Clock: clock}}
}

func (p Provider) String() string {
	return fmt.Sprintf("anthropic.Provider { model: %s, effort: %s }", core.SafeLabel(p.options.Model), core.SafeLabel(p.options.Effort))
}

func (p Provider) GoString() string { return p.String() }

func (p Provider) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p *Provider) ID() string                        { return ID }
func (p *Provider) Codec() core.Codec                 { return Codec{} }
func (p *Provider) Model() string                     { return p.options.Model }
func (p *Provider) Effort() string                    { return p.options.Effort }
func (p *Provider) OfficialEndpoint() string          { return OfficialEndpoint }
func (p *Provider) QuoteProvider() core.QuoteProvider { return p.quoteProvider }

func (p *Provider) LowerEffort(effort string) string { return core.LowerEffortLevel(effort) }

func (p *Provider) Encode(effort string, system any, transcript []core.Message, previous *core.Response) (core.QuotedRequest, error) {
	options := p.options
	options.Effort = effort
	envelope, err := core.NewRequestEnvelope(options, system, transcript)
	if err != nil {
		return nil, err
	}
	return envelope.WithPreviousResponse(previous), nil
}

func (p *Provider) Send(ctx context.Context, transport core.Transport, request core.QuotedRequest, progress func(core.StreamProgress)) (core.Response, error) {
	envelope, err := core.RequestEnvelopeOf(request)
	if err != nil {
		return core.Response{}, &core.APIError{Code: core.CodeInvalidRequest}
	}
	var report ProgressFunc
	if progress != nil {
		report = progress
	}
	return p.client.CompleteEncoded(ctx, transport, envelope, report)
}

func (p *Provider) RunningCostMicrousd(progress core.StreamProgress) *int64 {
	cost, ok := pricing.RunningCostMicrousd(p.options.Model, p.options.Fast, p.options.CacheTTL1h, pricing.Progress{
		GeneratedChars:      uint64(max(progress.GeneratedChars, 0)),
		OtherBytes:          uint64(max(progress.OtherBytes, 0)),
		InputTokens:         progress.InputTokens,
		OutputTokens:        progress.OutputTokens,
		CacheReadTokens:     progress.CacheReadTokens,
		CacheCreationTokens: progress.CacheCreationTokens,
		Speed:               progress.Speed,
	})
	if !ok {
		return nil
	}
	return &cost
}

func (p *Provider) UsageProblem(request core.QuotedRequest, response core.Response) *string {
	envelope, err := core.RequestEnvelopeOf(request)
	if err != nil {
		return nil
	}
	body, err := envelope.Body()
	if err != nil {
		return nil
	}
	return pricing.ClassifyUsageProblem(pricing.Request{
		Body:     body,
		Messages: envelope.Messages(),
		Previous: envelope.PreviousResponse(),
		Options:  envelope.Options(),
		Speed:    envelope.Speed(),
	}, &response)
}

func (p *Provider) DefinitiveRejection(err error) bool {
	var ae *core.APIError
	return errors.As(err, &ae) && DefinitiveRejection(ae)
}

func (p *Provider) InvalidContentReason(response core.Response, durable *core.State) *string {
	if reason, bad := InvalidContentReason(response, durable, p.options.Model); bad {
		return &reason
	}
	return nil
}

func (p *Provider) CheckpointMatchesModel(state *core.State) bool {
	return CheckpointMatchesModel(state, p.options.Model)
}
