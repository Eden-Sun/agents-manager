package claudeapi

import (
	"fmt"
)

type Kind string

const (
	KindDisabled            Kind = "disabled"
	KindNoKey               Kind = "no_key"
	KindBudget              Kind = "budget"
	KindAuth                Kind = "auth"
	KindRateLimited         Kind = "rate_limited"
	KindServer              Kind = "server"
	KindTimeout             Kind = "timeout"
	KindNetwork             Kind = "network"
	KindRejected            Kind = "rejected"
	KindBadResponse         Kind = "bad_response"
	KindOpenAINotConfigured Kind = "openai_not_configured"
	KindGeminiNotConfigured Kind = "gemini_not_configured"
	KindBadConfig           Kind = "bad_config"
	KindCancelled           Kind = "cancelled"
	KindNoCredits           Kind = "no_credits"
)

type Error struct {
	Kind           Kind
	Status         uint16
	RetryAfterSecs *uint64
	Detail         string
	Provider       string
}

func (e *Error) Error() string {
	name := "claude api"
	if e.Provider == ProviderOpenAI {
		name = "openai api"
	}
	if e.Provider == ProviderGemini {
		name = "gemini api"
	}
	switch e.Kind {
	case KindDisabled:
		return "claude api is disabled for this use"
	case KindNoKey:
		return "no usable claude api key: " + e.Detail
	case KindBudget:
		return name + " hourly budget for this use is used up"
	case KindAuth:
		return fmt.Sprintf("%s rejected the key (HTTP %d)", name, e.Status)
	case KindRateLimited:
		if e.RetryAfterSecs != nil {
			return fmt.Sprintf("%s rate limited, retry after %ds", name, *e.RetryAfterSecs)
		}
		return name + " rate limited"
	case KindServer:
		return fmt.Sprintf("%s server error (HTTP %d)", name, e.Status)
	case KindTimeout:
		return name + " timed out"
	case KindNetwork:
		return name + " unreachable"
	case KindRejected:
		return fmt.Sprintf("%s rejected the request (HTTP %d)", name, e.Status)
	case KindBadResponse:
		return name + " returned an unusable response: " + e.Detail
	case KindOpenAINotConfigured:
		return "OpenAI 未啟用或未設定金鑰（" + e.Detail + "）"
	case KindGeminiNotConfigured:
		return "Gemini 未啟用或未設定金鑰（" + e.Detail + "）"
	case KindNoCredits:
		if e.Provider == ProviderOpenAI {
			return "OpenAI 沒有餘額，請儲值（https://platform.openai.com/settings/organization/billing/）"
		}
		if e.Provider == ProviderGemini {
			return "Gemini 沒有餘額，請儲值（https://ai.studio/projects）"
		}
		return "Claude 餘額不足，請儲值"
	case KindBadConfig:
		return "api use is misconfigured: " + e.Detail
	case KindCancelled:
		return name + " call was cancelled"
	}
	return string(e.Kind)
}
