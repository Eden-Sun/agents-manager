package claudeapi

import (
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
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
	KindBadConfig           Kind = "bad_config"
	KindCancelled           Kind = "cancelled"
)

type Error struct {
	Kind           Kind
	Status         uint16
	RetryAfterSecs *uint64
	Detail         string
}

func (e *Error) Error() string {
	switch e.Kind {
	case KindDisabled:
		return "claude api is disabled for this use"
	case KindNoKey:
		return "no usable claude api key: " + e.Detail
	case KindBudget:
		return "claude api hourly budget for this use is used up"
	case KindAuth:
		return fmt.Sprintf("claude api rejected the key (HTTP %d)", e.Status)
	case KindRateLimited:
		if e.RetryAfterSecs != nil {
			return fmt.Sprintf("claude api rate limited, retry after %ds", *e.RetryAfterSecs)
		}
		return "claude api rate limited"
	case KindServer:
		return fmt.Sprintf("claude api server error (HTTP %d)", e.Status)
	case KindTimeout:
		return "claude api timed out"
	case KindNetwork:
		return "claude api unreachable"
	case KindRejected:
		return fmt.Sprintf("claude api rejected the request (HTTP %d)", e.Status)
	case KindBadResponse:
		return "claude api returned an unusable response: " + e.Detail
	case KindOpenAINotConfigured:
		return "OpenAI 未啟用或未設定金鑰（" + e.Detail + "）"
	case KindBadConfig:
		return "api use is misconfigured: " + e.Detail
	case KindCancelled:
		return "claude api call was cancelled"
	}
	return string(e.Kind)
}

func fromAPI(err error) *Error {
	var api *core.APIError
	if !errors.As(err, &api) {
		return &Error{Kind: KindNetwork}
	}
	switch api.Code {
	case core.CodeTimeout:
		return &Error{Kind: KindTimeout}
	case core.CodeRateLimited:
		return &Error{Kind: KindRateLimited, RetryAfterSecs: api.RetryAfterSecs}
	case core.CodeCancelled:
		return &Error{Kind: KindCancelled}
	case core.CodeTransportUnknown, core.CodeStreamAborted:
		return &Error{Kind: KindNetwork}
	case core.CodeHTTP:
		switch {
		case api.Status == 0:
			return &Error{Kind: KindNetwork}
		case api.Status == 401 || api.Status == 403:
			return &Error{Kind: KindAuth, Status: api.Status}
		case api.Status >= 500:
			return &Error{Kind: KindServer, Status: api.Status}
		}
		return &Error{Kind: KindRejected, Status: api.Status}
	case core.CodeInvalidResponse, core.CodeInvalidResponseDetail, core.CodeTooLarge:
		return &Error{Kind: KindBadResponse, Detail: "response body is not a messages reply"}
	case core.CodeInvalidRequest:
		return &Error{Kind: KindBadConfig, Detail: "request could not be built"}
	}
	return &Error{Kind: KindNetwork}
}
