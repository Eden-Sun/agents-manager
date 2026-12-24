package claudeapi

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Plan struct {
	Enabled       bool
	Legacy        bool
	MasterEnabled bool
	Group         string
	GroupProblem  string
	Model         string
	Effort        string
	MaxPerHour    uint32
	KeyFile       string
	Endpoint      string
	TimeoutMS     uint64
	OpenAIEnabled bool
	OpenAIKeyFile string
	GeminiEnabled bool
	GeminiKeyFile string
}

type Settings interface {
	Use(ctx context.Context, useCase string) (Plan, bool)
}

type Keys interface {
	ReadKey(ctx context.Context, path string) (string, error)
}

type UseRequest struct {
	UseCase   string
	System    *string
	Prompt    string
	MaxTokens uint32
	Format    any
}

func (r UseRequest) String() string {
	return fmt.Sprintf("claudeapi.UseRequest(use: %s, prompt: <len=%d>, max_tokens: %d)", r.UseCase, len(r.Prompt), r.MaxTokens)
}

type Options struct {
	MinTimeoutMS uint64
	Effort       string
	Model        string
}

type API struct {
	Settings       Settings
	Keys           Keys
	Claude         Messages
	OpenAI         Messages
	OpenAIEndpoint string
	Gemini         Messages
	GeminiEndpoint string
	Clock          ports.Clock
	Ledger         *Ledger
	Spend          *SpendLog

	mu   sync.Mutex
	sent map[string][]ports.MonoTime
}

func (a *API) reserve(useCase string, maxPerHour uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sent == nil {
		a.sent = map[string][]ports.MonoTime{}
	}
	q := a.sent[useCase]
	for len(q) > 0 && a.Clock.Since(q[0]) >= time.Hour {
		q = q[1:]
	}
	if maxPerHour > 0 && len(q) >= int(maxPerHour) {
		a.sent[useCase] = q
		return false
	}
	a.sent[useCase] = append(q, a.Clock.MonoNow())
	return true
}

func (a *API) Complete(ctx context.Context, req UseRequest, opt Options) (Reply, *Error) {
	plan, ok := a.Settings.Use(ctx, req.UseCase)
	if !ok || !plan.Enabled || (!plan.Legacy && !plan.MasterEnabled) {
		return Reply{}, &Error{Kind: KindDisabled}
	}
	if plan.GroupProblem != "" {
		return Reply{}, &Error{Kind: KindBadConfig, Detail: plan.GroupProblem}
	}
	model := plan.Model
	if opt.Model != "" {
		model = opt.Model
	}
	provider := ProviderOfModel(model)
	openai := provider == ProviderOpenAI
	gemini := provider == ProviderGemini
	if openai && !(config.ClaudeAPIUseAllowsOpenAI(req.UseCase) && config.ClaudeAPIGroupAllowsOpenAI(plan.Group)) {
		return Reply{}, &Error{Kind: KindBadConfig, Detail: fmt.Sprintf("model `%s` is an OpenAI model; `%s` may not use OpenAI", model, req.UseCase)}
	}
	if gemini && !(config.ClaudeAPIUseAllowsGemini(req.UseCase) && config.ClaudeAPIGroupAllowsGemini(plan.Group)) {
		return Reply{}, &Error{Kind: KindBadConfig, Detail: fmt.Sprintf("model `%s` is a Gemini model; `%s` may not use Gemini", model, req.UseCase)}
	}
	endpoint, client := plan.Endpoint, a.Claude
	var key string
	if gemini {
		if !plan.GeminiEnabled {
			return Reply{}, &Error{Kind: KindGeminiNotConfigured, Detail: "[gemini_api] enabled 沒有開"}
		}
		k, err := a.Keys.ReadKey(ctx, plan.GeminiKeyFile)
		if err != nil {
			return Reply{}, &Error{Kind: KindGeminiNotConfigured, Detail: err.Error()}
		}
		if a.Gemini == nil {
			return Reply{}, &Error{Kind: KindGeminiNotConfigured, Detail: "gemini client 未接線"}
		}
		endpoint, key, client = geminiEndpoint(a.GeminiEndpoint, model), k, a.Gemini
	} else if openai {
		if !plan.OpenAIEnabled {
			return Reply{}, &Error{Kind: KindOpenAINotConfigured, Detail: "[openai_api] enabled 沒有開"}
		}
		k, err := a.Keys.ReadKey(ctx, plan.OpenAIKeyFile)
		if err != nil {
			return Reply{}, &Error{Kind: KindOpenAINotConfigured, Detail: err.Error()}
		}
		if a.OpenAI == nil {
			return Reply{}, &Error{Kind: KindOpenAINotConfigured, Detail: "openai client 未接線"}
		}
		endpoint, key, client = a.OpenAIEndpoint, k, a.OpenAI
	} else {
		if e := CheckEndpoint(endpoint); e != nil {
			return Reply{}, e
		}
		k, err := a.Keys.ReadKey(ctx, plan.KeyFile)
		if err != nil {
			return Reply{}, &Error{Kind: KindNoKey, Detail: err.Error()}
		}
		key = k
	}
	if !a.reserve(req.UseCase, plan.MaxPerHour) {
		return Reply{}, &Error{Kind: KindBudget, Provider: provider}
	}
	effort := plan.Effort
	if opt.Effort != "" {
		effort = opt.Effort
	}
	if !openai && !slices.Contains(Efforts, effort) {
		effort = "low"
	}
	request := Request{
		Endpoint:  endpoint,
		Key:       key,
		Model:     model,
		Effort:    effort,
		MaxTokens: req.MaxTokens,
		Timeout:   time.Duration(max(plan.TimeoutMS, opt.MinTimeoutMS, 1)) * time.Millisecond,
		System:    req.System,
		Format:    req.Format,
		Prompt:    req.Prompt,
	}
	started := a.Clock.MonoNow()
	out, failed, sendErr := client.Send(ctx, request)
	elapsed := uint64(a.Clock.Since(started) / time.Millisecond)
	recordSpend := func(spendModel string, usage *Usage) {
		if usage == nil {
			return
		}
		spend, stop := PersistContext(ctx)
		a.Spend.record(spend, req.UseCase, spendModel, usage)
		stop()
	}
	recordFailedSpend := func(spendModel string, usage *Usage) {
		if ProviderOfModel(spendModel) == ProviderGemini {
			recordSpend(spendModel, usage)
		}
	}
	if sendErr != nil {
		recordFailedSpend(request.Model, failed)
		sendErr.Provider = provider
		a.Ledger.Record(newRow(req.UseCase, request.Model, elapsed, sendErr.Kind, failed, ""))
		return Reply{}, sendErr
	}
	reply, bad := usable(out, request.Model)
	if bad != nil {
		recordFailedSpend(request.Model, out.Usage)
		bad.Provider = provider
		a.Ledger.Record(newRow(req.UseCase, request.Model, elapsed, bad.Kind, out.Usage, ""))
		return Reply{}, bad
	}
	a.Ledger.Record(newRow(req.UseCase, reply.Model, elapsed, "", reply.Usage, reply.StopReason))
	recordSpend(reply.Model, reply.Usage)
	return reply, nil
}

func (a *API) Recorded(ctx context.Context, client Messages, req Request, useCase string, classify func(Outcome) Kind) (Outcome, *Usage, *Error) {
	started := a.Clock.MonoNow()
	out, failed, err := client.Send(ctx, req)
	elapsed := uint64(a.Clock.Since(started) / time.Millisecond)
	model := req.Model
	recordSpend := func(usage *Usage) {
		if usage == nil {
			return
		}
		spend, stop := PersistContext(ctx)
		a.Spend.record(spend, useCase, model, usage)
		stop()
	}
	if err != nil {
		if ProviderOfModel(model) == ProviderGemini {
			recordSpend(failed)
		}
		a.Ledger.Record(newRow(useCase, model, elapsed, err.Kind, failed, ""))
		return out, failed, err
	}
	if out.Model != "" {
		model = out.Model
	}
	kind := classify(out)
	a.Ledger.Record(newRow(useCase, model, elapsed, kind, out.Usage, out.StopReason))
	if kind == "" || ProviderOfModel(model) == ProviderGemini {
		recordSpend(out.Usage)
	}
	return out, nil, nil
}
